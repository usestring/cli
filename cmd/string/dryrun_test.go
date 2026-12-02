package main

import (
	"bytes"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// dryRunNow is the clock of the dry runs here.
var dryRunNow = time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)

// dryRunAt runs string with vars and no network at dryRunNow, as exec says
// it runs.
func dryRunAt(t *testing.T, vars map[string]string, exec execCtx, list ...string) result {
	t.Helper()
	if vars["HOME"] == "" {
		vars["HOME"] = t.TempDir()
	}
	var stdout, stderr bytes.Buffer
	status := run(list, runtime{env: envOf(vars), client: &http.Client{Transport: noNetwork{t}}, stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, exec: exec, now: func() time.Time { return dryRunNow }})
	return result{status, stdout.String(), stderr.String()}
}

// --dry-run prints the request each command would send, headers and all
// but the key, after what it would cost, and sends nothing.
func TestADryRunPrintsTheRequestItWouldSendAndSendsNothing(t *testing.T) {
	const fetchCost = "# Cost: up to $0.0048 for the fetch, at Starter rates; it depends on how String fetches the page, and is less on higher plans.\n"
	const searchCost = "# Cost: up to $0.0012 a page of about ten results, at Starter rates; less on higher plans.\n"
	sent := func(exec execCtx, path string) string {
		mode := "non-interactive"
		if exec.agent != "" {
			mode = "agent"
		}
		headers := "Authorization: Bearer test-ke…\nContent-Type: application/json\nUser-Agent: " + userAgent(exec) + "\n"
		if exec.doNotTrack {
			return "POST https://request.usestring.ai/v1/" + path + "\n" + headers + "\n"
		}
		if exec.agent != "" {
			headers += "X-String-Agent: " + exec.agent + "\nX-String-Agent-Raw: " + exec.agentRaw + "\n"
		}
		return "POST https://request.usestring.ai/v1/" + path + "\n" + headers + "X-String-Cli-Mode: " + mode + "\n\n"
	}
	agent := execCtx{agent: "claude-code", agentRaw: "claude-code_2-1-322_agent"}
	input := filepath.Join(t.TempDir(), "crawl.json")
	if err := writePrivate(input, map[string]any{"maxPages": 30}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		about string
		exec  execCtx
		list  []string
		want  string
	}{
		{"a fetch", execCtx{}, []string{"fetch", "https://example.com", "--executeJS", "--dry-run"},
			fetchCost + sent(execCtx{}, "fetch") + `{"executeJS":true,"format":"markdown","method":"GET","url":"https://example.com/"}` + "\n"},
		{"a fetch under an agent", agent, []string{"https://example.com", "--dry-run"},
			fetchCost + sent(agent, "fetch") + `{"format":"markdown","method":"GET","url":"https://example.com/"}` + "\n"},
		{"a fetch under DO_NOT_TRACK", execCtx{doNotTrack: true}, []string{"fetch", "https://example.com", "--dry-run"},
			fetchCost + sent(execCtx{doNotTrack: true}, "fetch") + `{"format":"markdown","method":"GET","url":"https://example.com/"}` + "\n"},
		{"a fetch into a schema", execCtx{}, []string{"fetch", "https://example.com", "--jsonSchema", `{"type":"object"}`, "--dry-run"},
			strings.TrimSuffix(fetchCost, ".\n") + ", and jsonSchema adds a fee that grows with the page and the schema.\n" + sent(execCtx{}, "fetch") + `{"format":"json","jsonSchema":{"type":"object"},"method":"GET","url":"https://example.com/"}` + "\n"},
		{"a request", execCtx{}, []string{"request", "POST", "https://api.example.com/orders", "--body", `{"sku":"A1"}`, "--dry-run"},
			fetchCost + sent(execCtx{}, "fetch") + `{"body":"{\"sku\":\"A1\"}","format":"json","method":"POST","url":"https://api.example.com/orders"}` + "\n"},
		{"a search", execCtx{}, []string{"search", "coffee", "--dry-run"},
			searchCost + sent(execCtx{}, "search") + `{"query":"coffee"}` + "\n"},
		{"a search with the AI Overview", execCtx{}, []string{"search", "coffee", "--aiOverview", "--dry-run"},
			strings.Replace(searchCost, "$0.0012", "$0.0024", 1) + sent(execCtx{}, "search") + `{"aiOverview":true,"query":"coffee"}` + "\n"},
		{"a quote", execCtx{}, []string{"sitemap", "submit", "https://example.com", "--dry-run"},
			"# Cost: nothing to submit, which gets the quote for 10 pages (the default maxPages) at String's rate per page; nothing is crawled or charged until the quote is approved.\n" + sent(execCtx{}, "sitemap") + `{"url":"https://example.com/"}` + "\n"},
		{"a quote for pages from --input", execCtx{}, []string{"sitemap", "submit", "https://example.com", "--input", input, "--dry-run"},
			"# Cost: nothing to submit, which gets the quote for 30 pages (maxPages) at String's rate per page; nothing is crawled or charged until the quote is approved.\n" + sent(execCtx{}, "sitemap") + `{"maxPages":30,"url":"https://example.com/"}` + "\n"},
		{"a crawl approved at once", execCtx{}, []string{"sitemap", "submit", "https://example.com", "--maxPages", "200", "--approve", "--wait", "--dry-run"},
			"# Cost: the quote for 200 pages (maxPages) at String's rate per page, which --approve accepts at once; the crawl never costs more than the quote.\n" + sent(execCtx{}, "sitemap") + `{"maxPages":200,"url":"https://example.com/"}` + "\n"},
		{"a crawl with a budget and the sitemap", execCtx{}, []string{"sitemap", "submit", "https://example.com", "--maxPages", "200", "--useSitemap", "--budgetUsd", "5", "--approve", "--dry-run"},
			"# Cost: the quote for 201 pages (maxPages, plus 1 for useSitemap) at String's rate per page, which --approve accepts at once; the crawl never costs more than budgetUsd, $5.\n" + sent(execCtx{}, "sitemap") + `{"budgetUsd":5,"maxPages":200,"url":"https://example.com/","useSitemap":true}` + "\n"},
	} {
		got := dryRunAt(t, map[string]string{"STRING_API_KEY": "test-key-abcdefghijkl"}, c.exec, c.list...)
		if want := "# A dry run: string sent nothing.\n" + c.want; got.status != 0 || got.output != want || got.errors != "" {
			t.Errorf("%s: exit %d, stderr %q, stdout:\n%s\nwant:\n%s", c.about, got.status, got.errors, got.output, want)
		}
	}

	// --json gives the same as one object, and the API's address is the one
	// the request would go to.
	got := dryRunAt(t, map[string]string{"STRING_API_KEY": "test-key-abcdefghijkl", "STRING_API_BASE_URL": "https://api.example.test/v1"}, agent, "search", "coffee", "--dry-run", "--json")
	want := `{"dry_run":{"request":{"method":"POST","url":"https://api.example.test/v1/search","headers":{"Authorization":"Bearer test-ke…","Content-Type":"application/json","User-Agent":"` + userAgent(agent) + `","X-String-Agent":"claude-code","X-String-Agent-Raw":"claude-code_2-1-322_agent","X-String-Cli-Mode":"agent"},"body":{"query":"coffee"}},"cost":"up to $0.0012 a page of about ten results, at Starter rates; less on higher plans"}}` + "\n"
	if got.status != 0 || got.output != want || got.errors != "" {
		t.Errorf("--json: exit %d, stderr %q, stdout:\n%s\nwant:\n%s", got.status, got.errors, got.output, want)
	}
	// What <, > and & a body holds is shown as it is sent.
	got = dryRunAt(t, map[string]string{"STRING_API_KEY": "test-key-abcdefghijkl"}, execCtx{}, "search", "<b>&</b>", "--dry-run", "--json")
	if !strings.Contains(got.output, `"body":{"query":"<b>&</b>"}`) {
		t.Errorf("a query with <, > and &: %s", got.output)
	}

	// An amount reads as money does, whatever float arithmetic left of it.
	tenth, fifth, fetch := 0.1, 0.2, mostAFetchCosts
	for _, c := range []struct {
		usd  float64
		want string
	}{{fetch, "$0.0048"}, {101 * fetch, "$0.4848"}, {tenth + fifth, "$0.30"}, {2.5, "$2.50"}, {5, "$5"}} {
		if got := dollars(c.usd); got != c.want {
			t.Errorf("dollars(%v) = %s, want %s", c.usd, got, c.want)
		}
	}
}

