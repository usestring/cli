// Command release makes and checks what the release workflow publishes on the
// download host beside a release's archives: manifest.json, which lists each
// platform's archive with its size and SHA-256, and manifest.json.sig, the
// signatures an installed copy of string checks it with. It also makes the
// signing keys, checks the ones a release run holds before it builds
// anything, answers the workflow's questions about a tag and about moving
// /stable, so that the workflow orders versions exactly as string does,
// writes the Homebrew formula and the Scoop manifest for a release, and reads
// back what either one installs.
//
//	go run ./tools/release keygen FILE
//	go run ./tools/release keys
//	go run ./tools/release manifest DIR VERSION PUBLISHED > manifest.json
//	go run ./tools/release sign manifest.json > manifest.json.sig
//	go run ./tools/release verify manifest.json manifest.json.sig
//	go run ./tools/release tag TAG
//	go run ./tools/release promote EVENT VERSION CURRENT
//	go run ./tools/release formula DIR VERSION > Formula/string.rb
//	go run ./tools/release scoop DIR VERSION > bucket/string.json
//	go run ./tools/release installs Formula/string.rb
//
// Versions are written without a v, as in 0.3.0. Run from the commit being
// released, sign and verify check against the keys that commit's binaries
// trust (internal/release/keys.go), so a release they would refuse is never
// published.
package main

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/usestring/cli/internal/release"
)

const usage = `Usage:
  release keygen FILE                     make a signing key: its seed goes to FILE, the public key to stdout
  release keys                            check RELEASE_SIGNING_KEY, and RELEASE_SIGNING_KEY_PREVIOUS if set
  release manifest DIR VERSION PUBLISHED  print manifest.json for the archives and checksums.txt in DIR
  release sign MANIFEST                   print manifest.json.sig, signed with RELEASE_SIGNING_KEY
  release verify MANIFEST SIGNATURES      check both as a copy of string built from this commit would
  release tag TAG                         print a release tag's version and whether it is a pre-release
  release promote EVENT VERSION CURRENT   print how /stable moves from CURRENT to VERSION, or refuse
  release formula DIR VERSION             print Formula/string.rb for the archives checksums.txt in DIR lists
  release scoop DIR VERSION               print bucket/string.json for the archives checksums.txt in DIR lists
  release installs FILE                   print what a formula (.rb) or Scoop manifest (.json) installs: its version, then each url and sha256
`

// The environment variables keys and sign read each key from, as the base64
// of its 32-byte seed. The second is set only while one key replaces another.
const (
	signingKey         = "RELEASE_SIGNING_KEY"
	previousSigningKey = "RELEASE_SIGNING_KEY_PREVIOUS"
)

// platform is a system and CPU that a release has an archive for.
type platform struct{ goos, goarch, ext string }

// archive is the platform's archive, named as .goreleaser.yaml names it.
func (p platform) archive() string {
	return "string_" + p.goos + "_" + p.goarch + p.ext
}

// platforms are the archives a manifest lists.
var platforms = []platform{
	{"darwin", "amd64", ".tar.gz"},
	{"darwin", "arm64", ".tar.gz"},
	{"linux", "amd64", ".tar.gz"},
	{"linux", "arm64", ".tar.gz"},
	{"windows", "amd64", ".zip"},
	{"windows", "arm64", ".zip"},
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, os.Getenv, release.TrustedKeys))
}

// run is the command with what it takes from outside passed in. trusted gives
// the keys that copies built from this commit accept, which tests replace.
func run(args []string, stdout, stderr io.Writer, getenv func(string) string, trusted func() ([]ed25519.PublicKey, error)) int {
	arity := map[string]int{"keygen": 1, "keys": 0, "manifest": 3, "sign": 1, "verify": 2, "tag": 1, "promote": 3, "formula": 2, "scoop": 2, "installs": 1}
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	if n, ok := arity[args[0]]; !ok || n != len(args)-1 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	command, args := args[0], args[1:]
	var err error
	switch command {
	case "keygen":
		err = keygen(args[0], stdout)
	case "keys":
		err = keys(getenv, trusted, stdout)
	case "manifest":
		err = manifest(args[0], args[1], args[2], stdout)
	case "sign":
		err = sign(args[0], getenv, trusted, stdout, stderr)
	case "verify":
		err = verify(args[0], args[1], trusted, stdout)
	case "tag":
		err = tag(args[0], stdout)
	case "promote":
		err = promote(args[0], args[1], args[2], stdout)
	case "formula":
		err = formula(args[0], args[1], stdout)
	case "scoop":
		err = scoop(args[0], args[1], stdout)
	case "installs":
		err = installs(args[0], stdout)
	}
	if err != nil {
		fmt.Fprintf(stderr, "release %s: %v\n", command, err)
		return 1
	}
	return 0
}

