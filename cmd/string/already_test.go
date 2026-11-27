package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// jobAPI answers for job-1, whose status is the first of statuses and moves
// on one at each read after the first, and notes each request in calls. A
// read of a job in partial_state, whose approval didn't complete, gets the
// API's 409, and one in no_answer gets no answer at all.
func jobAPI(t *testing.T, calls *[]string, statuses ...string) string {
	t.Helper()
	reads := 0
	return api(t, func(w http.ResponseWriter, r *http.Request) {
		*calls = append(*calls, r.Method+" "+r.URL.Path)
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/sitemap/job-1":
			status := statuses[min(reads, len(statuses)-1)]
			reads++
			switch status {
			case "partial_state":
				w.WriteHeader(http.StatusConflict)
				fmt.Fprint(w, `{"jobId":"job-1","status":"partial_state","error":"The approval did not complete. Retry the approve call."}`)
			case "no_answer":
				if connection, _, err := w.(http.Hijacker).Hijack(); err == nil {
					connection.Close()
				}
			default:
				fmt.Fprintf(w, `{"jobId":"job-1","status":%q}`, status)
			}
		case "POST /v1/sitemap/job-1/approve":
			fmt.Fprint(w, `{"jobId":"job-1","status":"running"}`)
		case "DELETE /v1/sitemap/job-1":
			fmt.Fprint(w, `{"jobId":"job-1","status":"canceled"}`)
		default:
			http.NotFound(w, r)
		}
	})
}

// Approving a crawl that was approved, as one that runs or has ended after it
// ran, or canceling one that was canceled, reads the job, sends nothing that
// changes it, and succeeds. The job's JSON says "unchanged":true, and stderr
// says so to a person. In any other state the call goes out as before.
func TestApprovingOrCancelingAgainChangesNothing(t *testing.T) {
	approved := "The crawl job-1 was already approved, so approving it again changes nothing and adds no charge.\n"
	canceled := "The crawl job-1 was already canceled, so canceling it again changes nothing.\n"
	read, approve, cancel := "GET /v1/sitemap/job-1", "POST /v1/sitemap/job-1/approve", "DELETE /v1/sitemap/job-1"
	for _, c := range []struct {
		action, status string
		calls          []string
		said           string
	}{
		{"approve", "running", []string{read}, approved},
		{"approve", "completed", []string{read}, approved},
		{"approve", "token_cap_exceeded", []string{read}, approved},
		{"approve", "awaiting_approval", []string{read, approve}, ""},
		{"approve", "canceled", []string{read, approve}, ""},
		{"cancel", "canceled", []string{read}, canceled},
		{"cancel", "running", []string{read, cancel}, ""},
		{"cancel", "awaiting_approval", []string{read, cancel}, ""},
		// The API asks for the approval again when it didn't complete.
		{"approve", "partial_state", []string{read, approve}, ""},
		{"cancel", "partial_state", []string{read, cancel}, ""},
	} {
		var calls []string
		got := invoke(t, []string{"sitemap", c.action, "job-1"}, jobAPI(t, &calls, c.status), "test-key")
		job, _ := decode(t, got.output).(map[string]any)
		unchanged, marked := job["unchanged"]
		if got.status != 0 || !slices.Equal(calls, c.calls) || (c.said != "") != marked || marked && unchanged != true || !strings.HasPrefix(got.errors, c.said) || c.said == "" && strings.Contains(got.errors, "already") {
			t.Errorf("sitemap %s on a job %s: exit %d, sent %v, want %v\nstdout %s\nstderr %s", c.action, c.status, got.status, calls, c.calls, got.output, got.errors)
		}
	}

	// A wait on a crawl that was approved follows it without approving again.
	var calls []string
	got := runCrawl(jobAPI(t, &calls, "running", "running", "completed"), execCtx{}, "sitemap", "approve", "job-1", "--wait")
	job, _ := decode(t, got.output).(map[string]any)
	if got.status != 0 || slices.Contains(calls, approve) || job["status"] != "completed" || job["unchanged"] != true || !strings.HasPrefix(got.errors, approved+"job job-1 · running · resume: string sitemap status job-1 --wait\n") {
		t.Errorf("sitemap approve job-1 --wait on a job that runs: exit %d, sent %v\nstdout %s\nstderr %s", got.status, calls, got.output, got.errors)
	}

	// Under -q and --json, stderr keeps to its usual lines, and the JSON says it.
	for _, list := range [][]string{{"sitemap", "approve", "job-1", "-q"}, {"sitemap", "cancel", "job-1", "--json"}} {
		calls = nil
		status := map[string]string{"approve": "running", "cancel": "canceled"}[list[1]]
		got := invoke(t, list, jobAPI(t, &calls, status), "test-key")
		job, _ := decode(t, got.output).(map[string]any)
		if got.status != 0 || len(calls) != 1 || job["unchanged"] != true || strings.Contains(got.errors, "already") || list[3] == "-q" && got.errors != "" {
			t.Errorf("string %s: exit %d, sent %v\nstdout %s\nstderr %q", strings.Join(list, " "), got.status, calls, got.output, got.errors)
		}
	}

	// A read that gets no answer ends the command before it sends anything.
	calls = nil
	got = invoke(t, []string{"sitemap", "approve", "job-1"}, jobAPI(t, &calls, "no_answer"), "test-key")
	if got.status != exitFailure || !slices.Equal(calls, []string{read}) || got.output != "" || !strings.HasPrefix(got.errors, "error: string lost the connection to ") {
		t.Errorf("sitemap approve job-1 when the read gets no answer: exit %d, sent %v\nstdout %s\nstderr %s", got.status, calls, got.output, got.errors)
	}
}
