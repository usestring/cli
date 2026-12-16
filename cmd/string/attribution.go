package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strings"
)

// userAgent names this build of string, the system it runs on and the coding
// agent that runs it, as in string-cli/0.3.0 (linux/amd64; agent=claude-code).
// Under DO_NOT_TRACK it names only the version.
func userAgent(c execCtx) string {
	switch {
	case c.doNotTrack:
		return "string-cli/" + version
	case c.agent != "":
		return fmt.Sprintf("string-cli/%s (%s/%s; agent=%s)", version, goruntime.GOOS, goruntime.GOARCH, c.agent)
	}
	return fmt.Sprintf("string-cli/%s (%s/%s)", version, goruntime.GOOS, goruntime.GOARCH)
}

// send sends a request to String's API, its portal or its sign-in service.
// Each request says that string sent it, and whether a person, a script, a CI
// job or which coding agent ran it, so that String can tell them apart in its
// own request logs. A request to String's API or portal also names the
// command, such as fetch or sitemap submit, and carries this installation's
// id, from which String counts the installs in use and the commands they run.
// string sends nothing else about where it runs, and no events of its own.
// Under DO_NOT_TRACK only the version is sent. Each request has a time limit,
// which limited enforces.
func (rt runtime) send(request *http.Request) (*http.Response, error) {
	rt.attribute(request)
	return rt.limited(request)
}

// attribute sets the headers that say string sent request and who ran it,
// which --dry-run shows as send would send them. The command and the install
// id go only to String's own servers, and not to the sign-in service, which
// another company runs for String.
func (rt runtime) attribute(request *http.Request) {
	request.Header.Set("User-Agent", userAgent(rt.exec))
	if rt.exec.doNotTrack {
		return
	}
	request.Header.Set("X-String-CLI-Mode", rt.exec.mode())
	if rt.exec.agent != "" {
		request.Header.Set("X-String-Agent", rt.exec.agent)
	}
	if rt.exec.agentRaw != "" {
		request.Header.Set("X-String-Agent-Raw", rt.exec.agentRaw)
	}
	if strings.HasPrefix(request.URL.String(), authURL+"/") {
		return
	}
	if rt.command != "" {
		request.Header.Set("X-String-Command", rt.command)
	}
	if rt.installID != nil {
		if id := rt.installID(); id != "" {
			request.Header.Set("X-String-Install-Id", id)
		}
	}
}

// commandName is the command that list runs, as X-String-Command names it:
// the longest of the commands string's help lists that list starts with, such
// as fetch or sitemap submit, and never anything typed after it. It is "" when
// list starts with none of them.
func commandName(list []string) string {
	if len(list) == 0 {
		return ""
	}
	named, longest := "", 0
	for _, l := range leaves {
		words := l.words()
		switch {
		case words[0] != list[0]:
		case len(words) > longest && len(words) <= len(list) && slices.Equal(words, list[:len(words)]):
			named, longest = l.path, len(words)
		// string integrations alone is string integrations list.
		case longest == 0 && slices.Contains(l.aliases, list[0]):
			named = l.path
		}
	}
	return named
}

// installIDFile is the file, beside the saved key, that keeps the install id.
const installIDFile = "install-id"

// uuidForm is a UUID as X-String-Install-Id carries it: 8-4-4-4-12 lowercase
// hex digits.
var uuidForm = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// keptInstallID is this installation's id: a random UUID that string makes
// the first time a request to String carries it, and keeps beside the saved
// key, so that String can count installs as well as accounts. It is "" when
// there is no home directory, or the id can't be read or kept there, since a
// new id on each run would count each run as an install.
func keptInstallID(env func(string) (string, bool)) string {
	key, ok := credentialsPath(env)
	if !ok {
		return ""
	}
	path := filepath.Join(filepath.Dir(key), installIDFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		data, err = keepFirst(path, []byte(newUUID()+"\n"))
	}
	if err != nil {
		return ""
	}
	if id := strings.ToLower(strings.TrimSpace(string(data))); uuidForm.MatchString(id) {
		return id
	}
	// A new id replaces whatever else the file holds.
	id := newUUID()
	if replaceFile(path, []byte(id+"\n"), 0o600) != nil {
		return ""
	}
	return id
}

// keepFirst puts data at path unless a file is there already, and returns
// what path holds then, so that two runs that start at once both keep the
// first one's id.
func keepFirst(path string, data []byte) ([]byte, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	if closed := file.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return nil, err
	}
	// A hard link takes path only while it is free. A file system without
	// hard links gets a rename instead, which replaces a file that another
	// run put there meanwhile.
	if err := os.Link(file.Name(), path); err != nil && !errors.Is(err, fs.ErrExist) {
		if err := os.Rename(file.Name(), path); err != nil {
			return nil, err
		}
	}
	return os.ReadFile(path)
}

// newUUID is a random version 4 UUID, in lowercase.
func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