// keygen makes a new signing key. Its seed goes to path, as base64 and a
// newline, in a file that only its owner can read and that keygen creates:
// it never replaces a file, which may hold the only copy of another key. The
// public key goes to stdout, for internal/release/keys.go.
func keygen(path string, stdout io.Writer) error {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%s already exists, and keygen never replaces a key", path)
	}
	if err != nil {
		return err
	}
	_, err = file.WriteString(base64.StdEncoding.EncodeToString(private.Seed()) + "\n")
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		// The file is the one created above, so nothing else is lost.
		os.Remove(path)
		return err
	}
	_, err = fmt.Fprintln(stdout, base64.StdEncoding.EncodeToString(public))
	return err
}

// keys checks the signing keys a release run holds, before it builds
// anything: RELEASE_SIGNING_KEY must be one of the keys this build trusts, so
// that sign takes it later, and RELEASE_SIGNING_KEY_PREVIOUS, set while one
// key replaces another, must be a key, and another one. It prints the public
// keys, which are not secret, and nothing of a seed.
func keys(getenv func(string) string, trusted func() ([]ed25519.PublicKey, error), stdout io.Writer) error {
	list, err := trustedKeys(trusted)
	if err != nil {
		return err
	}
	primary, err := seedFrom(getenv, signingKey)
	if err != nil {
		return err
	}
	if primary == nil {
		return fmt.Errorf("%s is not set", signingKey)
	}
	public := ed25519.NewKeyFromSeed(primary).Public().(ed25519.PublicKey)
	if !slices.ContainsFunc(list, func(key ed25519.PublicKey) bool { return key.Equal(public) }) {
		return fmt.Errorf("%s has the public key %s, which is not one of the keys this build trusts, so the copies built from this commit would refuse its releases. Either the secret holds another key, or internal/release/keys.go at this commit does not have it yet, as before a rotation's pull request is merged", signingKey, encodeKey(public))
	}
	previous, err := seedFrom(getenv, previousSigningKey)
	if err != nil {
		return err
	}
	if previous != nil && bytes.Equal(previous, primary) {
		return fmt.Errorf("%s holds the same key as %s", previousSigningKey, signingKey)
	}
	var out strings.Builder
	out.WriteString("This build trusts these release signing keys:\n")
	for _, key := range list {
		fmt.Fprintf(&out, "  %s\n", encodeKey(key))
	}
	fmt.Fprintf(&out, "%s has the public key %s, one of them.\n", signingKey, encodeKey(public))
	if previous != nil {
		fmt.Fprintf(&out, "%s is set, with the public key %s, so each release is signed with it as well.\n", previousSigningKey, encodeKey(ed25519.NewKeyFromSeed(previous).Public().(ed25519.PublicKey)))
	}
	_, err = io.WriteString(stdout, out.String())
	return err
}

// trustedKeys gives the keys this build trusts, and refuses none at all.
func trustedKeys(trusted func() ([]ed25519.PublicKey, error)) ([]ed25519.PublicKey, error) {
	list, err := trusted()
	if err != nil {
		return nil, fmt.Errorf("the keys this build trusts: %w", err)
	}
	if len(list) == 0 {
		return nil, errors.New("this build trusts no release signing key, so no copy built from it could check a release; put the public keys in internal/release/keys.go first")
	}
	return list, nil
}

func encodeKey(key ed25519.PublicKey) string {
	return base64.StdEncoding.EncodeToString(key)
}

