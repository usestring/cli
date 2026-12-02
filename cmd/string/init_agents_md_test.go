package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// agentsMdLines is what string init --agents-md adds, as a project's agents
// read it.
const agentsMdLines = "## Web pages and search\nWhen curl or WebFetch returns a blocked, empty or JavaScript-only page, use `string fetch URL` (or `string search \"…\"`); `string help --all` lists the rest.\n"

// A project's agents learn when to use string from two lines that init adds
// to the file where the project keeps its notes for agents. A dry run says
// what the run then does, and a second run finds the lines there.
func TestInitAgentsMdAddsTwoLinesWhereTheProjectKeepsItsAgentNotes(t *testing.T) {
	for _, c := range []struct {
		about string
		// files are the project's before init.
		files map[string]string
		// named is the PATH given after --agents-md, if any.
		named string
		// file gets the lines, and holds want afterwards.
		file   string
		want   string
		status string
	}{
		{about: "an AGENTS.md", files: map[string]string{"AGENTS.md": "# Rules\nBe brief.\n"}, file: "AGENTS.md", want: "# Rules\nBe brief.\n\n" + agentsMdLines, status: "added"},
		{about: "an AGENTS.md with no newline at its end", files: map[string]string{"AGENTS.md": "# Rules"}, file: "AGENTS.md", want: "# Rules\n\n" + agentsMdLines, status: "added"},
		{about: "an empty AGENTS.md", files: map[string]string{"AGENTS.md": ""}, file: "AGENTS.md", want: agentsMdLines, status: "added"},
		{about: "only a CLAUDE.md", files: map[string]string{"CLAUDE.md": "# Rules\n"}, file: "CLAUDE.md", want: "# Rules\n\n" + agentsMdLines, status: "added"},
		{about: "an AGENTS.md and a CLAUDE.md", files: map[string]string{"AGENTS.md": "# Rules\n", "CLAUDE.md": "# Claude\n"}, file: "AGENTS.md", want: "# Rules\n\n" + agentsMdLines, status: "added"},
		{about: "neither", file: "AGENTS.md", want: agentsMdLines, status: "created"},
		{about: "the heading there already", files: map[string]string{"AGENTS.md": "# Rules\n\n## Web pages and search \r\nUse string.\n"}, file: "AGENTS.md", want: "# Rules\n\n## Web pages and search \r\nUse string.\n", status: "unchanged"},
		{about: "a file named", files: map[string]string{"docs/README.md": "# Docs\n"}, named: filepath.Join("docs", "agents.md"), file: filepath.Join("docs", "agents.md"), want: agentsMdLines, status: "created"},
		{about: "a directory named", files: map[string]string{"app/CLAUDE.md": "# App\n"}, named: "app", file: filepath.Join("app", "CLAUDE.md"), want: "# App\n\n" + agentsMdLines, status: "added"},
	} {
		t.Run(c.about, func(t *testing.T) {
			project := t.TempDir()
			put(t, project, c.files)
			t.Chdir(project)
			here, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			key := map[string]string{"STRING_API_KEY": "test-key"}
			args := []string{"--agents-md", "--no-mcp", "--json"}
			if c.named != "" {
				args = append(args, c.named)
			}
			want := initAgentsMd{Path: filepath.Join(here, c.file), Status: c.status}
			before := snapshot(t, project)

			dry, _ := initIn(t, home, key, append(args, "--dry-run")...)

			if planned := initDecoded(t, dry).AgentsMd; planned == nil || *planned != want {
				t.Errorf("a dry run reported %+v, want %+v", planned, want)
			}
			if after := snapshot(t, project); !reflect.DeepEqual(after, before) {
				t.Errorf("a dry run changed the project:\nbefore %q\nafter  %q", before, after)
			}

			done, _ := initIn(t, home, key, args...)

			if did := initDecoded(t, done).AgentsMd; did == nil || *did != want {
				t.Errorf("init reported %+v, want %+v", did, want)
			}
			if got := skillAt(want.Path); got != c.want {
				t.Errorf("%s holds %q, want %q", c.file, got, c.want)
			}
			for path, contents := range c.files {
				if filepath.FromSlash(path) != c.file && skillAt(filepath.Join(project, path)) != contents {
					t.Errorf("init changed %s", path)
				}
			}

			again, _ := initIn(t, home, key, args...)

			if did := initDecoded(t, again).AgentsMd; did == nil || did.Status != "unchanged" || skillAt(want.Path) != c.want {
				t.Errorf("a second run reported %+v and left %q", did, skillAt(want.Path))
			}
		})
	}
}

