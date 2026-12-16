package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// attributionHeaders are the headers that say how string runs.
var attributionHeaders = []string{"User-Agent", "X-String-CLI-Mode", "X-String-Agent", "X-String-Agent-Raw", "X-String-Command", "X-String-Install-Id"}

// installIDForm is an install id as String reads X-String-Install-Id: a
// random UUID, version 4, in lowercase.
var installIDForm = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// headerLog stands in for String's API and portal on one server and for its
// sign-in service on another, and keeps the attribution headers each request
// carried, by its path.
type headerLog struct {
	mu   sync.Mutex
	seen map[string]map[string]string
}

// start serves both stand-ins, points string at them for this test, and
// returns the address of String's.
func (l *headerLog) start(t *testing.T) string {
	t.Helper()
	l.seen = map[string]map[string]string{}
	serve := func(answers map[string]string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got := map[string]string{}
			for _, name := range attributionHeaders {
				if values := r.Header.Values(name); len(values) > 0 {
					got[name] = strings.Join(values, ",")
				}
			}
			l.mu.Lock()
			l.seen[r.URL.Path] = got
			l.mu.Unlock()
			answer, ok := answers[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, answer)
		}))
		t.Cleanup(server.Close)
		return server.URL
	}
	service := serve(map[string]string{
		"/v1/fetch":          "# Example Domain\n",
		"/v1/sitemap":        `{"jobs":[]}`,
		"/api/oauth/api-key": `{"apiKey":"released-key"}`,
	})
	signIn := serve(map[string]string{
		"/oauth/device_authorization": `{"device_code":"device-1","user_code":"ABCD-EFGH","verification_uri":"https://example.test/device","verification_uri_complete":"https://example.test/device?code=ABCD-EFGH","expires_in":600,"interval":5}`,
		"/oauth/token":                `{"access_token":"access-1"}`,
		"/oauth/userinfo":             `{"email":"dev@localhost"}`,
	})
	auth, portal, client := authURL, portalURL, oauthClientID
	t.Cleanup(func() { authURL, portalURL, oauthClientID = auth, portal, client })
	authURL, portalURL, oauthClientID = signIn, service, "test-client"
	return service
}