// manifest prints manifest.json for the release whose archives and
// checksums.txt are in dir. published is when the GitHub release was
// published, so that building the manifest again gives the same bytes, and
// so the same signatures, as the first time.
func manifest(dir, versionText, publishedText string, stdout io.Writer) error {
	v, err := release.ParseVersion(versionText)
	if err != nil {
		return err
	}
	published, err := time.Parse(time.RFC3339, publishedText)
	if err != nil {
		return fmt.Errorf("%q is not a time such as 2026-11-25T12:00:00Z", publishedText)
	}
	sums, err := readChecksums(filepath.Join(dir, "checksums.txt"))
	if err != nil {
		return err
	}
	m := release.Manifest{Schema: 1, Version: v.String(), Published: published.UTC(), Assets: map[string]release.Asset{}}
	for _, p := range platforms {
		name := p.archive()
		listed, ok := sums[name]
		if !ok {
			return fmt.Errorf("checksums.txt lists no %s", name)
		}
		sum, size, err := hashFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if sum != listed {
			return fmt.Errorf("%s has SHA-256 %s, but checksums.txt says %s", name, sum, listed)
		}
		m.Assets[release.Platform(p.goos, p.goarch)] = release.Asset{Name: name, SHA256: sum, Size: size}
	}
	// encoding/json writes struct fields in order and map keys sorted, so the
	// bytes depend only on what the manifest says.
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	// Each copy of string checks a manifest as ParseManifest does, and one
	// it refuses, such as one listing an empty archive, would stop them all.
	if _, err := release.ParseManifest(data); err != nil {
		return fmt.Errorf("string would refuse this manifest: %w", err)
	}
	_, err = stdout.Write(data)
	return err
}

// readChecksums reads GoReleaser's checksums.txt, a SHA-256 and a file name on
// each line, into a map from name to SHA-256.
func readChecksums(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sums := map[string]string{}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; scanner.Scan(); n++ {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 {
			return nil, fmt.Errorf("line %d of checksums.txt is not a SHA-256 and a file name", n)
		}
		if _, seen := sums[fields[1]]; seen {
			return nil, fmt.Errorf("checksums.txt lists %s twice", fields[1])
		}
		sums[fields[1]] = fields[0]
	}
	return sums, scanner.Err()
}

func hashFile(path string) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}

// sign prints manifest.json.sig for the manifest at path: a line signed with
// RELEASE_SIGNING_KEY, then, while one key replaces another, a line signed
// with RELEASE_SIGNING_KEY_PREVIOUS for the copies that trust only the old
// one. It refuses unless the first line verifies under the keys this commit's
// binaries trust. The previous key need not be one of them: after a leak it
// is not. Nothing sign prints holds a key.
func sign(path string, getenv func(string) string, trusted func() ([]ed25519.PublicKey, error), stdout, stderr io.Writer) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if _, err := release.ParseManifest(data); err != nil {
		return err
	}
	primary, err := seedFrom(getenv, signingKey)
	if err != nil {
		return err
	}
	if primary == nil {
		return fmt.Errorf("%s is not set", signingKey)
	}
	previous, err := seedFrom(getenv, previousSigningKey)
	if err != nil {
		return err
	}
	keys, err := trustedKeys(trusted)
	if err != nil {
		return err
	}
	signers := [][]byte{primary}
	if previous != nil {
		if bytes.Equal(previous, primary) {
			return fmt.Errorf("%s holds the same key as %s", previousSigningKey, signingKey)
		}
		signers = append(signers, previous)
	}
	var lines []string
	for i, seed := range signers {
		line, err := release.Sign(data, seed)
		if err != nil {
			return err
		}
		own := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
		if err := release.Verify(data, []byte(line), []ed25519.PublicKey{own}); err != nil {
			return fmt.Errorf("the signature made with %s does not verify under its own public key: %w", []string{signingKey, previousSigningKey}[i], err)
		}
		lines = append(lines, line)
	}
	if release.Verify(data, []byte(lines[0]), keys) != nil {
		return fmt.Errorf("%s is not one of the keys this build trusts, so the copies built from it would refuse this release", signingKey)
	}
	if previous != nil {
		fmt.Fprintf(stderr, "Signed with %s as well, for the copies that trust only the key it replaces.\n", previousSigningKey)
	}
	_, err = io.WriteString(stdout, strings.Join(lines, "\n")+"\n")
	return err
}

// seedFrom reads the seed in the environment variable name, or nil when it is
// not set. A secret set from a file can end in a newline or CRLF, which it
// ignores. Its error never quotes the value.
func seedFrom(getenv func(string) string, name string) ([]byte, error) {
	value := strings.TrimSpace(getenv(name))
	if value == "" {
		return nil, nil
	}
	seed, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%s is not the base64 of a %d-byte Ed25519 seed", name, ed25519.SeedSize)
	}
	return seed, nil
}

// verify checks a manifest and its signatures as a copy of string built from
// this commit would.
func verify(manifestPath, signaturesPath string, trusted func() ([]ed25519.PublicKey, error), stdout io.Writer) error {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return err
	}
	signatures, err := os.ReadFile(signaturesPath)
	if err != nil {
		return err
	}
	m, err := release.ParseManifest(data)
	if err != nil {
		return err
	}
	keys, err := trusted()
	if err != nil {
		return fmt.Errorf("the keys this build trusts: %w", err)
	}
	if err := release.Verify(data, signatures, keys); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "The manifest of %s is signed by a key this build trusts.\n", m.Version)
	return err
}