// A dry run refuses what the command itself would refuse before it sends
// anything, with the same error.
func TestADryRunIsRefusedWhereTheCommandWouldBe(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing", "page.md")
	for _, c := range []struct {
		about string
		key   string
		list  []string
		exit  int
		error string
	}{
		{"a field that needs a key", "", []string{"fetch", "https://example.com", "--mainContentOnly", "--dry-run"}, exitAuth, "error: `--mainContentOnly` needs a key."},
		{"request without a key", "", []string{"request", "POST", "https://example.com", "--dry-run"}, exitAuth, "error: string request needs a key.\n"},
		{"a crawl without a key", "", []string{"sitemap", "submit", "https://example.com", "--dry-run"}, exitAuth, "error: string sitemap needs a key.\n"},
		{"a sitemap command but submit", "test-key", []string{"sitemap", "status", "job-1", "--dry-run"}, exitUsage, "error: --dry-run applies only to sitemap submit\n"},
		{"an -o path that can't take a file", "test-key", []string{"fetch", "https://example.com", "-o", missing, "--dry-run"}, exitUsage, "error: Can't save to " + missing},
		{"--fields on Markdown", "test-key", []string{"fetch", "https://example.com", "--fields", "title", "--dry-run"}, exitUsage, "error: string fetch prints the page as Markdown, and --fields chooses fields of JSON."},
	} {
		got := dryRunAt(t, map[string]string{"STRING_API_KEY": c.key}, execCtx{}, c.list...)
		if got.status != c.exit || got.output != "" || !strings.HasPrefix(got.errors, c.error) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q, want exit %d and %q", c.about, got.status, got.output, got.errors, c.exit, c.error)
		}
	}
}

