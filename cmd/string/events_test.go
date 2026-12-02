package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// records decodes each line of output as a JSON object.
func records(t *testing.T, output string) []map[string]any {
	t.Helper()
	var all []map[string]any
	for _, line := range strings.Split(strings.TrimSuffix(output, "\n"), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("a line that is no JSON object: %q", line)
		}
		all = append(all, record)
	}
	return all
}

// --events prints a crawl's wait on stdout as it goes, one JSON object a
// line with its type first: job.started with the command that resumes it,
// job.progress after each read that finds the crawl running, and the job
// as --wait prints it, as the last record. stderr is as without it.
func TestEventsPrintAWaitAsItGoes(t *testing.T) {
	crawl := &crawlAPI{statuses: []string{
		crawlRunning,
		`{"jobId":"job-1","status":"running","pending":2600,"processed":2000}`,
		// A job laid out over lines still makes one record.
		"{\n  \"jobId\": \"job-1\",\n  \"status\": \"completed\",\n  \"pagesProcessed\": 4600\n}",
	}}
	got := runCrawl(crawl.start(t), execCtx{}, "sitemap", "submit", "https://example.com", "--approve", "--wait", "--events")
	want := `{"type":"job.started","jobId":"job-1","status":"running","at":"2026-11-20T12:00:00Z","resume":"string sitemap status job-1 --wait --events"}
{"type":"job.progress","jobId":"job-1","pagesProcessed":1200,"pagesQueued":3400,"elapsedSeconds":0}
{"type":"job.progress","jobId":"job-1","pagesProcessed":2000,"pagesQueued":2600,"elapsedSeconds":3}
{"type":"result","jobId":"job-1","status":"completed","pagesProcessed":4600,"next_commands":[{"type":"read","command":"string sitemap results job-1 --limit 100","argv":["string","sitemap","results","job-1","--limit","100"],"why":"lists the first 100 pages it crawled"}]}
`
	if got.status != 0 || got.output != want || got.errors != "job job-1 · running · up to $1.05 · resume: string sitemap status job-1 --wait --events\nnext: string sitemap results job-1 --limit 100\n" {
		t.Errorf("exit %d\nstdout %s\nwant   %s\nstderr %q", got.status, got.output, want, got.errors)
	}

	// -q leaves stderr empty and the records as they are.
	crawl = &crawlAPI{statuses: []string{crawlRunning, `{"jobId":"job-1","status":"completed","pagesProcessed":4600}`}}
	quiet := runCrawl(crawl.start(t), execCtx{}, "sitemap", "submit", "https://example.com", "--approve", "--wait", "--events", "-q")
	if all := records(t, quiet.output); quiet.status != 0 || quiet.errors != "" || len(all) != 3 || all[2]["type"] != "result" {
		t.Errorf("-q: exit %d\nstdout %s\nstderr %q", quiet.status, quiet.output, quiet.errors)
	}

	// A person who sees both streams at a terminal gets the plain lines on
	// stderr, not one line redrawn that the records would break into, and
	// records without what could take the terminal over, such as a bidi
	// control in the job.
	crawl = &crawlAPI{statuses: []string{crawlRunning, "{\"jobId\":\"job-1\",\"status\":\"completed\",\"pagesProcessed\":4600,\"domain\":\"exa‮mple.com\"}"}}
	person := runCrawl(crawl.start(t), execCtx{stdoutTTY: true, stderrTTY: true}, "sitemap", "submit", "https://example.com", "--approve", "--wait", "--events")
	if all := records(t, person.output); person.status != 0 || strings.Contains(person.errors, "\x1b[K") || len(all) != 3 || all[2]["domain"] != "example.com" {
		t.Errorf("on a terminal: exit %d\nstdout %s\nstderr %q", person.status, person.output, person.errors)
	}

	// Approving a running crawl again says in its result that nothing changed.
	var calls []string
	again := runCrawl(jobAPI(t, &calls, "running", "running", "completed"), execCtx{}, "sitemap", "approve", "job-1", "--wait", "--events")
	if all := records(t, again.output); again.status != 0 || len(all) != 3 || all[0]["type"] != "job.started" || all[2]["type"] != "result" || all[2]["unchanged"] != true || all[2]["status"] != "completed" {
		t.Errorf("approving a running crawl again: exit %d\nstdout %s", again.status, again.output)
	}
}