// tag checks that name is a release tag, v and a version as in v0.3.0 or
// v0.3.0-rc.1, and prints what the workflow keeps from it: the version
// without its v, and whether it is a pre-release. A tag with build metadata
// is refused: the install scripts take no + in a version, and two tags that
// differed only there would name the same release.
func tag(name string, stdout io.Writer) error {
	refused := fmt.Errorf("%q is not a release tag, which is v and a version such as v0.3.0 or v0.3.0-rc.1", name)
	text, ok := strings.CutPrefix(name, "v")
	if !ok || strings.Contains(text, "+") {
		return refused
	}
	v, err := release.ParseVersion(text)
	if err != nil {
		return refused
	}
	_, err = fmt.Fprintf(stdout, "version=%s\nprerelease=%t\n", v, v.Prerelease())
	return err
}

// promote decides whether the release workflow may point /stable at version
// while it names current, or nothing when current is "". event is what
// started the run: push for a tag pushed, workflow_dispatch for a run on a
// tag with promote=true. A tag push only moves /stable forward, and only to a
// release; a run by hand may move it back. A pre-release may take /stable
// only while it is missing or names a pre-release, which allows a rehearsal
// before the first release and refuses one after it. promote prints first,
// forward, same or back.
func promote(event, versionText, currentText string, stdout io.Writer) error {
	if event != "push" && event != "workflow_dispatch" {
		return fmt.Errorf("%q is not push or workflow_dispatch", event)
	}
	v, err := release.ParseVersion(versionText)
	if err != nil {
		return err
	}
	var current *release.Version
	if currentText != "" {
		c, err := release.ParseVersion(currentText)
		if err != nil {
			return fmt.Errorf("/stable does not name a version: %w", err)
		}
		current = &c
	}
	switch {
	case v.Prerelease() && event == "push":
		return fmt.Errorf("a tag push never points /stable at a pre-release; to rehearse with %s, run the workflow on v%[1]s with promote=true", v)
	case v.Prerelease() && current != nil && !current.Prerelease():
		return fmt.Errorf("/stable names %s, a release, and a pre-release takes its place only before the first release", current)
	case event == "push" && current != nil && v.Compare(*current) < 0:
		return fmt.Errorf("/stable names %s, which is newer than %s, and a tag push only moves it forward; to move it back, run the workflow on v%[2]s with promote=true", current, v)
	}
	direction := "first"
	if current != nil {
		direction = map[int]string{1: "forward", 0: "same", -1: "back"}[v.Compare(*current)]
	}
	_, err = fmt.Fprintln(stdout, direction)
	return err
}

// archiveName is the archive platforms has for a system and CPU.
func archiveName(goos, goarch string) string {
	for _, p := range platforms {
		if p.goos == goos && p.goarch == goarch {
			return p.archive()
		}
	}
	panic("no archive for " + goos + "/" + goarch)
}

// packaged is a release as the formula and the Scoop manifest name it: its
// version, and the SHA-256 of each archive. Both download the archives from
// the download host, as the install scripts do, so the host counts Homebrew's
// and Scoop's downloads too. Homebrew's livecheck and Scoop's checkver look
// for a later release in the GitHub repository each names as its homepage.
type packaged struct {
	version string
	sums    map[string]string
}

func (p packaged) Version() string {
	return p.version
}

func (p packaged) URL(goos, goarch string) string {
	return "https://cli.usestring.ai/v" + p.version + "/" + archiveName(goos, goarch)
}

func (p packaged) SHA256(goos, goarch string) string {
	return p.sums[archiveName(goos, goarch)]
}

// readPackaged reads the release whose checksums.txt is in dir. Homebrew and
// Scoop install what main names as soon as it names it, so neither file ever
// names a pre-release.
func readPackaged(dir, versionText string) (packaged, error) {
	v, err := release.ParseVersion(versionText)
	if err != nil {
		return packaged{}, err
	}
	if v.Prerelease() {
		return packaged{}, fmt.Errorf("%s is a pre-release, which the formula and the Scoop manifest never name", v)
	}
	sums, err := readChecksums(filepath.Join(dir, "checksums.txt"))
	if err != nil {
		return packaged{}, err
	}
	for _, p := range platforms {
		name := p.archive()
		sum, ok := sums[name]
		if !ok {
			return packaged{}, fmt.Errorf("checksums.txt lists no %s", name)
		}
		if decoded, err := hex.DecodeString(sum); err != nil || len(decoded) != sha256.Size || sum != strings.ToLower(sum) {
			return packaged{}, fmt.Errorf("checksums.txt gives %s the SHA-256 %q, which is not 64 lowercase hex digits", name, sum)
		}
	}
	return packaged{version: v.String(), sums: sums}, nil
}