// Without a key, a dry run says what the call would take of the day's
// keyless allowance, and what this machine last heard was left of it today.
func TestADryRunWithoutAKeySaysWhatItTakesOfTheDaysAllowance(t *testing.T) {
	home := t.TempDir()
	cost := func(list ...string) string {
		t.Helper()
		got := dryRunAt(t, map[string]string{"HOME": home}, execCtx{}, append(list, "--dry-run")...)
		lines := strings.Split(got.output, "\n")
		if got.status != 0 || len(lines) < 3 || strings.Contains(got.output, "Authorization") {
			t.Fatalf("%v: exit %d, stderr %q, stdout:\n%s", list, got.status, got.errors, got.output)
		}
		return lines[1]
	}
	const allowance = "# Cost: nothing, keyless: 1 of the 50 requests and %s of the 100 credits an IP address has a day"
	for _, c := range []struct {
		list []string
		want string
	}{
		{[]string{"fetch", "https://example.com"}, strings.Replace(allowance, "%s", "1", 1) + "."},
		{[]string{"fetch", "https://example.com", "--executeJS"}, strings.Replace(allowance, "%s", "5", 1) + "."},
		{[]string{"search", "coffee"}, strings.Replace(allowance, "%s", "5", 1) + "."},
	} {
		if got := cost(c.list...); got != c.want {
			t.Errorf("%v: %q, want %q", c.list, got, c.want)
		}
	}
	// A keyless fetch sends no method, which keyless refuses.
	got := dryRunAt(t, map[string]string{"HOME": home}, execCtx{}, "fetch", "https://example.com", "--dry-run", "--json")
	if !strings.Contains(got.output, `"body":{"format":"markdown","url":"https://example.com/"}}`) {
		t.Errorf("a keyless fetch's body: %s", got.output)
	}

	path, _ := keylessStatePath(envOf(map[string]string{"HOME": home}))
	requests, credits := int64(41), int64(87)
	for _, c := range []struct {
		about string
		state keylessState
		left  string
	}{
		{"what was left earlier today", keylessState{RequestsRemaining: &requests, CreditsRemaining: &credits, At: dryRunNow.Add(-28 * time.Minute)}, "; 41 requests and 87 credits were left after this machine's last keyless call, at 14:02 UTC."},
		{"credits alone", keylessState{CreditsRemaining: &credits, At: dryRunNow.Add(-28 * time.Minute)}, "; 87 credits were left after this machine's last keyless call, at 14:02 UTC."},
		{"what was left yesterday", keylessState{RequestsRemaining: &requests, CreditsRemaining: &credits, At: dryRunNow.Add(-15 * time.Hour)}, "."},
		{"a state that says nothing was left", keylessState{At: dryRunNow.Add(-28 * time.Minute)}, "."},
	} {
		if err := writePrivate(path, c.state); err != nil {
			t.Fatal(err)
		}
		if got, want := cost("search", "coffee"), strings.Replace(allowance, "%s", "5", 1)+c.left; got != want {
			t.Errorf("%s: %q, want %q", c.about, got, want)
		}
	}
}

