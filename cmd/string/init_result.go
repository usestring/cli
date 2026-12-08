package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/usestring/cli/skills"
)

// initResult is what string init --json prints: what init did for each agent,
// or with dryRun what it would do, the key it leaves, and what to run next.
// With dryRun, each agent's statuses are the ones the run would report, auth
// is the key there now, and a note says how the run would sign in.
type initResult struct {
	OK     bool        `json:"ok"`
	DryRun bool        `json:"dryRun"`
	Agents []initAgent `json:"agents"`
	// AgentsMd is the project file that --agents-md adds its two lines to.
	AgentsMd *initAgentsMd `json:"agentsMd,omitempty"`
	// Notes are what init says that belongs to no agent, such as that string
	// is not on PATH.
	Notes        []string      `json:"notes,omitempty"`
	Auth         initAuth      `json:"auth"`
	NextCommands []nextCommand `json:"next_commands"`
}

// initAgent is one agent init set up: found on this machine, or named with
// --agent.
type initAgent struct {
	Name     string    `json:"name"`
	Detected bool      `json:"detected"`
	Skill    initSkill `json:"skill"`
	MCP      *initMCP  `json:"mcp,omitempty"`
}

// initSkill is the agent's copy of the skill. Status is installed where there
// was none, updated where an older one was replaced, unchanged where it was
// this release's, or shared for an agent that reads the copy in
// ~/.agents/skills.
type initSkill struct {
	Path             string `json:"path"`
	Status           string `json:"status"`
	RemovedDuplicate string `json:"removedDuplicate,omitempty"`
	// Note says why a copy that makes the agent warn was left.
	Note string `json:"note,omitempty"`
}

// initMCP is String's MCP server in the agent. Status is added, unchanged when
// the agent has it already (As is its name there), name_taken when another
// server has its name, manual when a person has to add it (with Command to
// paste, or Docs to read), or failed (with Reason).
type initMCP struct {
	Status  string `json:"status"`
	Command string `json:"command,omitempty"`
	As      string `json:"as,omitempty"`
	Docs    string `json:"docs,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// initAgentsMd is the project file that tells agents when to use string.
// Status is added, created where there was no file, unchanged where the file
// has the section already, or failed (with Reason).
type initAgentsMd struct {
	Path   string `json:"path"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// initAuth is the key init leaves: key when one was set, trial when it
// registered a trial key, signin when it started a sign-in for a person to
// approve, signin_failed when one ended without a key, or keyless. Trial and
// SignIn are what string trial --json and string login --json print.
type initAuth struct {
	Status string          `json:"status"`
	Trial  json.RawMessage `json:"trial,omitempty"`
	SignIn json.RawMessage `json:"signIn,omitempty"`
	Reason string          `json:"reason,omitempty"`
}

// initRun is one run of string init, which builds both what it prints as text
// and its initResult as it goes.
type initRun struct {
	rt     runtime
	dry    bool
	report strings.Builder
	result initResult
}

// agent is the result's entry for the agent named, added if it has none.
func (r *initRun) agent(name string, detected bool) *initAgent {
	i := slices.IndexFunc(r.result.Agents, func(a initAgent) bool { return a.Name == name })
	if i < 0 {
		r.result.Agents = append(r.result.Agents, initAgent{Name: name, Detected: detected})
		i = len(r.result.Agents) - 1
	}
	return &r.result.Agents[i]
}

// say adds a line to the text, as the run did it or, in a dry run, as it
// would: would names what it would do, and done what it did.
func (r *initRun) say(done, would string) {
	if r.dry {
		r.report.WriteString(would + "\n")
		return
	}
	r.report.WriteString(done + "\n")
}

// finish prints the result: as one JSON object with --json, or else as text.
func (r *initRun) finish() error {
	if r.rt.json {
		return write(r.rt.stdout, append(plainJSON(r.result), '\n'))
	}
	return write(r.rt.stdout, []byte(r.report.String()))
}

// skillState compares the copy of the embedded skills under dir with this
// release's: unchanged when every file is the same, updated when an older
// copy is there, installed when there is none.
func skillState(dir string) string {
	state := "unchanged"
	_ = fs.WalkDir(skills.FS, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		want, err := fs.ReadFile(skills.FS, path)
		if err != nil {
			return err
		}
		if got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(path))); err != nil || !bytes.Equal(got, want) {
			state = "updated"
		}
		return nil
	})
	if _, err := os.Stat(filepath.Join(dir, skillName, "SKILL.md")); state == "updated" && err != nil {
		return "installed"
	}
	return state
}

// isDir reports whether path is a directory.
func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