// The last record of a wait that fails is an error, the --json error object
// with its type first, whatever stops the wait; the job JSON that a failed
// wait prints without --events doesn't come. A command refused before it
// sends anything prints no records.
func TestEventsEndWithTheErrorThatStopsAWait(t *testing.T) {
	failed := &crawlAPI{statuses: []string{crawlRunning, `{"jobId":"job-1","status":"failed","errorMessage":"quote_expired"}`}}
	got := runCrawl(failed.start(t), execCtx{}, "sitemap", "submit", "https://example.com", "--approve", "--wait", "--events")
	all := records(t, got.output)
	if want := `{"type":"error","code":"crawl_failed","exit_code":1,"message":"The crawl failed. quote_expired","next_commands":[],"retry_after_seconds":null,"retryable":false,"user_action_required":false}`; got.status != exitFailure || len(all) != 3 || lastLine(got.output) != want || !strings.Contains(got.errors, "error: The crawl failed. quote_expired") {
		t.Errorf("a crawl that failed: exit %d\nstdout %s\nstderr %q", got.status, got.output, got.errors)
	}

	// A wait that reaches its limit ends with the command that resumes it,
	// which prints its records too.
	running := &crawlAPI{statuses: []string{crawlRunning}}
	got = runCrawl(running.start(t), execCtx{agent: "claude-code"}, "sitemap", "submit", "https://example.com", "--approve", "--wait", "--events")
	all = records(t, got.output)
	last := all[len(all)-1]
	steps, _ := last["next_commands"].([]any)
	step, _ := steps[0].(map[string]any)
	if got.status != exitTimeout || len(all) != 32 || all[30]["elapsedSeconds"] != 87.0 || last["type"] != "error" || last["code"] != "wait_timeout" || step["command"] != "string sitemap status job-1 --wait --events" {
		t.Errorf("a wait that reached its limit: exit %d, %d records, last %v", got.status, len(all), last)
	}

	// One that finds the crawl waiting for approval ends with the step that
	// approves it, which prints its records too.
	waiting := &crawlAPI{statuses: []string{`{"jobId":"job-1","status":"awaiting_approval","estimatedCostUsd":"1.05"}`}}
	got = runCrawl(waiting.start(t), execCtx{}, "sitemap", "status", "job-1", "--wait", "--events")
	all = records(t, got.output)
	last = all[len(all)-1]
	steps, _ = last["next_commands"].([]any)
	step, _ = steps[0].(map[string]any)
	if got.status != exitUsage || len(all) != 2 || all[0]["status"] != "awaiting_approval" || last["code"] != "awaiting_approval" || step["command"] != "string sitemap approve job-1 --wait --events" || step["type"] != stepSpend {
		t.Errorf("a crawl that waits for approval: exit %d\nstdout %s", got.status, got.output)
	}

	// An API error before the wait begins is the only record.
	base := api(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/sitemap" {
			io.WriteString(w, `{"jobId":"job-1","status":"awaiting_approval","estimatedCostUsd":"1.05"}`)
			return
		}
		w.WriteHeader(http.StatusPaymentRequired)
		io.WriteString(w, `{"error":"insufficient_funds","topUpUrl":"https://portal.usestring.ai/billing"}`)
	})
	got = runCrawl(base, execCtx{}, "sitemap", "submit", "https://example.com", "--approve", "--wait", "--events")
	if all := records(t, got.output); got.status != exitPayment || len(all) != 1 || all[0]["type"] != "error" || all[0]["code"] != "payment_required" || all[0]["status"] != 402.0 {
		t.Errorf("an approval out of credit: exit %d\nstdout %s", got.status, got.output)
	}

	// Without a key, nothing is sent, and nothing is printed on stdout.
	keyless := runOffline(t, "sitemap", "status", "job-1", "--wait", "--events")
	if keyless.status != exitAuth || keyless.output != "" {
		t.Errorf("without a key: exit %d\nstdout %q\nstderr %q", keyless.status, keyless.output, keyless.errors)
	}
}

// --events needs --wait, on sitemap submit, approve or status, and takes
// neither -o FILE nor --fields.
func TestEventsNeedAWaitOnStdout(t *testing.T) {
	for list, said := range map[string]string{
		"sitemap status job-1 --events":                       "error: --events prints a wait as it goes, so it needs --wait\n",
		"sitemap submit https://example.com --events":         "error: --events prints a wait as it goes, so it needs --wait\n",
		"sitemap results job-1 --events":                      "error: --events applies to sitemap submit, approve or status, with --wait\n",
		"sitemap cancel job-1 --events":                       "error: --events applies to sitemap submit, approve or status, with --wait\n",
		"sitemap status job-1 --wait --events -o job.json":    "error: --events prints its records on stdout, and -o saves to a file; use one or the other\n",
		"sitemap status job-1 --wait --events --fields jobId": "error: --events prints whole records, and --fields only some fields of one; use one or the other\n",
	} {
		got := runOffline(t, strings.Fields(list)...)
		if got.status != exitUsage || got.output != "" || got.errors != said {
			t.Errorf("string %s: exit %d\nstdout %q\nstderr %q, want %q", list, got.status, got.output, got.errors, said)
		}
	}
}

