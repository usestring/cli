package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// initHome makes a home with Claude Code, Codex, Cursor and Gemini CLI in it,
// and the copy of the skill that a release before 0.3 put in ~/.gemini/skills.
func initHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	put(t, home, map[string]string{
		".claude/settings.json":              "{}",
		".codex/config.toml":                 "model = \"gpt-5\"\n",
		".cursor/mcp.json":                   "{}",
		".gemini/skills/string-cli/SKILL.md": olderSkill,
	})
	return home
}

// initIn runs string init with args in home, where claude and string are on
// PATH, and returns what it printed and the programs it ran. Running one
// changes nothing, so the files afterwards show what init itself wrote, and
// any request fails the test.
func initIn(t *testing.T, home string, env map[string]string, args ...string) (result, [][]string) {
	t.Helper()
	vars := map[string]string{"HOME": home}
	maps.Copy(vars, env)
	var stdout, stderr bytes.Buffer
	var ran [][]string
	status := run(append([]string{"init"}, args...), runtime{
		env:      envOf(vars),
		lookPath: func(name string) (string, error) { return "/opt/bin/" + name, nil },
		program: func(name string, args ...string) ([]byte, error) {
			ran = append(ran, append([]string{name}, args...))
			return nil, nil
		},
		client: &http.Client{Transport: noNetwork{t}},
		stdout: &stdout,
		stderr: &stderr,
	})
	return result{status, stdout.String(), stderr.String()}, ran
}

// initDecoded is the initResult that init printed, failing the test unless
// it printed exactly one JSON object on one line, and nothing on stderr.
func initDecoded(t *testing.T, got result) initResult {
	t.Helper()
	var decoded initResult
	if got.status != 0 || got.errors != "" || strings.Count(got.output, "\n") != 1 || !strings.HasSuffix(got.output, "}\n") || json.Unmarshal([]byte(got.output), &decoded) != nil {
		t.Fatalf("want exit 0 and one JSON object on stdout; got %+v", got)
	}
	return decoded
}

