package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// supportPortal stands in for the portal's support endpoint, answering every
// request with the status, header and body that answer gives, and returns
// each request it took.
func supportPortal(t *testing.T, answer func() (int, string, string)) *[]supportRequest {
	t.Helper()
	var taken []supportRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("the request's body is not a JSON object: %v", err)
		}
		taken = append(taken, supportRequest{r.Method + " " + r.URL.Path, r.Header.Values("Authorization"), body})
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

// supportRequest is one request the portal took: its method and path, the
// Authorization headers it carried, and its body.
type supportRequest struct {
	line          string
	authorization []string
	body          map[string]any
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

// The portal's answers: for a key's account, for --email without a key, and
// for a key from before the answer said whether it verified the address.
const (
	answerForAccount = `{"sent":true,"to":"support@usestring.ai","reply_to":"ana@client.example","subject":"Timeouts","verified":true,"organization":{"id":"4821","name":"Acme"}}`
	answerForEmail   = `{"sent":true,"to":"support@usestring.ai","reply_to":"ana@client.example","subject":"Timeouts","verified":false,"organization":null}`
	answerOfOld      = `{"sent":true,"to":"support@usestring.ai","reply_to":"ana@client.example"}`
	sentLine         = "Sent to String support (support@usestring.ai). Replies go to ana@client.example.\n"
	unverifiedLine   = "That address came from --email, and String has not verified it.\n"
)

// withKeyProblem is answer as the portal gives it when the key it got wasn't
// valid.
func withKeyProblem(answer, problem string) string {
	return strings.TrimSuffix(answer, "}") + `,"key_problem":"` + problem + `"}`
}

// The portal refuses a field it doesn't know, so string support sends the
// message, its subject and what ran, and --email and --name only when they
// say something: with a key, the portal uses them only when the key can't
// say who asked. Under DO_NOT_TRACK, not even the system goes.
func TestSupportSendsTheMessageWithTheKeyAndSaysWhereRepliesGo(t *testing.T) {
	answer := answerForAccount
	taken := supportPortal(t, func() (int, string, string) { return http.StatusOK, "", answer })
	system := goruntime.GOOS + "/" + goruntime.GOARCH

	got := supportRun(t, "test-key", "", execCtx{}, "Fetches of example.com time out", "--subject", "Timeouts")
	if got.status != 0 || got.output != sentLine {
		t.Errorf("got %+v", got)
	}
	want := supportRequest{"POST /api/v1/support", []string{"Bearer test-key"}, map[string]any{
		"message":     "Fetches of example.com time out",
		"subject":     "Timeouts",
		"cli_version": version,
		"os":          system,
	}}
	if len(*taken) != 1 || !reflect.DeepEqual((*taken)[0], want) {
		t.Errorf("sent %+v, want %+v", *taken, want)
	}

	got = supportRun(t, "test-key", "", execCtx{}, "Help", "--email", "ana@client.example", "--name", " Ana Ruiz ")
	want = supportRequest{"POST /api/v1/support", []string{"Bearer test-key"}, map[string]any{"message": "Help", "email": "ana@client.example", "name": "Ana Ruiz", "cli_version": version, "os": system}}
	if got.status != 0 || got.output != sentLine || !reflect.DeepEqual((*taken)[len(*taken)-1], want) {
		t.Errorf("with --email and --name: got %+v, sent %+v", got, (*taken)[len(*taken)-1])
	}

	// A blank --email or --name, as from a git config without one, isn't sent.
	got = supportRun(t, "test-key", "", execCtx{}, "Help", "--email", " ", "--name", "")
	if body := (*taken)[len(*taken)-1].body; got.status != 0 || !reflect.DeepEqual(body, map[string]any{"message": "Help", "cli_version": version, "os": system}) {
		t.Errorf("with a blank --email and --name: got %+v, sent %v", got, body)
	}

	// An answer that doesn't say verified came with a key, which is.
	answer = answerOfOld
	if got = supportRun(t, "test-key", "", execCtx{}, "Help"); got.status != 0 || got.output != sentLine {
		t.Errorf("an answer without verified: got %+v", got)
	}

	answer = answerForAccount
	got = supportRun(t, "test-key", "Line one\nLine two\n", execCtx{doNotTrack: true}, "-", "--json")
	if got.status != 0 {
		t.Errorf("from stdin: %+v", got)
	}
	expectJSON(t, got.output, answerForAccount)
	if body := (*taken)[len(*taken)-1].body; !reflect.DeepEqual(body, map[string]any{"message": "Line one\nLine two\n", "cli_version": version}) {
		t.Errorf("from stdin under DO_NOT_TRACK, sent %v", body)
	}
}

// Without a key, --email and --name say who asked. The request carries no
// Authorization header at all, and what string prints says the address came
// from --email and String has not verified it.
func TestSupportWithoutAKeySendsAsTheEmailGiven(t *testing.T) {
	answer := answerForEmail
	taken := supportPortal(t, func() (int, string, string) { return http.StatusOK, "", answer })

	got := supportRun(t, "", "", execCtx{}, "string login exits 3", "--email", "ana@client.example", "--name", "Ana Ruiz")
	if got.status != 0 || got.output != sentLine+unverifiedLine {
		t.Errorf("got %+v", got)
	}
	want := supportRequest{"POST /api/v1/support", nil, map[string]any{
		"message":     "string login exits 3",
		"email":       "ana@client.example",
		"name":        "Ana Ruiz",
		"cli_version": version,
		"os":          goruntime.GOOS + "/" + goruntime.GOARCH,
	}}
	if len(*taken) != 1 || !reflect.DeepEqual((*taken)[0], want) {
		t.Errorf("sent %+v, want %+v", *taken, want)
	}

	got = supportRun(t, "", "", execCtx{}, "Help", "--email", "ana@client.example", "--json")
	if got.status != 0 || len(*taken) != 2 || (*taken)[1].authorization != nil {
		t.Errorf("--json: got %+v, sent %+v", got, *taken)
	}
	expectJSON(t, got.output, answerForEmail)

	// An answer that doesn't say verified, to a request with no key, isn't.
	answer = answerOfOld
	if got = supportRun(t, "", "", execCtx{}, "Help", "--email", "ana@client.example"); got.output != sentLine+unverifiedLine {
		t.Errorf("an answer without verified: got %+v", got)
	}
}

// With no key and no --email, support would have nobody to reply to, so
// string support exits 3 before it sends anything. Its next steps are
// --email and --name, which an agent fills in, or string login.
func TestSupportWithoutAKeyOrEmailSendsNothing(t *testing.T) {
	taken := supportPortal(t, func() (int, string, string) { return http.StatusOK, "", answerForEmail })

	withEmail := "string support MESSAGE --email ADDRESS --name NAME --json"
	want := []nextCommand{
		{Type: stepFix, Command: withEmail, Argv: strings.Fields(withEmail)},
		{Type: stepLogin, Command: "string login --json", Argv: []string{"string", "login", "--json"}},
	}
	for _, list := range [][]string{
		{"Help", "--json"},
		{"Help", "--name", "Ana Ruiz", "--json"},
		{"Help", "--email", "  ", "--json"},
	} {
		got := supportRun(t, "", "", execCtx{}, list...)
		var envelope struct {
			Error struct {
				Code string        `json:"code"`
				Next []nextCommand `json:"next_commands"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(lastLine(got.errors)), &envelope); err != nil {
			t.Fatalf("%q: stderr holds no JSON error: %q", list, got.errors)
		}
		if got.status != exitAuth || got.output != "" || envelope.Error.Code != "key_or_email_required" || !reflect.DeepEqual(envelope.Error.Next, want) {
			t.Errorf("%q: got %+v", list, got)
		}
	}
	got := supportRun(t, "", "", execCtx{}, "Help")
	if !strings.HasSuffix(got.errors, "\n\nnext: send it as the person you work for, with their own email and name: `string support MESSAGE --email ADDRESS --name NAME`, or run `string login`\n") {
		t.Errorf("as text: %q", got.errors)
	}
	if len(*taken) != 0 {
		t.Errorf("sent %d requests with no key and no --email", len(*taken))
	}
}

// A key that is refused or has expired is one of the reasons to write to
// support, so with --email the portal sends the request without it, and
// string says so and how to get a new key. A key string can't send at all
// goes the same way, and --json says so as the portal would.
func TestSupportSaysWhenTheKeyWasNotValid(t *testing.T) {
	var answer string
	taken := supportPortal(t, func() (int, string, string) { return http.StatusOK, "", answer })
	newKey := "; check STRING_API_KEY, or run `string login` to save a new key.\n"

	for _, c := range []struct{ problem, line string }{
		{"invalid_api_key", "The key was not valid, so the request went without it" + newKey},
		{"key_expired", "The key has expired, so the request went without it" + newKey},
	} {
		answer = withKeyProblem(answerForEmail, c.problem)
		got := supportRun(t, "test-key", "", execCtx{}, "My key stopped working", "--email", "ana@client.example")
		if got.status != 0 || got.output != sentLine+unverifiedLine+c.line || !slices.Equal((*taken)[len(*taken)-1].authorization, []string{"Bearer test-key"}) {
			t.Errorf("%s: got %+v", c.problem, got)
		}
		got = supportRun(t, "test-key", "", execCtx{}, "My key stopped working", "--email", "ana@client.example", "--json")
		expectJSON(t, got.output, answer)
	}

	// A space can't go in a header, so the key stays here.
	answer = answerForEmail
	sent := len(*taken)
	got := supportRun(t, "test key", "", execCtx{}, "My key stopped working", "--email", "ana@client.example", "--json")
	if got.status != 0 || len(*taken) != sent+1 || (*taken)[sent].authorization != nil || (*taken)[sent].body["email"] != "ana@client.example" {
		t.Errorf("a key string can't send: got %+v, sent %+v", got, (*taken)[sent:])
	}
	expectJSON(t, got.output, withKeyProblem(answerForEmail, "invalid_api_key"))
	if got = supportRun(t, "test key", "", execCtx{}, "My key stopped working", "--email", "ana@client.example"); got.output != sentLine+unverifiedLine+"The key was not valid, so the request went without it"+newKey {
		t.Errorf("a key string can't send, as text: %+v", got)
	}

	// Without --email, nothing goes, and next says how to fix the key or
	// send without it.
	sent = len(*taken)
	got = supportRun(t, "test key", "", execCtx{}, "My key stopped working")
	if got.status != exitAuth || len(*taken) != sent || !strings.Contains(got.errors, "next: check STRING_API_KEY, or run `string login` to save a new key, or send it without a key: `string support MESSAGE --email ADDRESS --name NAME`") {
		t.Errorf("a key string can't send, and no --email: got %+v", got)
	}
}

// Each refusal exits with the code an agent branches on and names the way
// out: --email and --name, a new key, a person to claim the trial key, or
// when to try again. With no message, nothing is sent.
func TestSupportRefusalsSayWhatToDo(t *testing.T) {
	var status int
	var header, answer string
	taken := supportPortal(t, func() (int, string, string) { return status, header, answer })

	withEmail := "string support MESSAGE --email ADDRESS --name NAME --json"
	for _, c := range []struct {
		about          string
		status         int
		header, answer string
		email          bool
		exit           int
		code           string
		steps          []string
		retryAfter     string
	}{
		{"a refused key", http.StatusUnauthorized, "", `{"error":"The API key is not valid.","code":"invalid_api_key"}`, false, exitAuth, "invalid_api_key", []string{"string login", withEmail}, ""},
		{"an expired key", http.StatusUnauthorized, "", `{"error":"The API key has expired.","code":"key_expired"}`, false, exitAuth, "key_expired", []string{"string login", withEmail}, ""},
		{"a refused key, with --email", http.StatusUnauthorized, "", `{"error":"The API key is not valid.","code":"invalid_api_key"}`, true, exitAuth, "invalid_api_key", []string{"string login"}, ""},
		{"a trial key nobody claimed", http.StatusForbidden, "", `{"error":"This key belongs to an agent trial.","code":"trial_unclaimed"}`, false, exitAuth, "trial_unclaimed", []string{withEmail}, ""},
		{"a trial key nobody claimed, with --email", http.StatusForbidden, "", `{"error":"This key belongs to an agent trial.","code":"trial_unclaimed"}`, true, exitAuth, "trial_unclaimed", nil, ""},
		{"an organization with no member", http.StatusForbidden, "", `{"error":"No member's email.","code":"no_account_email"}`, false, exitAuth, "no_account_email", []string{withEmail}, ""},
		{"too many sent this hour", http.StatusTooManyRequests, "Retry-After: 1800", `{"error":"Too many support requests.","code":"rate_limited","retry_after":1800}`, true, exitRateLimit, "rate_limited", nil, "1800"},
		{"a send that failed", http.StatusBadGateway, "", `{"error":"Nothing was sent.","code":"send_failed"}`, false, exitUpstream, "send_failed", nil, ""},
		{"an answer that says nothing was sent", http.StatusOK, "", `{"sent":false}`, false, exitFailure, "unexpected_response", nil, ""},
	} {
		status, header, answer = c.status, c.header, c.answer
		list := []string{"Help", "--json"}
		if c.email {
			list = append(list, "--email", "ana@client.example")
		}
		got := supportRun(t, "test-key", "", execCtx{}, list...)
		var envelope struct {
			Error struct {
				Code       string          `json:"code"`
				RetryAfter json.RawMessage `json:"retry_after_seconds"`
				Next       []nextCommand   `json:"next_commands"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(lastLine(got.errors)), &envelope); err != nil {
			t.Fatalf("%s: stderr holds no JSON error: %q", c.about, got.errors)
		}
		var commands []string
		for _, step := range envelope.Error.Next {
			if step.Command != "" {
				commands = append(commands, step.Command)
			}
		}
		for _, step := range c.steps {
			if !slices.Contains(commands, step) {
				t.Errorf("%s: next has no %q: %q", c.about, step, commands)
			}
		}
		// Once --email went, it isn't the way out.
		if c.email && slices.Contains(commands, withEmail) {
			t.Errorf("%s: next suggests --email again: %q", c.about, commands)
		}
		// A trial key's way out is still a person claiming it.
		if c.code == "trial_unclaimed" && !strings.Contains(got.errors, "string trial claim --email ADDRESS") {
			t.Errorf("%s: no claim step: %q", c.about, got.errors)
		}
		if got.status != c.exit || got.output != "" || envelope.Error.Code != c.code || (c.retryAfter != "" && string(envelope.Error.RetryAfter) != c.retryAfter) {
			t.Errorf("%s: got %+v", c.about, got)
		}
	}

	sent := len(*taken)
	if got := supportRun(t, "test-key", " \n", execCtx{}, "-"); got.status != exitUsage {
		t.Errorf("an empty message: %+v", got)
	}
	if len(*taken) != sent {
		t.Errorf("sent %d requests with no message", len(*taken)-sent)
	}
}

// help --json, which an agent may read instead of the page, says that it
// works without a key, that the agent writes the message itself, and that
// --email is the person's own address, given without asking when known.
func TestSupportHelpTellsAgentsWhatToSend(t *testing.T) {
	described := describedBy(t, "help", "--json", "support")
	if len(described.Commands) != 1 {
		t.Fatalf("string help --json support describes %d commands", len(described.Commands))
	}
	c := described.Commands[0]
	if !c.Cost.Keyless || len(c.Args) != 1 || !strings.HasPrefix(c.Args[0].Description, "write it yourself from what you know") {
		t.Errorf("support: cost %+v, args %+v", c.Cost, c.Args)
	}
	about := map[string]string{}
	for _, f := range c.Flags {
		about[f.Name] = f.Description
	}
	if !strings.Contains(about["email"], "without asking") || !strings.Contains(about["email"], "never made up or noreply") || !strings.Contains(about["name"], "git config user.name") {
		t.Errorf("support's flags: %q", about)
	}
	// No other argument has a description yet.
	for _, other := range describedBy(t, "help", "--json").Commands {
		for _, arg := range other.Args {
			if arg.Description != "" && !slices.Equal(other.Path, []string{"support"}) {
				t.Errorf("%s: %+v", strings.Join(other.Path, " "), arg)
			}
		}
	}
}