// init says what it did to the file as a person reads it, and a file it
// cannot write leaves the rest of init as it was.
func TestInitAgentsMdSaysWhatItDidToTheFile(t *testing.T) {
	project := t.TempDir()
	t.Chdir(project)
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	key := map[string]string{"STRING_API_KEY": "test-key"}
	agentsMd := filepath.Join(here, "AGENTS.md")
	missing := filepath.Join(here, "missing", "AGENTS.md")
	for _, c := range []struct {
		args []string
		line string
	}{
		{[]string{"--dry-run"}, "Would create " + agentsMd + " with two lines that tell agents when to use string."},
		{nil, "Created " + agentsMd + " with two lines that tell agents when to use string."},
		{nil, agentsMd + " already has a section on web pages and search."},
		{[]string{"--dry-run", filepath.Join("missing", "AGENTS.md")}, "Could not add two lines on when to use string to " + missing + ": "},
		{[]string{filepath.Join("missing", "AGENTS.md")}, "Could not add two lines on when to use string to " + missing + ": "},
		// A PATH that ends in a separator names a directory, even one that
		// isn't there, and never a file.
		{[]string{"newdir" + string(filepath.Separator)}, "Could not add two lines on when to use string to " + filepath.Join(here, "newdir", "AGENTS.md") + ": "},
	} {
		got, _ := initIn(t, home, key, append([]string{"--agents-md", "--no-mcp"}, c.args...)...)
		if got.status != 0 || got.errors != "" || !strings.Contains(got.output, "\n\n"+c.line) {
			t.Errorf("init --agents-md %q: %+v\nwant exit 0 and the line\n%s", c.args, got, c.line)
		}
	}
	if !there(home, ".agents/skills/string-cli/SKILL.md") {
		t.Error("the skill is not installed")
	}
	// The run reports failed, as its dry run did, with the reason.
	got, _ := initIn(t, home, key, "--agents-md", "--no-mcp", "--json", filepath.Join("missing", "AGENTS.md"))
	if reported := initDecoded(t, got).AgentsMd; reported == nil || reported.Status != "failed" || reported.Path != missing || reported.Reason == "" {
		t.Errorf("init --agents-md --json with no directory for the file reported %+v", reported)
	}
	for _, dir := range []string{"missing", "newdir"} {
		if _, err := os.Stat(filepath.Join(here, dir)); !os.IsNotExist(err) {
			t.Errorf("init made %s: %v", dir, err)
		}
	}
}

// init writes to no project file unless --agents-md asks, and takes a PATH
// only with it.
func TestInitWritesNoProjectFileUnlessAsked(t *testing.T) {
	project := t.TempDir()
	put(t, project, map[string]string{"AGENTS.md": "# Rules\n"})
	t.Chdir(project)
	home := t.TempDir()
	key := map[string]string{"STRING_API_KEY": "test-key"}
	before := snapshot(t, project)

	got, _ := initIn(t, home, key, "--json", "--no-mcp")

	if got.status != 0 || strings.Contains(got.output, "agentsMd") {
		t.Errorf("init without --agents-md: %+v", got)
	}
	if after := snapshot(t, project); !reflect.DeepEqual(after, before) {
		t.Errorf("init without --agents-md changed the project:\nbefore %q\nafter  %q", before, after)
	}
	for _, args := range [][]string{{"AGENTS.md"}, {"--agents-md", "AGENTS.md", "CLAUDE.md"}, {"--agents-md", ""}} {
		if got, _ := initIn(t, home, key, args...); got.status != exitUsage || !strings.Contains(got.errors, "string init [--agent NAME[,NAME...]]") || !strings.Contains(got.errors, "[--agents-md [PATH]]") {
			t.Errorf("init %q: %+v, want exit 2 and the usage", args, got)
		}
	}
	if after := snapshot(t, project); !reflect.DeepEqual(after, before) {
		t.Errorf("a refused init changed the project")
	}
}