// snapshot is every file and directory under root, with its mode, its time
// and, for a file, its contents: what a command changed changes it.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	found := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		found[path] = fmt.Sprint(info.Mode(), " ", info.ModTime().UnixNano())
		if entry.Type().IsRegular() {
			data, err := os.ReadFile(path)
			found[path] += " " + string(data)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// An agent reads what init did for each agent from one object, in the words
// it can act on: which copy of the skill each agent reads, whether its MCP
// server was added or what to run for it, the key, and what to run next.
func TestInitJSONSaysWhatItDidForEachAgent(t *testing.T) {
	home := initHome(t)

	got, ran := initIn(t, home, map[string]string{"STRING_API_KEY": "test-key"}, "--json")

	path := func(parts ...string) string {
		return string(plainJSON(filepath.Join(append([]string{home}, parts...)...)))
	}
	shared := path(".agents", "skills", "string-cli", "SKILL.md")
	docs := `"mcp":{"status":"manual","docs":"https://docs.usestring.ai/mcp/remote"}`
	want := `{"ok":true,"dryRun":false,"agents":[` +
		`{"name":"codex","detected":true,"skill":{"path":` + shared + `,"status":"installed"},"mcp":{"status":"added","command":"codex mcp add string --url \"https://mcp.usestring.ai?login\""}},` +
		`{"name":"claude-code","detected":true,"skill":{"path":` + path(".claude", "skills", "string-cli", "SKILL.md") + `,"status":"installed"},"mcp":{"status":"added","command":"claude mcp add --transport http --scope user string \"https://mcp.usestring.ai?login\""}},` +
		`{"name":"cursor","detected":true,"skill":{"path":` + shared + `,"status":"shared"},` + docs + `},` +
		`{"name":"gemini-cli","detected":true,"skill":{"path":` + shared + `,"status":"shared","removedDuplicate":` + path(".gemini", "skills", "string-cli") + `},"mcp":{"status":"added","command":"gemini mcp add --scope user --transport http string \"https://mcp.usestring.ai?login\""}}],` +
		`"auth":{"status":"key"},` +
		`"next_commands":[{"type":"read","command":"string fetch https://example.com","argv":["string","fetch","https://example.com"],"why":"checks that string and its key work"}]}` + "\n"
	if got.status != 0 || got.errors != "" || got.output != want {
		t.Errorf("exit %d, stderr %q, and stdout:\n%s\nwant:\n%s", got.status, got.errors, got.output, want)
	}

	// It did what it says.
	if want := [][]string{
		{"/opt/bin/claude", "mcp", "add", "--transport", "http", "--scope", "user", "string", "https://mcp.usestring.ai?login"},
		{"/opt/bin/gemini", "mcp", "add", "--scope", "user", "--transport", "http", "string", "https://mcp.usestring.ai?login"},
	}; !reflect.DeepEqual(ran, want) {
		t.Errorf("ran %q, want %q", ran, want)
	}
	for _, dir := range []string{".agents", ".claude"} {
		if got := skillAt(filepath.Join(home, dir, "skills", "string-cli", "SKILL.md")); got != embeddedSkill(t) {
			t.Errorf("%s holds %.30q, want this release's skill", dir, got)
		}
	}
	if there(home, ".gemini/skills/string-cli") || there(home, ".cursor/skills") {
		t.Error("a copy of the skill is left where an agent would find two")
	}
	mcpFile(t, home, mcpConfigFile, "model = \"gpt-5\"\n\n[mcp_servers.string]\nurl = \"https://mcp.usestring.ai?login\"\n")
}

// A dry run writes nothing, runs nothing and sends nothing. It says what the
// run would do, file by file and command by command, and the statuses in its
// JSON are the ones the run then reports.
func TestInitDryRunChangesNothingAndSaysWhatTheRunWillDo(t *testing.T) {
	home := initHome(t)
	before := snapshot(t, home)

	text, ran := initIn(t, home, nil, "--dry-run")
	asJSON, ranToo := initIn(t, home, nil, "--dry-run", "--json")

	skill := func(dir ...string) string {
		return filepath.Join(append(append([]string{home}, dir...), "skills", "string-cli")...)
	}
	want := "A dry run: string init changed nothing.\n" +
		"Would install the string-cli skill for Codex and agents that read ~/.agents/skills in " + skill(".agents") + "\n" +
		"Cursor and Gemini CLI read it there too.\n" +
		"Would install the string-cli skill for Claude Code in " + skill(".claude") + "\n" +
		"Would remove the older copy in " + skill(".gemini") + ", since Gemini CLI reads ~/.agents/skills and warns of a skill conflict when it finds two.\n" +
		"\n" +
		"Would add String's MCP server to Codex in " + filepath.Join(home, ".codex", "config.toml") + ".\n" +
		`Would add String's MCP server to Claude Code with: claude mcp add --transport http --scope user string "https://mcp.usestring.ai?login"` + "\n" +
		`Would add String's MCP server to Gemini CLI with: gemini mcp add --scope user --transport http string "https://mcp.usestring.ai?login"` + "\n" +
		"To add String's MCP server to Cursor, see https://docs.usestring.ai/mcp/remote\n" +
		"\n" +
		"Would then register a trial key where String offers one, or else start a sign-in and give its link and code.\n"
	if text.status != 0 || text.errors != "" || text.output != want {
		t.Errorf("exit %d, stderr %q, and stdout:\n%s\nwant:\n%s", text.status, text.errors, text.output, want)
	}
	if len(ran)+len(ranToo) > 0 {
		t.Errorf("a dry run ran %q", append(ran, ranToo...))
	}
	if after := snapshot(t, home); !reflect.DeepEqual(after, before) {
		t.Errorf("a dry run changed the home:\nbefore %q\nafter  %q", before, after)
	}
	// Nothing is signed in and there is no next step: the key is as it was.
	planned := initDecoded(t, asJSON)
	if end := `"notes":["Would then register a trial key where String offers one, or else start a sign-in and give its link and code."],"auth":{"status":"keyless"},"next_commands":[]}` + "\n"; !planned.DryRun || !strings.HasSuffix(asJSON.output, end) {
		t.Errorf("init --dry-run --json printed\n%s\nwant dryRun true and an ending of\n%s", asJSON.output, end)
	}

	done, _ := initIn(t, home, map[string]string{"STRING_API_KEY": "test-key"}, "--json")
	if did := initDecoded(t, done); did.DryRun || !reflect.DeepEqual(did.Agents, planned.Agents) {
		t.Errorf("the run reported\n%+v\nafter the dry run reported\n%+v", did.Agents, planned.Agents)
	}
}

// A second run finds the skill up to date and the MCP server there, and does
// nothing again, with a dry run or without one.
func TestASecondInitReportsEveryItemUnchanged(t *testing.T) {
	home := initHome(t)
	key := map[string]string{"STRING_API_KEY": "test-key"}
	if first, _ := initIn(t, home, key); first.status != 0 {
		t.Fatalf("the first run: %+v", first)
	}
	// As claude mcp add and gemini mcp add leave the settings.
	put(t, home, map[string]string{
		".claude.json":          `{"mcpServers":{"string":{"type":"http","url":"https://mcp.usestring.ai?login"}}}`,
		".gemini/settings.json": `{"mcpServers":{"string":{"url":"https://mcp.usestring.ai?login","type":"http"}}}`,
	})
	before := snapshot(t, home)

	asJSON, ran := initIn(t, home, key, "--json")
	dry, ranDry := initIn(t, home, key, "--json", "--dry-run")
	text, ranText := initIn(t, home, key)

	shared := filepath.Join(home, ".agents", "skills", "string-cli", "SKILL.md")
	docs := &initMCP{Status: "manual", Docs: mcpDocs}
	present := &initMCP{Status: "unchanged", As: "string"}
	want := []initAgent{
		{"codex", true, initSkill{Path: shared, Status: "unchanged"}, present},
		{"claude-code", true, initSkill{Path: filepath.Join(home, ".claude", "skills", "string-cli", "SKILL.md"), Status: "unchanged"}, present},
		{"cursor", true, initSkill{Path: shared, Status: "shared"}, docs},
		{"gemini-cli", true, initSkill{Path: shared, Status: "shared"}, present},
	}
	for name, got := range map[string]result{"init --json": asJSON, "init --json --dry-run": dry} {
		if agents := initDecoded(t, got).Agents; !reflect.DeepEqual(agents, want) {
			t.Errorf("%s on a second run reported\n%+v\nwant\n%+v", name, agents, want)
		}
	}
	skill := func(dir string) string { return filepath.Join(home, dir, "skills", "string-cli") }
	wantText := "The string-cli skill for Codex and agents that read ~/.agents/skills in " + skill(".agents") + " is up to date.\n" +
		"Cursor and Gemini CLI read it there too.\n" +
		"The string-cli skill for Claude Code in " + skill(".claude") + " is up to date.\n" +
		"\n" +
		"Codex already has String's MCP server, as string.\n" +
		"Claude Code already has String's MCP server, as string.\n" +
		"Gemini CLI already has String's MCP server, as string.\n" +
		"To add String's MCP server to Cursor, see https://docs.usestring.ai/mcp/remote\n"
	if text.status != 0 || text.output != wantText {
		t.Errorf("a third run printed\n%s\nwant\n%s", text.output, wantText)
	}
	if all := slices.Concat(ran, ranDry, ranText); len(all) > 0 {
		t.Errorf("a second run ran %q", all)
	}
	if after := snapshot(t, home); !reflect.DeepEqual(after, before) {
		t.Errorf("a second run changed the home:\nbefore %q\nafter  %q", before, after)
	}
	// The run says what to try next, and its dry run has nothing to try yet.
	if next := initDecoded(t, asJSON).NextCommands; len(next) != 1 || next[0].Command != "string fetch https://example.com" {
		t.Errorf("init --json on a second run gave next_commands %+v", next)
	}
	if next := initDecoded(t, dry).NextCommands; len(next) != 0 {
		t.Errorf("init --json --dry-run gave next_commands %+v", next)
	}
}

// With --json, stdout is one object, so init never waits on a sign-in, even
// for a person at a terminal: the object carries the trial key it registered,
// or else the sign-in's link and code, as string trial --json and string
// login --json give them.
func TestInitJSONCarriesTheKeyOrTheSignInItLeaves(t *testing.T) {
	keyless := `[{"type":"read","command":"string fetch https://example.com","argv":["string","fetch","https://example.com"],"why":"works now, keyless"},` +
		`{"type":"login","command":"string login --json","argv":["string","login","--json"],"why":"signs in for request, sitemap and higher limits"}]`
	poll := `{"type":"wait","command":"string login --poll --json","argv":["string","login","--poll","--json"],"why":"saves the key once the user approves at the link"}`
	for _, c := range []struct {
		about string
		// service is nil for one that cannot be reached.
		service *signInService
		args    []string
		// auth is what init says of the key, with any reason as REASON.
		auth string
		// note is how the one note starts, if there is one.
		note string
		next string
	}{
		{
			about:   "a trial key",
			service: &signInService{trial: []signInAnswer{{http.StatusUnauthorized, trialChallenge, ""}, {http.StatusOK, trialRegistered, ""}}},
			auth:    `{"status":"trial","trial":{"balance_usd":"0.50","claim_token_expires":"2026-11-25T12:00:00Z","credentials":CREDENTIALS,"expires_at":null,"status":"registered","trial":TRIAL}}`,
			next:    `[{"type":"read","command":"string fetch https://example.com","argv":["string","fetch","https://example.com"],"why":"checks the trial key"}]`,
		},
		{
			about:   "no trial key, so a sign-in",
			service: &signInService{token: []signInAnswer{signInApproved}, key: []signInAnswer{signInKey}},
			auth:    `{"status":"signin","signIn":{"expires_in":600,"interval":5,"next":"string login --poll --json","next_commands":[` + poll + `],"user_code":"ABCD-EFGH","verification_uri_complete":"https://example.test/device?code=ABCD-EFGH"}}`,
			next:    "[" + poll + "]",
		},
		{
			about: "a sign-in service that cannot be reached",
			auth:  `{"status":"signin_failed","reason":"REASON"}`,
			note:  "No trial key: ",
			next:  keyless,
		},
		{
			about:   "--no-login",
			service: &signInService{},
			args:    []string{"--no-login"},
			auth:    `{"status":"keyless"}`,
			next:    keyless,
		},
	} {
		t.Run(c.about, func(t *testing.T) {
			if c.service != nil {
				c.service.start(t)
			} else {
				// Sign-in goes to TestMain's address, which refuses.
				client := oauthClientID
				t.Cleanup(func() { oauthClientID = client })
				oauthClientID = "test-client"
			}
			session := newSignInSession(t)
			session.terminal, session.progress = true, true

			got := session.run(append([]string{"init", "--json"}, c.args...)...)

			var decoded initResult
			if got.status != 0 || strings.Count(got.output, "\n") != 1 || json.Unmarshal([]byte(got.output), &decoded) != nil {
				t.Fatalf("want exit 0 and one JSON object; got %+v", got)
			}
			if decoded.Auth.Reason != "" {
				decoded.Auth.Reason = "REASON"
			}
			auth := strings.NewReplacer("CREDENTIALS", string(plainJSON(session.file("credentials.json"))), "TRIAL", string(plainJSON(session.file("trial.json")))).Replace(c.auth)
			if shown := string(plainJSON(decoded.Auth)); shown != auth {
				t.Errorf("auth is\n%s\nwant\n%s", shown, auth)
			}
			if next := string(plainJSON(decoded.NextCommands)); next != c.next {
				t.Errorf("next_commands are\n%s\nwant\n%s", next, c.next)
			}
			if c.note == "" && len(decoded.Notes) > 0 || c.note != "" && (len(decoded.Notes) != 1 || !strings.HasPrefix(decoded.Notes[0], c.note)) {
				t.Errorf("notes %q, want one that starts %q, or none", decoded.Notes, c.note)
			}
			if strings.Contains(got.output, "trial-key") || strings.Contains(got.output, "clm_7_secret") {
				t.Errorf("init printed a secret: %s", got.output)
			}
			if c.service != nil && c.service.requests("/oauth/token") != 0 {
				t.Error("init waited on the sign-in")
			}
			// What next_commands says finishes the sign-in that init handed back.
			if decoded.Auth.Status == "signin" {
				if done := session.run("login", "--poll", "--json"); done.status != 0 {
					t.Errorf("login --poll --json after init: %+v", done)
				}
				if saved, err := loadCredentials(session.file("credentials.json")); err != nil || saved.APIKey != "released-key" {
					t.Errorf("saved credentials %+v, %v", saved, err)
				}
			}
		})
	}
}

// A copy of the skill from another release is replaced, and init says it
// updated it, where a dry run says it would. Codex isn't on this machine, so
// it is not detected and gets no MCP server.
func TestInitUpdatesAnOlderCopyOfTheSkill(t *testing.T) {
	home := t.TempDir()
	put(t, home, map[string]string{".claude/skills/string-cli/SKILL.md": olderSkill})
	key := map[string]string{"STRING_API_KEY": "test-key"}
	claude := &initMCP{Status: "added", Command: `claude mcp add --transport http --scope user string "https://mcp.usestring.ai?login"`}
	want := []initAgent{
		{"codex", false, initSkill{Path: filepath.Join(home, ".agents", "skills", "string-cli", "SKILL.md"), Status: "installed"}, nil},
		{"claude-code", true, initSkill{Path: filepath.Join(home, ".claude", "skills", "string-cli", "SKILL.md"), Status: "updated"}, claude},
	}

	dry, _ := initIn(t, home, key, "--json", "--dry-run")
	done, _ := initIn(t, home, key, "--json")

	for name, got := range map[string]result{"a dry run": dry, "the run": done} {
		if agents := initDecoded(t, got).Agents; !reflect.DeepEqual(agents, want) {
			t.Errorf("%s reported\n%+v\nwant\n%+v", name, agents, want)
		}
	}
	if got := skillAt(want[1].Skill.Path); got != embeddedSkill(t) {
		t.Errorf("the older copy holds %.30q, want this release's skill", got)
	}
	if there(home, ".codex") {
		t.Error("init made a directory for Codex")
	}
}

// What init says that belongs to no agent comes as a note, such as that the
// skill's commands won't run because string is not on PATH.
func TestInitJSONNotesWhatBelongsToNoAgent(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"init", "--json", "--no-mcp"}, runtime{
		env:        envOf(map[string]string{"HOME": t.TempDir(), "STRING_API_KEY": "test-key"}),
		lookPath:   func(string) (string, error) { return "", os.ErrNotExist },
		executable: func() (string, error) { return "/home/me/Downloads/string", nil },
		client:     &http.Client{Transport: noNetwork{t}},
		stdout:     &stdout,
		stderr:     &stderr,
	})

	want := []string{"Agents run the skill's commands as `string`, which is not on your PATH. This copy is at:\n  /home/me/Downloads/string\nAdd its directory to your PATH, or move the binary into a directory that is already on it."}
	if notes := initDecoded(t, result{status, stdout.String(), stderr.String()}).Notes; !reflect.DeepEqual(notes, want) {
		t.Errorf("notes %q, want %q", notes, want)
	}
}
