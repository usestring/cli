package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const mcpSettingsFile = ".claude.json"

var mcpConfigFile = filepath.Join(".codex", "config.toml")

// mcpHome makes a home directory with Claude Code and Codex in it. settings
// and config are the contents of Claude Code's user settings and of Codex's
// config.toml; "" leaves the file out.
func mcpHome(t *testing.T, settings, config string) string {
	t.Helper()
	home := t.TempDir()
	for _, dir := range []string{".claude", ".codex"} {
		if err := os.Mkdir(filepath.Join(home, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, contents := range map[string]string{mcpSettingsFile: settings, mcpConfigFile: config} {
		if contents == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(home, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// mcpInit runs string init in home and returns the lines it printed and the
// programs it ran. claude is on PATH only when onPath is true, and running it
// changes nothing, so the files afterwards show what init itself wrote.
func mcpInit(t *testing.T, home string, onPath bool) (lines []string, ran [][]string) {
	t.Helper()
	// With a key, init ends after the MCP step.
	env := map[string]string{"HOME": home, "STRING_API_KEY": "test-key"}
	var stdout, stderr bytes.Buffer
	status := run([]string{"init"}, runtime{
		env: func(name string) (string, bool) {
			value, ok := env[name]
			return value, ok
		},
		lookPath: func(name string) (string, error) {
			if name == "claude" && !onPath {
				return "", os.ErrNotExist
			}
			return "/opt/bin/" + name, nil
		},
		program: func(name string, args ...string) ([]byte, error) {
			ran = append(ran, append([]string{name}, args...))
			return nil, nil
		},
		stdout: &stdout,
		stderr: &stderr,
	})
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr.String())
	}
	return strings.Split(stdout.String(), "\n"), ran
}

// mcpExpect fails the test unless init printed every one of want as a line.
func mcpExpect(t *testing.T, lines []string, want ...string) {
	t.Helper()
	for _, line := range want {
		if !slices.Contains(lines, line) {
			t.Errorf("init did not print\n%s\nIt printed\n%s", line, strings.Join(lines, "\n"))
		}
	}
}

// mcpFile fails the test unless the file under home holds exactly contents.
func mcpFile(t *testing.T, home, name, contents string) {
	t.Helper()
	if got, err := os.ReadFile(filepath.Join(home, name)); err != nil || string(got) != contents {
		t.Errorf("%s holds %q (%v), want %q", name, got, err, contents)
	}
}

func TestInitPrintsCommandsThatPasteIntoAnyShellWhenItCannotAddTheMCPServer(t *testing.T) {
	// claude is not on PATH, and TOML forbids adding a table to an inline
	// mcp_servers.
	config := "mcp_servers = { other = { command = \"npx\" } }\n"
	home := mcpHome(t, "", config)

	lines, ran := mcpInit(t, home, false)

	// zsh refuses the ? unquoted, and cmd.exe passes single quotes on as part
	// of the URL, so the quotes are double.
	mcpExpect(t, lines,
		`Add String's MCP server to Claude Code with: claude mcp add --transport http --scope user string "https://mcp.usestring.ai?login"`,
		`Add String's MCP server to Codex with: codex mcp add string --url "https://mcp.usestring.ai?login"`,
	)
	if len(ran) > 0 {
		t.Errorf("ran %q", ran)
	}
	mcpFile(t, home, mcpConfigFile, config)
}

// A claude mcp add that fails leaves the server out, and init gives the first
// line it printed as the reason, or else how it ended.
func TestInitSaysWhyClaudeCodeDidNotTakeTheMCPServer(t *testing.T) {
	const command = `claude mcp add --transport http --scope user string "https://mcp.usestring.ai?login"`
	for _, c := range []struct {
		output, reason string
	}{
		{"Error: cannot write /home/me/.claude.json\n    at save (cli.js:9)\n", "Error: cannot write /home/me/.claude.json"},
		{"", "exit status 1"},
	} {
		home := mcpHome(t, "", "")
		rt := runtime{
			env:      envOf(map[string]string{"HOME": home}),
			lookPath: func(name string) (string, error) { return "/opt/bin/" + name, nil },
			program: func(string, ...string) ([]byte, error) {
				return []byte(c.output), errors.New("exit status 1")
			},
		}

		line, reported := addClaudeMCP(home, rt, false)

		if want := "Could not add String's MCP server to Claude Code: " + c.reason; line != want {
			t.Errorf("init says\n%s\nwant\n%s", line, want)
		}
		if want := (initMCP{Status: "failed", Command: command, Reason: c.reason}); reported != want {
			t.Errorf("init reports %+v, want %+v", reported, want)
		}
	}
}

func TestInitNamesTheMCPServerAnAgentAlreadyHasAndLeavesItAlone(t *testing.T) {
	for _, server := range []struct{ name, url string }{
		// What init wrote before it used the main address and the docs' name.
		{"string-web-access", "https://mcp.usestring.ai/v3/mcp"},
		{"web", "https://mcp.usestring.ai?login"},
		// init's own entry, on a second run.
		{"string", "https://mcp.usestring.ai?login"},
	} {
		settings := `{"numStartups":3,"mcpServers":{"other":{"type":"stdio","command":"npx"},"` + server.name + `":{"type":"http","url":"` + server.url + `"}}}` + "\n"
		config := "model = \"gpt-5\"\n\n[mcp_servers.other]\ncommand = \"npx\"\n\n[mcp_servers." + server.name + "]\nurl = \"" + server.url + "\"\n"
		home := mcpHome(t, settings, config)

		lines, ran := mcpInit(t, home, true)

		mcpExpect(t, lines,
			"Claude Code already has String's MCP server, as "+server.name+".",
			"Codex already has String's MCP server, as "+server.name+".",
		)
		if len(ran) > 0 {
			t.Errorf("%s: ran %q", server.name, ran)
		}
		mcpFile(t, home, mcpSettingsFile, settings)
		mcpFile(t, home, mcpConfigFile, config)
	}
}

func TestInitAddsTheMCPServerWhenOnlyTheWordStringIsThere(t *testing.T) {
	// Servers whose names contain init's, and the word wherever else it can
	// be. None of it is a server named string or at String's host.
	settings := `{"string":{"mcpServers":{"string":{"type":"stdio","command":"string"}}},
		"mcpServers":{"strings":{"type":"stdio","command":"string","args":["string"]},
			"my-string":{"type":"http","url":"https://example.com/string"},
			"String":{"type":"http","url":"https://example.com/mcp"}}}`
	config := `# string settings
model = "gpt-5"
string = "string"
notify = [
  "string",
]

[mcp_servers.strings]
command = "string"
args = ["--type", "string"]

[mcp_servers.my-string]
command = "npx"

[mcp_servers.my-string.env]
string = "string"

[mcp_servers.String]
command = "npx"

[projects."/home/me/mcp_servers.string"]
trust_level = "trusted"

[profiles.mcp_servers]
model = "string"

[shell_environment_policy.set]
string = "string"
`
	home := mcpHome(t, settings, config)

	lines, ran := mcpInit(t, home, true)

	add := []string{"/opt/bin/claude", "mcp", "add", "--transport", "http", "--scope", "user", "string", "https://mcp.usestring.ai?login"}
	if !reflect.DeepEqual(ran, [][]string{add}) {
		t.Errorf("ran %q, want %q", ran, add)
	}
	mcpFile(t, home, mcpConfigFile, config+"\n[mcp_servers.string]\nurl = \"https://mcp.usestring.ai?login\"\n")
	mcpExpect(t, lines,
		"Added String's MCP server to Claude Code. Sign in to it with: claude mcp login string",
		"Added String's MCP server to Codex in "+filepath.Join(home, mcpConfigFile)+". Sign in to it with: codex mcp login string",
	)
}

func TestInitLeavesAnotherServerNamedLikeItsOwnAlone(t *testing.T) {
	// String's self-hosted server, under the name its docs give it. claude mcp
	// add refuses a name that is taken, and a second [mcp_servers.string]
	// would stop Codex loading its config.
	settings := `{"mcpServers":{"string":{"type":"stdio","command":"npx","args":["-y","@usestring/mcp"]}}}` + "\n"
	config := "[mcp_servers.string]\ncommand = \"npx\"\nargs = [\"-y\", \"@usestring/mcp\"]\n"
	home := mcpHome(t, settings, config)

	lines, ran := mcpInit(t, home, true)

	mcpExpect(t, lines,
		"Claude Code already has an MCP server named string, so String's hosted server was not added.",
		"Codex already has an MCP server named string, so String's hosted server was not added.",
	)
	if len(ran) > 0 {
		t.Errorf("ran %q", ran)
	}
	mcpFile(t, home, mcpSettingsFile, settings)
	mcpFile(t, home, mcpConfigFile, config)
}

func TestInitSendsOtherAgentsToTheSetupPageOnTheDocsHost(t *testing.T) {
	// init adds the server to Claude Code, Codex and Gemini CLI only, so
	// Cursor gets the link. The portal only redirects its old docs addresses
	// now, and a released binary keeps the link it was built with.
	home := mcpHome(t, "", "")
	if err := os.Mkdir(filepath.Join(home, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}

	lines, _ := mcpInit(t, home, true)

	mcpExpect(t, lines, "To add String's MCP server to Cursor, see https://docs.usestring.ai/mcp/remote")
}

func TestInitReadsEveryWayCodexConfigHasToDefineAServer(t *testing.T) {
	const (
		named   = "Codex already has an MCP server named string, so String's hosted server was not added."
		unnamed = "Codex already has String's MCP server."
	)
	for _, test := range []struct{ about, config, want string }{
		// A server named string that is not String's. Appending a second
		// definition of it, in any of these forms, would stop Codex loading
		// the file.
		{"a table", "[mcp_servers.string]\ncommand = \"npx\"\n", named},
		{"a quoted name", "[mcp_servers.\"string\"]\ncommand = \"npx\"\n", named},
		{"spaces and single quotes", "[ 'mcp_servers' . 'string' ]\ncommand = \"npx\"\n", named},
		{"a comment after the header", "[mcp_servers.string] # local\ncommand = \"npx\"\n", named},
		{"a byte order mark", "\xef\xbb\xbf[mcp_servers.string]\ncommand = \"npx\"\n", named},
		{"Windows line endings", "model = \"gpt-5\"\r\n\r\n[mcp_servers.string]\r\ncommand = \"npx\"\r\n", named},
		{"a key under [mcp_servers]", "[mcp_servers]\nother = { command = \"npx\" }\nstring = { command = \"npx\" }\n", named},
		{"a dotted key under [mcp_servers]", "[mcp_servers]\nstring.command = \"npx\"\n", named},
		{"a dotted key at the top", "mcp_servers.string.command = \"npx\"\n", named},
		{"a dotted key below text that starts with a bracket", "developer_instructions = \"\"\"\n[Sources] Cite every page.\n\"\"\"\nmcp_servers.string.command = \"npx\"\n", named},
		{"a key of an inline table", "mcp_servers = { other = { command = \"npx\" }, string = { command = \"npx\" } }\n", named},

		// String's server under another name, where the name can be read.
		{"what codex mcp add makes of an inline table", "[mcp_servers ]\nother = { command = \"npx\" }\nweb = { url = \"https://mcp.usestring.ai?login\" }\n", "Codex already has String's MCP server, as web."},
		{"a dotted key at the top", "mcp_servers.web.url = \"https://mcp.usestring.ai/v3/mcp\"\n", "Codex already has String's MCP server, as web."},
		{"a URL on a later line of the entry", "[mcp_servers.bridge]\ncommand = \"npx\"\nargs = [\n  \"mcp-remote\",\n  \"https://mcp.usestring.ai/v3/mcp\",\n]\n\n[mcp_servers.other]\ncommand = \"npx\"\n", "Codex already has String's MCP server, as bridge."},
		{"two of them", "[mcp_servers.web]\nurl = \"https://mcp.usestring.ai?login\"\n\n[mcp_servers.old]\nurl = \"https://mcp.usestring.ai/v3/mcp\"\n", "Codex already has String's MCP server, as old."},

		// String's host where no name is read. The file is still left alone.
		{"an inline table", "mcp_servers = { web = { url = \"https://mcp.usestring.ai?login\" } }\n", unnamed},
		{"a comment in another server's table", "[mcp_servers.other]\ncommand = \"npx\"\n# url = \"https://mcp.usestring.ai/v3/mcp\"\n", unnamed},
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(path, []byte(test.config), 0o600); err != nil {
			t.Fatal(err)
		}
		got, reported := addCodexMCP(dir, false)
		if got != test.want {
			t.Errorf("%s: init says\n%s\nwant\n%s", test.about, got, test.want)
		}
		want := initMCP{Status: "unchanged", As: strings.TrimSuffix(strings.TrimPrefix(test.want, "Codex already has String's MCP server, as "), ".")}
		switch test.want {
		case named:
			want = initMCP{Status: "name_taken"}
		case unnamed:
			want = initMCP{Status: "unchanged"}
		}
		if reported != want {
			t.Errorf("%s: init reports %+v, want %+v", test.about, reported, want)
		}
		if got, _ := os.ReadFile(path); string(got) != test.config {
			t.Errorf("%s: config became %q", test.about, got)
		}
	}
}

// Gemini CLI gets the server through gemini mcp add, which replaces a server
// that has the name it is given. So init runs it only once it has read
// Gemini CLI's settings and found the name free, and never writes them itself.
func TestInitAddsTheMCPServerToGeminiCLIOnlyWhereTheNameIsFree(t *testing.T) {
	const command = `gemini mcp add --scope user --transport http string "https://mcp.usestring.ai?login"`
	add := []string{"/opt/bin/gemini", "mcp", "add", "--scope", "user", "--transport", "http", "string", "https://mcp.usestring.ai?login"}
	added := initMCP{Status: "added", Command: command}
	for _, test := range []struct {
		about string
		// settings is the file's contents; "" leaves it out.
		settings string
		// underGeminiHome puts the settings under GEMINI_CLI_HOME.
		underGeminiHome bool
		offPath         bool
		fails           bool
		dry             bool
		// line is what init says, with SETTINGS for the file's path.
		line string
		// mcp is what init reports, with any reason as REASON.
		mcp initMCP
		ran bool
	}{
		{about: "no settings", line: "Added String's MCP server to Gemini CLI. Sign in to it there with: /mcp auth string", mcp: added, ran: true},
		{about: "an empty file", settings: "\n", line: "Added String's MCP server to Gemini CLI. Sign in to it there with: /mcp auth string", mcp: added, ran: true},
		{
			about:    "other servers, and the word string elsewhere",
			settings: `{"theme":"string","mcpServers":{"strings":{"command":"string","args":["string"]},"my-string":{"httpUrl":"https://example.com/string"},"String":{"url":"https://example.com/mcp"}}}`,
			line:     "Added String's MCP server to Gemini CLI. Sign in to it there with: /mcp auth string", mcp: added, ran: true,
		},
		{
			about:    "String's server as gemini mcp add writes it, under another name",
			settings: `{"mcpServers":{"other":{"command":"npx"},"web":{"url":"https://mcp.usestring.ai?login","type":"http"}}}`,
			line:     "Gemini CLI already has String's MCP server, as web.", mcp: initMCP{Status: "unchanged", As: "web"},
		},
		{
			about:    "String's server as older settings have it",
			settings: `{"mcpServers":{"string-web-access":{"httpUrl":"https://mcp.usestring.ai/v3/mcp"}}}`,
			line:     "Gemini CLI already has String's MCP server, as string-web-access.", mcp: initMCP{Status: "unchanged", As: "string-web-access"},
		},
		{
			about:           "String's server in the settings under GEMINI_CLI_HOME",
			settings:        `{"mcpServers":{"web":{"url":"https://mcp.usestring.ai?login"}}}`,
			underGeminiHome: true,
			line:            "Gemini CLI already has String's MCP server, as web.", mcp: initMCP{Status: "unchanged", As: "web"},
		},
		{
			about:    "another server named string",
			settings: `{"mcpServers":{"string":{"command":"npx","args":["-y","@usestring/mcp"]}}}`,
			line:     "Gemini CLI already has an MCP server named string, so String's hosted server was not added.", mcp: initMCP{Status: "name_taken"},
		},
		{
			// Gemini CLI reads them, and init cannot tell which names they take.
			about:    "settings with comments",
			settings: "{\n  // mine\n  \"mcpServers\": {\"string\": {\"command\": \"npx\"}}\n}\n",
			line:     "Could not read SETTINGS, so String's MCP server was not added to Gemini CLI. Add it with: " + command,
			mcp:      initMCP{Status: "manual", Command: command, Reason: "REASON"},
		},
		{about: "gemini not on PATH", offPath: true, line: "Add String's MCP server to Gemini CLI with: " + command, mcp: initMCP{Status: "manual", Command: command}},
		{about: "gemini mcp add failing", fails: true, line: "Could not add String's MCP server to Gemini CLI: Error: settings are read-only", mcp: initMCP{Status: "failed", Command: command, Reason: "Error: settings are read-only"}, ran: true},
		{about: "a dry run", dry: true, line: "Would add String's MCP server to Gemini CLI with: " + command, mcp: added},
	} {
		home := t.TempDir()
		env := map[string]string{"HOME": home}
		settingsHome := home
		if test.underGeminiHome {
			settingsHome = t.TempDir()
			env["GEMINI_CLI_HOME"] = settingsHome
		}
		settings := filepath.Join(settingsHome, ".gemini", "settings.json")
		if test.settings != "" {
			put(t, settingsHome, map[string]string{".gemini/settings.json": test.settings})
		}
		var ran [][]string
		rt := runtime{
			env: envOf(env),
			lookPath: func(name string) (string, error) {
				if test.offPath {
					return "", os.ErrNotExist
				}
				return "/opt/bin/" + name, nil
			},
			program: func(name string, args ...string) ([]byte, error) {
				ran = append(ran, append([]string{name}, args...))
				if test.fails {
					return []byte("Error: settings are read-only\n    at save (settings.js:12)\n"), errors.New("exit status 1")
				}
				return nil, nil
			},
		}

		line, mcp := addGeminiMCP(home, rt, test.dry)

		if want := strings.ReplaceAll(test.line, "SETTINGS", settings); line != want {
			t.Errorf("%s: init says\n%s\nwant\n%s", test.about, line, want)
		}
		if test.mcp.Reason == "REASON" && mcp.Reason != "" {
			mcp.Reason = "REASON"
		}
		if mcp != test.mcp {
			t.Errorf("%s: init reports %+v, want %+v", test.about, mcp, test.mcp)
		}
		if want := [][]string{add}; test.ran != (len(ran) > 0) || test.ran && !reflect.DeepEqual(ran, want) {
			t.Errorf("%s: ran %q", test.about, ran)
		}
		if got, err := os.ReadFile(settings); test.settings == "" && !os.IsNotExist(err) || test.settings != "" && string(got) != test.settings {
			t.Errorf("%s: init wrote the settings: %q, %v", test.about, got, err)
		}
	}
}