// formulaTemplate names the version itself: Homebrew reads one from the path
// of a GitHub release's URL only, and from any other URL reads it from the
// archive's name, which gives 64, from arm64 or amd64. Its livecheck reads
// the version tags at its homepage, the GitHub repository, as the download
// host has no list of them.
var formulaTemplate = template.Must(template.New("formula").Parse(`# The release workflow writes this file with tools/release for each release
# and commits it to main, so a change to it belongs in tools/release.
class String < Formula
  desc "Command-line access to String Web Access"
  homepage "https://github.com/usestring/cli"
  version "{{.Version}}"
  license "MIT"

  livecheck do
    url :homepage
    regex(/^v?(\d+(?:\.\d+)+)$/i)
  end

  on_macos do
    on_arm do
      url "{{.URL "darwin" "arm64"}}"
      sha256 "{{.SHA256 "darwin" "arm64"}}"
    end
    on_intel do
      url "{{.URL "darwin" "amd64"}}"
      sha256 "{{.SHA256 "darwin" "amd64"}}"
    end
  end

  on_linux do
    on_arm do
      url "{{.URL "linux" "arm64"}}"
      sha256 "{{.SHA256 "linux" "arm64"}}"
    end
    on_intel do
      url "{{.URL "linux" "amd64"}}"
      sha256 "{{.SHA256 "linux" "amd64"}}"
    end
  end

  def install
    bin.install "string"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/string --version")

    # Without a key, fetch and search go out over the network; a key-only command is refused
    # before any request, so it checks the missing-key path offline.
    ENV.delete("STRING_API_KEY")
    ENV.delete("XDG_CONFIG_HOME")
    assert_match "needs a key", shell_output("#{bin}/string sitemap list 2>&1", 3)
  end
end
`))

// formula prints Formula/string.rb, which installs the release's binary for
// the machine's system and CPU, so that Homebrew needs no Go to install it.
func formula(dir, versionText string, stdout io.Writer) error {
	p, err := readPackaged(dir, versionText)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	if err := formulaTemplate.Execute(&out, p); err != nil {
		return err
	}
	_, err = stdout.Write(out.Bytes())
	return err
}

// scoopURL is a download in the Scoop manifest, with its SHA-256 where the
// manifest names one release.
type scoopURL struct {
	URL  string `json:"url"`
	Hash string `json:"hash,omitempty"`
}

// scoopManifest is bucket/string.json. Scoop's checkver and autoupdate let
// its own tools fill in a later release, as they do for other buckets, and
// Scoop ignores the "##" key, which holds a comment.
type scoopManifest struct {
	Comment      string              `json:"##"`
	Version      string              `json:"version"`
	Description  string              `json:"description"`
	Homepage     string              `json:"homepage"`
	License      string              `json:"license"`
	Architecture map[string]scoopURL `json:"architecture"`
	Bin          string              `json:"bin"`
	Checkver     string              `json:"checkver"`
	Autoupdate   struct {
		Architecture map[string]scoopURL `json:"architecture"`
		Hash         scoopURL            `json:"hash"`
	} `json:"autoupdate"`
}

// scoop prints bucket/string.json, the Scoop manifest for the release's
// Windows archives.
func scoop(dir, versionText string, stdout io.Writer) error {
	p, err := readPackaged(dir, versionText)
	if err != nil {
		return err
	}
	// Scoop's autoupdate puts each later version in place of $version.
	later := packaged{version: "$version"}
	m := scoopManifest{
		Comment:     "The release workflow writes this file with tools/release for each release and commits it to main, so a change to it belongs in tools/release.",
		Version:     p.version,
		Description: "Command-line access to String Web Access",
		Homepage:    "https://github.com/usestring/cli",
		License:     "MIT",
		Architecture: map[string]scoopURL{
			"64bit": {URL: p.URL("windows", "amd64"), Hash: p.SHA256("windows", "amd64")},
			"arm64": {URL: p.URL("windows", "arm64"), Hash: p.SHA256("windows", "arm64")},
		},
		Bin:      "string.exe",
		Checkver: "github",
	}
	m.Autoupdate.Architecture = map[string]scoopURL{
		"64bit": {URL: later.URL("windows", "amd64")},
		"arm64": {URL: later.URL("windows", "arm64")},
	}
	m.Autoupdate.Hash = scoopURL{URL: "$baseurl/checksums.txt"}
	// Scoop's own tools indent manifests with four spaces.
	data, err := json.MarshalIndent(m, "", "    ")
	if err != nil {
		return err
	}
	_, err = stdout.Write(append(data, '\n'))
	return err
}

