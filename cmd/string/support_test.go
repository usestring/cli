package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	goruntime "runtime"
	"strings"
	"testing"
	"time"
)

// supportPortal stands in for the portal's support endpoint, answering every
// request with the status, header and body that answer gives, and returns
// each request it took: its method, path and Authorization, and its body.
func supportPortal(t *testing.T, answer func() (int, string, string)) *[]supportRequest {
	t.Helper()
	var taken []supportRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("the request's body is not a JSON object: %v", err)
		}
		taken = append(taken, supportRequest{r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization"), body})
		status, header, text := answer()
		if name, value, ok := strings.Cut(header, ": "); ok {
			w.Header().Set(name, value)
		}
		w.WriteHeader(status)
		io.WriteString(w, text)
	}))
	t.Cleanup(server.Close)
	previous := portalURL
	t.Cleanup(func() { portalURL = previous })
	portalURL = server.URL
	return &taken
}

type supportRequest struct {
	line string
	body map[string]any
}

// supportRun runs string support with key, which may be empty, and stdin.
func supportRun(t *testing.T, key, stdin string, exec execCtx, list ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := run(append([]string{"support"}, list...), runtime{
		env:    envOf(map[string]string{"HOME": t.TempDir(), "STRING_API_KEY": key}),
		client: http.DefaultClient,
		stdin:  strings.NewReader(stdin),
		stdout: &stdout,
		stderr: &stderr,
		sleep:  func(time.Duration) {},
		exec:   exec,
	})
	return result{status, stdout.String(), stderr.String()}
}

// The portal refuses a field it doesn't know and takes no address from the
// CLI, so string support sends the message, its subject and what ran, and
// nothing else: under DO_NOT_TRACK, not even the system.
func TestSupportSendsTheMessageWithTheKeyAndSaysWhereRepliesGo(t *testing.T) {
	const receipt = `{"sent":true,"to":"support@usestring.ai","reply_to":"ana@client.example","subject":"Timeouts","organization":{"id":"4821","name":"Acme"}}`
	taken := supportPortal(t, func() (int, string, string) { return http.StatusOK, "", receipt })

	got := supportRun(t, "test-key", "", execCtx{}, "Fetches of example.com time out", "--subject", "Timeouts")
	if got.status != 0 || !strings.Contains(got.output, "support@usestring.ai") || !strings.Contains(got.output, "ana@client.example") {
		t.Errorf("got %+v", got)
	}
	want := supportRequest{"POST /api/v1/support Bearer test-key", map[string]any{
		"message":     "Fetches of example.com time out",
		"subject":     "Timeouts",
		"cli_version": version,
		"os":          goruntime.GOOS + "/" + goruntime.GOARCH,
	}}
	if len(*taken) != 1 || !reflect.DeepEqual((*taken)[0], want) {
		t.Errorf("sent %+v, want %+v", *taken, want)
	}

	got = supportRun(t, "test-key", "Line one\nLine two\n", execCtx{doNotTrack: true}, "-", "--json")
	if got.status != 0 {
		t.Errorf("from stdin: %+v", got)
	}
	expectJSON(t, got.output, receipt)
	if body := (*taken)[len(*taken)-1].body; !reflect.DeepEqual(body, map[string]any{"message": "Line one\nLine two\n", "cli_version": version}) {
		t.Errorf("from stdin under DO_NOT_TRACK, sent %v", body)
	}
}

// Each refusal exits with the code an agent branches on and names the way
// out: a new key, a person to claim the trial key, or when to try again. With
// no key or no message, nothing is sent.
func TestSupportRefusalsSayWhatToDo(t *testing.T) {
	var status int
	var header, answer string
	taken := supportPortal(t, func() (int, string, string) { return status, header, answer })

	for _, c := range []struct {
		about                  string
		status                 int
		header, answer         string
		exit                   int
		code, step, retryAfter string
	}{
		{"a refused key", http.StatusUnauthorized, "", `{"error":"The API key is not valid.","code":"invalid_api_key"}`, exitAuth, "invalid_api_key", "string login", ""},
		{"a trial key nobody claimed", http.StatusForbidden, "", `{"error":"This key belongs to an agent trial.","code":"trial_unclaimed"}`, exitAuth, "trial_unclaimed", "string trial claim --email", ""},
		{"five sent this hour", http.StatusTooManyRequests, "Retry-After: 1800", `{"error":"Too many support requests.","code":"rate_limited","retry_after":1800}`, exitRateLimit, "rate_limited", "", "1800"},
		{"a send that failed", http.StatusBadGateway, "", `{"error":"Nothing was sent.","code":"send_failed"}`, exitUpstream, "send_failed", "", ""},
		{"an answer that says nothing was sent", http.StatusOK, "", `{"sent":false}`, exitFailure, "unexpected_response", "", ""},
	} {
		status, header, answer = c.status, c.header, c.answer
		got := supportRun(t, "test-key", "", execCtx{}, "Help", "--json")
		var envelope struct {
			Error struct {
				Code       string          `json:"code"`
				RetryAfter json.RawMessage `json:"retry_after_seconds"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(lastLine(got.errors)), &envelope); err != nil {
			t.Fatalf("%s: stderr holds no JSON error: %q", c.about, got.errors)
		}
		if got.status != c.exit || got.output != "" || envelope.Error.Code != c.code || !strings.Contains(got.errors, c.step) || (c.retryAfter != "" && string(envelope.Error.RetryAfter) != c.retryAfter) {
			t.Errorf("%s: got %+v", c.about, got)
		}
	}

	sent := len(*taken)
	if got := supportRun(t, "", "", execCtx{}, "Help"); got.status != exitAuth {
		t.Errorf("no key: %+v", got)
	}
	if got := supportRun(t, "test-key", " \n", execCtx{}, "-"); got.status != exitUsage {
		t.Errorf("an empty message: %+v", got)
	}
	if len(*taken) != sent {
		t.Errorf("sent %d requests with no key or no message", len(*taken)-sent)
	}
}