// A Ctrl-C ends the records with its error, and nothing comes after the last
// record.
func TestCtrlCEndsTheEvents(t *testing.T) {
	// During a wait, the error gives the command that resumes it.
	interrupted := &interruption{}
	var said bytes.Buffer
	var polls atomic.Int32
	base := api(t, func(w http.ResponseWriter, r *http.Request) {
		switch polls.Add(1) {
		case 1:
			io.WriteString(w, crawlRunning)
		case 2:
			interrupted.report(&said)
			fallthrough
		default:
			io.WriteString(w, `{"jobId":"job-1","status":"completed"}`)
		}
	})
	got := runInterruptible(base, execCtx{}, interrupted, "sitemap", "status", "job-1", "--wait", "--events")
	if all := records(t, got.output); len(all) != 2 || all[0]["type"] != "job.started" || all[1]["code"] != "interrupted" || all[1]["next_step"] != "run `string sitemap status job-1 --wait --events`" {
		t.Errorf("a Ctrl-C during a wait: stdout %s\nsaid %q", got.output, said.String())
	}
}

// The interruption itself writes the last record, once, whether or not
// anything keeps running, and nothing after a result.
func TestAnInterruptionEndsTheRecordsOnce(t *testing.T) {
	var stdout, stderr bytes.Buffer
	stream := &eventStream{out: &stdout}
	interrupted := &interruption{}
	interrupted.streams(stream)
	interrupted.report(&stderr)
	if want := `{"type":"error","code":"interrupted","exit_code":130,"message":"Interrupted.","next_commands":[],"retry_after_seconds":null,"retryable":false,"user_action_required":false}` + "\n"; stdout.String() != want || stderr.Len() != 0 {
		t.Errorf("before the wait: stdout %q, want %q\nstderr %q", stdout.String(), want, stderr.String())
	}

	stdout.Reset()
	stream = &eventStream{out: &stdout}
	interrupted.streams(stream)
	interrupted.note("the crawl job-1 keeps running", "string sitemap status job-1 --wait --events")
	interrupted.report(&stderr)
	interrupted.report(&stderr)
	if all := records(t, stdout.String()); len(all) != 1 || all[0]["code"] != "interrupted" || all[0]["message"] != "Interrupted; the crawl job-1 keeps running." || all[0]["next_step"] != "run `string sitemap status job-1 --wait --events`" {
		t.Errorf("during the wait: stdout %s", stdout.String())
	}

	stdout.Reset()
	stream = &eventStream{out: &stdout}
	interrupted.streams(stream)
	stream.result([]byte(`{"jobId":"job-1","status":"completed"}`))
	interrupted.report(&stderr)
	if stdout.String() != `{"type":"result","jobId":"job-1","status":"completed"}`+"\n" {
		t.Errorf("after the result: stdout %s", stdout.String())
	}
}

// A record's type comes first, in place of any type the job had.
func TestARecordsTypeComesFirst(t *testing.T) {
	for raw, want := range map[string]string{
		`{"type":"crawl","jobId":"job-1"}`:          `{"type":"result","jobId":"job-1"}`,
		" {\"jobId\": \"job-1\",\n \"a\": [1, 2]} ": `{"type":"result","jobId":"job-1","a":[1,2]}`,
		`{}`:                  `{"type":"result"}`,
		`{"note":"<b>&</b>"}`: `{"type":"result","note":"<b>&</b>"}`,
	} {
		if got := string(typed("result", []byte(raw))); got != want {
			t.Errorf("typed(%q) = %s, want %s", raw, got, want)
		}
	}

	// An error record keeps <, > and & as they are, as the --json error does.
	var stdout bytes.Buffer
	(&eventStream{out: &stdout}).failed(&failure{exit: exitFailure, code: "crawl_failed", message: "The crawl failed. <robots.txt> & limits"})
	if !strings.Contains(stdout.String(), `"message":"The crawl failed. <robots.txt> & limits"`) {
		t.Errorf("an error with <, > and &: %s", stdout.String())
	}
}