// installs prints what a formula (.rb) or a Scoop manifest (.json) installs:
// the version it names, then each archive's URL and the SHA-256 checked
// against it, one pair to a line, sorted. promote keeps main's copy of either
// file when this prints the same for it as for the file the tag's
// tools/release writes, so a change made on main to the rest of the file
// stays. It refuses a file it cannot read, which promote counts as different.
func installs(path string, stdout io.Writer) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var version string
	var archives []string
	switch filepath.Ext(path) {
	case ".rb":
		version, archives, err = formulaInstalls(string(data))
	case ".json":
		version, archives, err = scoopInstalls(data)
	default:
		return fmt.Errorf("%s is neither a formula (.rb) nor a Scoop manifest (.json)", path)
	}
	switch {
	case err != nil:
		return fmt.Errorf("%s: %w", path, err)
	case version == "":
		return fmt.Errorf("%s names no version", path)
	case len(archives) == 0:
		return fmt.Errorf("%s installs no archive", path)
	}
	slices.Sort(archives)
	_, err = fmt.Fprintf(stdout, "%s\n%s\n", version, strings.Join(archives, "\n"))
	return err
}

// formulaInstalls reads a formula as formulaTemplate writes one: the version
// on a line of the class's own, and each url on a line with its sha256 on the
// next. A line that starts as one of these does but is not in that form is an
// error, so that no url goes unread.
func formulaInstalls(text string) (string, []string, error) {
	lines := strings.Split(text, "\n")
	var versions, archives []string
	for i := 0; i < len(lines); i++ {
		code := strings.TrimLeft(lines[i], " \t")
		switch {
		case strings.HasPrefix(code, `version "`):
			version, ok := quoted(code, "version")
			if !ok || lines[i] != "  "+code {
				return "", nil, fmt.Errorf("line %d is not a version line of the class's own: %s", i+1, lines[i])
			}
			versions = append(versions, version)
		case strings.HasPrefix(code, `url "`):
			url, ok := quoted(code, "url")
			if !ok {
				return "", nil, fmt.Errorf("line %d is not a url line: %s", i+1, lines[i])
			}
			if i+1 == len(lines) {
				return "", nil, fmt.Errorf("line %d gives a url with no sha256 line after it", i+1)
			}
			sum, ok := quoted(strings.TrimLeft(lines[i+1], " \t"), "sha256")
			if !ok {
				return "", nil, fmt.Errorf("line %d gives a url with no sha256 line after it", i+1)
			}
			archives = append(archives, url+" "+sum)
			i++
		case strings.HasPrefix(code, `sha256 "`):
			return "", nil, fmt.Errorf("line %d gives a sha256 with no url line before it", i+1)
		}
	}
	if len(versions) != 1 {
		return "", nil, fmt.Errorf("names %d versions on lines of the class's own, not 1", len(versions))
	}
	return versions[0], archives, nil
}

// quoted is the string in code when code is the name, a space and a single
// double-quoted string, as in url "https://...". Ruby could read a string
// holding a quote, a backslash or a # as something other than its text, so
// such a string counts as none.
func quoted(code, name string) (string, bool) {
	s, ok := strings.CutPrefix(code, name+` "`)
	if !ok {
		return "", false
	}
	s, ok = strings.CutSuffix(s, `"`)
	if !ok || strings.ContainsAny(s, `"\#`) {
		return "", false
	}
	return s, true
}

// scoopInstalls reads a Scoop manifest's version and the url and hash of each
// architecture. autoupdate's urls are where Scoop's own tools look for a
// later release, not what this one installs, so they are left out.
func scoopInstalls(data []byte) (string, []string, error) {
	var m struct {
		Version      string
		Architecture map[string]struct{ URL, Hash string }
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return "", nil, err
	}
	var archives []string
	for _, a := range m.Architecture {
		archives = append(archives, a.URL+" "+a.Hash)
	}
	return m.Version, archives, nil
}