// A part of a page after the first comes from the local copy the first part
// saved, so its dry run would send nothing.
func TestADryRunOfALaterPartSendsNoRequest(t *testing.T) {
	base := api(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat("A line of the page.\n", 100))
	})
	vars := map[string]string{"HOME": t.TempDir(), "STRING_API_KEY": "test-key", "STRING_API_BASE_URL": base}
	if first := runAt(t, []string{"fetch", "https://example.com", "--max-tokens", "50"}, vars, dryRunNow); first.status != 0 {
		t.Fatalf("the first part: exit %d, stderr %q", first.status, first.errors)
	}
	part := []string{"fetch", "https://example.com", "--max-tokens", "50", "--offset", "50", "--dry-run"}
	got := dryRunAt(t, maps.Clone(vars), execCtx{}, part...)
	if want := "# A dry run: string sent nothing.\n# Cost: nothing, from the local copy of the page the first part saved.\n"; got.status != 0 || got.output != want {
		t.Errorf("the second part: exit %d, stdout:\n%s\nwant:\n%s", got.status, got.output, want)
	}
	got = dryRunAt(t, maps.Clone(vars), execCtx{}, append(part, "--json")...)
	if want := `{"dry_run":{"request":null,"cost":"nothing, from the local copy of the page the first part saved"}}` + "\n"; got.output != want {
		t.Errorf("the second part, --json: %s", got.output)
	}
	// Another page has no copy, so its part would be fetched.
	got = dryRunAt(t, maps.Clone(vars), execCtx{}, "fetch", "https://example.org", "--max-tokens", "50", "--offset", "50", "--dry-run")
	if !strings.Contains(got.output, "\nPOST "+base+"/fetch\n") {
		t.Errorf("a part with no copy: %s", got.output)
	}
}

// A dry run prints its request whole: --fields chooses fields of an answer,
// and --events records a wait, and a dry run has neither. fetch's notice
// about --json is left out, since --json already gives JSON.
func TestADryRunPrintsItsRequestWhatever(t *testing.T) {
	for _, list := range [][]string{
		{"search", "coffee", "--fields", "title,url", "--dry-run"},
		{"search", "coffee", "--fields", "title,url", "--dry-run", "--json"},
		{"fetch", "https://example.com", "--format", "json", "--fields", "statusCode", "--dry-run", "--json"},
		{"request", "POST", "https://api.example.com/orders", "--fields", "statusCode", "--dry-run", "--json"},
		{"sitemap", "submit", "https://example.com", "--approve", "--wait", "--events", "--dry-run"},
		{"fetch", "https://example.com", "--dry-run", "--json"},
	} {
		got := dryRunAt(t, map[string]string{"STRING_API_KEY": "test-key"}, execCtx{}, list...)
		whole := strings.HasPrefix(got.output, "# A dry run: string sent nothing.\n# Cost: ") || strings.HasPrefix(got.output, `{"dry_run":{"request":{"method":"POST"`)
		if got.status != 0 || !whole || strings.Contains(got.output, `"type"`) || got.errors != "" {
			t.Errorf("%v: exit %d, stderr %q, stdout:\n%s", list, got.status, got.errors, got.output)
		}
	}
}