// Every request string sends to String, whether to the API or to sign in,
// says that string sent it and how it runs: a person, a script, a CI job, or
// which coding agent. A request to the API or the portal also names the
// command, and carries the install id that string made once and kept; the
// sign-in service gets neither. DO_NOT_TRACK leaves only the version and
// makes no id, and where no id can be kept, requests go without one.
func TestRequestsSayHowStringRuns(t *testing.T) {
	product := "string-cli/" + version
	platform := product + " (" + goruntime.GOOS + "/" + goruntime.GOARCH
	for _, c := range []struct {
		about string
		exec  execCtx
		// unkept makes a directory of the install id's file, which can't
		// be read.
		unkept bool
		want   map[string]string
	}{
		{"a person at a terminal", execCtx{stdinTTY: true, stdoutTTY: true, stderrTTY: true}, false,
			map[string]string{"User-Agent": platform + ")", "X-String-CLI-Mode": "interactive"}},
		{"a script", execCtx{}, false,
			map[string]string{"User-Agent": platform + ")", "X-String-CLI-Mode": "non-interactive"}},
		{"a CI job", execCtx{ci: true}, false,
			map[string]string{"User-Agent": platform + ")", "X-String-CLI-Mode": "ci"}},
		{"Claude Code", execCtx{agent: "claude-code", agentFrom: "AI_AGENT", agentRaw: "claude-code_2-1-322_agent"}, false,
			map[string]string{"User-Agent": platform + "; agent=claude-code)", "X-String-CLI-Mode": "agent", "X-String-Agent": "claude-code", "X-String-Agent-Raw": "claude-code_2-1-322_agent"}},
		{"Codex in a terminal", execCtx{stdinTTY: true, stdoutTTY: true, stderrTTY: true, agent: "codex", agentFrom: "CODEX_CI"}, false,
			map[string]string{"User-Agent": platform + "; agent=codex)", "X-String-CLI-Mode": "agent", "X-String-Agent": "codex"}},
		{"an agent under DO_NOT_TRACK", execCtx{agent: "claude-code", agentFrom: "AI_AGENT", agentRaw: "claude-code_2-1-322_agent", doNotTrack: true}, false,
			map[string]string{"User-Agent": product}},
		{"a script that can't keep an id", execCtx{}, true,
			map[string]string{"User-Agent": platform + ")", "X-String-CLI-Mode": "non-interactive"}},
	} {
		var log headerLog
		base := log.start(t)
		home := t.TempDir()
		kept := filepath.Join(home, ".config", "string", "install-id")
		if c.unkept {
			if err := os.MkdirAll(kept, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		env := map[string]string{"HOME": home, "STRING_API_BASE_URL": base + "/v1"}
		command := func(stdin string, list ...string) {
			t.Helper()
			var stdout, stderr bytes.Buffer
			rt := runtime{
				env:      envOf(env),
				lookPath: func(string) (string, error) { return "/usr/local/bin/string", nil },
				client:   http.DefaultClient,
				stdin:    strings.NewReader(stdin),
				stdout:   &stdout,
				stderr:   &stderr,
				sleep:    func(time.Duration) {},
				exec:     c.exec,
			}
			// login --with-token reads the key from stdin, which a terminal
			// can't give it.
			if list[0] == "login" && stdin != "" {
				rt.exec.stdinTTY = false
			}
			if status := run(list, rt); status != 0 {
				t.Fatalf("%s: string %s: exit %d: %s%s", c.about, strings.Join(list, " "), status, stdout.String(), stderr.String())
			}
		}
		command("", "fetch", "https://example.com")
		command("", "login", "--no-wait")
		command("", "login", "--poll")
		command("test-key\n", "login", "--with-token")

		// Each request that carries an id carries the one in the file.
		data, err := os.ReadFile(kept)
		id := strings.TrimSpace(string(data))
		switch {
		case c.exec.doNotTrack && !errors.Is(err, fs.ErrNotExist):
			t.Errorf("%s: DO_NOT_TRACK kept an install id: %q, %v", c.about, data, err)
		case !c.exec.doNotTrack && !c.unkept && !installIDForm.MatchString(id):
			t.Errorf("%s: the install id kept is %q, %v", c.about, data, err)
		}
		// The command each path's request names, and none for the sign-in
		// service's.
		for path, named := range map[string]string{
			"/v1/fetch":                   "fetch",
			"/oauth/device_authorization": "",
			"/oauth/token":                "",
			"/api/oauth/api-key":          "login",
			"/oauth/userinfo":             "",
			"/v1/sitemap":                 "login",
		} {
			got, sent := log.seen[path]
			if !sent {
				t.Errorf("%s: nothing reached %s", c.about, path)
				continue
			}
			want := maps.Clone(c.want)
			// The mode is how this one command ran: login --with-token took
			// stdin from a pipe.
			if path == "/v1/sitemap" && want["X-String-CLI-Mode"] == "interactive" {
				want["X-String-CLI-Mode"] = "non-interactive"
			}
			if named != "" && !c.exec.doNotTrack {
				want["X-String-Command"] = named
				if id != "" {
					want["X-String-Install-Id"] = id
				}
			}
			for _, name := range attributionHeaders {
				if got[name] != want[name] {
					t.Errorf("%s: %s carried %s %q, want %q", c.about, path, name, got[name], want[name])
				}
			}
		}
	}
}

// The download host gets the same User-Agent as every request to String, and
// none of the X-String headers, which it doesn't read.
func TestDownloadsCarryOnlyTheUserAgent(t *testing.T) {
	product := "string-cli/" + version
	platform := product + " (" + goruntime.GOOS + "/" + goruntime.GOARCH
	for _, c := range []struct {
		about string
		exec  execCtx
		want  string
	}{
		{"a person at a terminal", execCtx{stdinTTY: true, stdoutTTY: true, stderrTTY: true}, platform + ")"},
		{"Claude Code", execCtx{agent: "claude-code", agentFrom: "AI_AGENT", agentRaw: "claude-code_2-1-322_agent"}, platform + "; agent=claude-code)"},
		{"an agent under DO_NOT_TRACK", execCtx{agent: "claude-code", agentFrom: "AI_AGENT", agentRaw: "claude-code_2-1-322_agent", doNotTrack: true}, product},
	} {
		var got http.Header
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Clone()
			io.WriteString(w, "0.3.1\n")
		}))
		// The run has a command and an install id, which the host gets
		// neither of.
		rt := runtime{client: server.Client(), exec: c.exec, command: "update", installID: func() string { return "5f0c3a9e-8b1d-4e2a-9c7f-1a2b3c4d5e6f" }}
		response, err := updater{rt: rt, base: server.URL}.open(context.Background(), "/stable")
		if err != nil {
			t.Fatalf("%s: %v", c.about, err)
		}
		response.Body.Close()
		// Close waits for the handler, so got is safe to read after it.
		server.Close()
		if agent := got.Get("User-Agent"); agent != c.want {
			t.Errorf("%s: User-Agent %q, want %q", c.about, agent, c.want)
		}
		for name := range got {
			if strings.HasPrefix(name, "X-String") {
				t.Errorf("%s: the download host got %s", c.about, name)
			}
		}
	}
}

// A request names its command as String reads X-String-Command: the words of
// one of the commands string's help lists, one to four lowercase words, and
// never what was typed after them.
func TestRequestsNameTheCommandAndNothingTypedAfterIt(t *testing.T) {
	form := regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}( [a-z][a-z0-9_-]{0,31}){0,3}$`)
	for _, l := range leaves {
		list := append(l.words(), "https://example.com/private?q=secret", "--limit", "5")
		if got := commandName(list); got != l.path || !form.MatchString(got) {
			t.Errorf("string %s: X-String-Command %q, want %q", strings.Join(list, " "), got, l.path)
		}
	}
	// string integrations alone lists the sites.
	if got := commandName([]string{"integrations"}); got != "integrations list" {
		t.Errorf("string integrations: X-String-Command %q, want integrations list", got)
	}
}

// Two runs that start at once on a new install keep one id between them, so
// that the install counts once: an id already kept is never replaced.
func TestAnInstallIDOnceKeptIsNeverReplaced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "string", installIDFile)
	if kept, err := keepFirst(path, []byte("first\n")); err != nil || string(kept) != "first\n" {
		t.Fatalf("the first run kept %q, %v", kept, err)
	}
	if kept, err := keepFirst(path, []byte("second\n")); err != nil || string(kept) != "first\n" {
		t.Errorf("the second run kept %q, %v, not the first run's id", kept, err)
	}
}
