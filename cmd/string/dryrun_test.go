package main

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// dryRunNow is the clock of the dry runs here.
var dryRunNow = time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)

// dryRunAt runs string with vars and no network at dryRunNow, as exec says
// it runs.
func dryRunAt(t *testing.T, vars map[string]string, exec execCtx, list ...string) result {
	t.Helper()
	return dryRunPriced(t, releasePriceList, vars, exec, list...)
}

// dryRunInstallID is the install id kept in the home that dryRunPriced
// makes.
const dryRunInstallID = "5f0c3a9e-8b1d-4e2a-9c7f-1a2b3c4d5e6f"

// dryRunPriced is dryRunAt where String's price list is prices, and an empty
// prices doesn't answer. Without a HOME in vars, it runs in a new one that
// keeps dryRunInstallID.
func dryRunPriced(t *testing.T, prices string, vars map[string]string, exec execCtx, list ...string) result {
	t.Helper()
	if vars["HOME"] == "" {
		vars["HOME"] = t.TempDir()
		config := filepath.Join(vars["HOME"], ".config", "string")
		if err := os.MkdirAll(config, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(config, "install-id"), []byte(dryRunInstallID+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var stdout, stderr bytes.Buffer
	status := run(list, runtime{env: envOf(vars), client: &http.Client{Transport: priceListOnly{t, prices}}, stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, exec: exec, now: func() time.Time { return dryRunNow }})
	return result{status, stdout.String(), stderr.String()}
}

// releasePriceList is String's price list with this release's prices.
const releasePriceList = `{"currency":"USD","plans":[],"free":{"requestsPerSecond":2,"per1kUsd":{"fetchStandard":0.3,"fetchPremium":1.5,"browserStandard":1.8,"browserPremium":4.8,"search":1.2},"keyless":{"requestsPerDayPerAddress":50,"creditsPerDayPerAddress":100}}}`

// priceListOnly answers a read of the price list, sent without a key, with
// list, and fails the test on any other request: a dry run sends nothing
// else. An empty list fails the read.
type priceListOnly struct {
	t    *testing.T
	list string
}

func (p priceListOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/v1/pricing") || r.Header.Get("Authorization") != "" {
		return noNetwork{p.t}.RoundTrip(r)
	}
	if p.list == "" {
		return nil, errors.New("connection refused")
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(p.list)), Request: r}, nil
}

// --dry-run prints the request each command would send, headers and all
// but the key, after what it would cost, and sends nothing.
func TestADryRunPrintsTheRequestItWouldSendAndSendsNothing(t *testing.T) {
	const fetchCost = "# Cost: up to $0.0048 for the fetch, at Starter rates; it depends on how String fetches the page, and is less on higher plans.\n"
	const searchCost = "# Cost: up to $0.0012 a page of about ten results, at Starter rates; less on higher plans.\n"
	sent := func(exec execCtx, path, command string) string {
		mode := "non-interactive"
		if exec.agent != "" {
			mode = "agent"
		}
		headers := "Authorization: Bearer test-ke…\nContent-Type: application/json\nUser-Agent: " + userAgent(exec) + "\n"
		if exec.doNotTrack {
			return "POST https://request.usestring.ai/v1/" + path + "\n" + headers + "\n"
		}
		if exec.agent != "" {
			headers += "X-String-Agent: " + exec.agent + "\nX-String-Agent-Raw: " + exec.agentRaw + "\n"
		}
		headers += "X-String-Cli-Mode: " + mode + "\nX-String-Command: " + command + "\nX-String-Install-Id: " + dryRunInstallID + "\n"
		return "POST https://request.usestring.ai/v1/" + path + "\n" + headers + "\n"
	}
	agent := execCtx{agent: "claude-code", agentRaw: "claude-code_2-1-322_agent"}
	input := filepath.Join(t.TempDir(), "crawl.json")
	if err := writePrivate(input, map[string]any{"maxPages": 30}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		about string
		exec  execCtx
		list  []string
		want  string
	}{
		{"a fetch", execCtx{}, []string{"fetch", "https://example.com", "--executeJS", "--dry-run"},
			fetchCost + sent(execCtx{}, "fetch", "fetch") + `{"executeJS":true,"format":"markdown","method":"GET","url":"https://example.com/"}` + "\n"},
		{"a fetch under an agent", agent, []string{"https://example.com", "--dry-run"},
			fetchCost + sent(agent, "fetch", "fetch") + `{"format":"markdown","method":"GET","url":"https://example.com/"}` + "\n"},
		{"a fetch under DO_NOT_TRACK", execCtx{doNotTrack: true}, []string{"fetch", "https://example.com", "--dry-run"},
			fetchCost + sent(execCtx{doNotTrack: true}, "fetch", "fetch") + `{"format":"markdown","method":"GET","url":"https://example.com/"}` + "\n"},
		{"a fetch into a schema", execCtx{}, []string{"fetch", "https://example.com", "--jsonSchema", `{"type":"object"}`, "--dry-run"},
			strings.TrimSuffix(fetchCost, ".\n") + ", and jsonSchema adds a fee that grows with the page and the schema.\n" + sent(execCtx{}, "fetch", "fetch") + `{"format":"json","jsonSchema":{"type":"object"},"method":"GET","url":"https://example.com/"}` + "\n"},
		{"a request", execCtx{}, []string{"request", "POST", "https://api.example.com/orders", "--body", `{"sku":"A1"}`, "--dry-run"},
			fetchCost + sent(execCtx{}, "fetch", "request") + `{"body":"{\"sku\":\"A1\"}","format":"json","method":"POST","url":"https://api.example.com/orders"}` + "\n"},
		{"a search", execCtx{}, []string{"search", "coffee", "--dry-run"},
			searchCost + sent(execCtx{}, "search", "search") + `{"query":"coffee"}` + "\n"},
		{"a search with the AI Overview", execCtx{}, []string{"search", "coffee", "--aiOverview", "--dry-run"},
			strings.Replace(searchCost, "$0.0012", "$0.0024", 1) + sent(execCtx{}, "search", "search") + `{"aiOverview":true,"query":"coffee"}` + "\n"},
		{"a quote", execCtx{}, []string{"sitemap", "submit", "https://example.com", "--dry-run"},
			"# Cost: nothing to submit, which gets the quote for 10 pages (the default maxPages) at String's rate per page; nothing is crawled or charged until the quote is approved.\n" + sent(execCtx{}, "sitemap", "sitemap submit") + `{"url":"https://example.com/"}` + "\n"},
		{"a quote for pages from --input", execCtx{}, []string{"sitemap", "submit", "https://example.com", "--input", input, "--dry-run"},
			"# Cost: nothing to submit, which gets the quote for 30 pages (maxPages) at String's rate per page; nothing is crawled or charged until the quote is approved.\n" + sent(execCtx{}, "sitemap", "sitemap submit") + `{"maxPages":30,"url":"https://example.com/"}` + "\n"},
		{"a crawl approved at once", execCtx{}, []string{"sitemap", "submit", "https://example.com", "--maxPages", "200", "--approve", "--wait", "--dry-run"},
			"# Cost: the quote for 200 pages (maxPages) at String's rate per page, which --approve accepts at once; the crawl never costs more than the quote.\n" + sent(execCtx{}, "sitemap", "sitemap submit") + `{"maxPages":200,"url":"https://example.com/"}` + "\n"},
		{"a crawl with a budget and the sitemap", execCtx{}, []string{"sitemap", "submit", "https://example.com", "--maxPages", "200", "--useSitemap", "--budgetUsd", "5", "--approve", "--dry-run"},
			"# Cost: the quote for 201 pages (maxPages, plus 1 for useSitemap) at String's rate per page, which --approve accepts at once; the crawl never costs more than budgetUsd, $5.\n" + sent(execCtx{}, "sitemap", "sitemap submit") + `{"budgetUsd":5,"maxPages":200,"url":"https://example.com/","useSitemap":true}` + "\n"},
	} {
		got := dryRunAt(t, map[string]string{"STRING_API_KEY": "test-key-abcdefghijkl"}, c.exec, c.list...)
		if want := "# A dry run: string sent nothing.\n" + c.want; got.status != 0 || got.output != want || got.errors != "" {
			t.Errorf("%s: exit %d, stderr %q, stdout:\n%s\nwant:\n%s", c.about, got.status, got.errors, got.output, want)
		}
	}

	// --json gives the same as one object, and the API's address is the one
	// the request would go to.
	got := dryRunAt(t, map[string]string{"STRING_API_KEY": "test-key-abcdefghijkl", "STRING_API_BASE_URL": "https://api.example.test/v1"}, agent, "search", "coffee", "--dry-run", "--json")
	want := `{"dry_run":{"request":{"method":"POST","url":"https://api.example.test/v1/search","headers":{"Authorization":"Bearer test-ke…","Content-Type":"application/json","User-Agent":"` + userAgent(agent) + `","X-String-Agent":"claude-code","X-String-Agent-Raw":"claude-code_2-1-322_agent","X-String-Cli-Mode":"agent","X-String-Command":"search","X-String-Install-Id":"` + dryRunInstallID + `"},"body":{"query":"coffee"}},"cost":"up to $0.0012 a page of about ten results, at Starter rates; less on higher plans"}}` + "\n"
	if got.status != 0 || got.output != want || got.errors != "" {
		t.Errorf("--json: exit %d, stderr %q, stdout:\n%s\nwant:\n%s", got.status, got.errors, got.output, want)
	}
	// What <, > and & a body holds is shown as it is sent.
	got = dryRunAt(t, map[string]string{"STRING_API_KEY": "test-key-abcdefghijkl"}, execCtx{}, "search", "<b>&</b>", "--dry-run", "--json")
	if !strings.Contains(got.output, `"body":{"query":"<b>&</b>"}`) {
		t.Errorf("a query with <, > and &: %s", got.output)
	}

	// An amount reads as money does, whatever float arithmetic left of it.
	tenth, fifth, fetch := 0.1, 0.2, mostAFetchCosts
	for _, c := range []struct {
		usd  float64
		want string
	}{{fetch, "$0.0048"}, {101 * fetch, "$0.4848"}, {tenth + fifth, "$0.30"}, {2.5, "$2.50"}, {5, "$5"}} {
		if got := dollars(c.usd); got != c.want {
			t.Errorf("dollars(%v) = %s, want %s", c.usd, got, c.want)
		}
	}
}

// A dry run refuses what the command itself would refuse before it sends
// anything, with the same error.
func TestADryRunIsRefusedWhereTheCommandWouldBe(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing", "page.md")
	for _, c := range []struct {
		about string
		key   string
		list  []string
		exit  int
		error string
	}{
		{"a field that needs a key", "", []string{"fetch", "https://example.com", "--mainContentOnly", "--dry-run"}, exitAuth, "error: `--mainContentOnly` needs a key."},
		{"request without a key", "", []string{"request", "POST", "https://example.com", "--dry-run"}, exitAuth, "error: string request needs a key.\n"},
		{"a crawl without a key", "", []string{"sitemap", "submit", "https://example.com", "--dry-run"}, exitAuth, "error: string sitemap needs a key.\n"},
		{"a sitemap command but submit", "test-key", []string{"sitemap", "status", "job-1", "--dry-run"}, exitUsage, "error: --dry-run applies only to sitemap submit\n"},
		{"an -o path that can't take a file", "test-key", []string{"fetch", "https://example.com", "-o", missing, "--dry-run"}, exitUsage, "error: Can't save to " + missing},
		{"--fields on Markdown", "test-key", []string{"fetch", "https://example.com", "--fields", "title", "--dry-run"}, exitUsage, "error: string fetch prints the page as Markdown, and --fields chooses fields of JSON."},
	} {
		got := dryRunAt(t, map[string]string{"STRING_API_KEY": c.key}, execCtx{}, c.list...)
		if got.status != c.exit || got.output != "" || !strings.HasPrefix(got.errors, c.error) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q, want exit %d and %q", c.about, got.status, got.output, got.errors, c.exit, c.error)
		}
	}
}

// Without a key, a dry run says what the call would take of the day's
// keyless allowance, and what this machine last heard was left of it today.
func TestADryRunWithoutAKeySaysWhatItTakesOfTheDaysAllowance(t *testing.T) {
	home := t.TempDir()
	cost := func(list ...string) string {
		t.Helper()
		got := dryRunAt(t, map[string]string{"HOME": home}, execCtx{}, append(list, "--dry-run")...)
		lines := strings.Split(got.output, "\n")
		if got.status != 0 || len(lines) < 3 || strings.Contains(got.output, "Authorization") {
			t.Fatalf("%v: exit %d, stderr %q, stdout:\n%s", list, got.status, got.errors, got.output)
		}
		return lines[1]
	}
	const allowance = "# Cost: nothing, keyless: 1 of the 50 requests and %s of the 100 credits an IP address has a day"
	for _, c := range []struct {
		list []string
		want string
	}{
		{[]string{"fetch", "https://example.com"}, strings.Replace(allowance, "%s", "1", 1) + "."},
		{[]string{"fetch", "https://example.com", "--executeJS"}, strings.Replace(allowance, "%s", "5", 1) + "."},
		{[]string{"search", "coffee"}, strings.Replace(allowance, "%s", "5", 1) + "."},
	} {
		if got := cost(c.list...); got != c.want {
			t.Errorf("%v: %q, want %q", c.list, got, c.want)
		}
	}
	// A keyless fetch sends no method, which keyless refuses.
	got := dryRunAt(t, map[string]string{"HOME": home}, execCtx{}, "fetch", "https://example.com", "--dry-run", "--json")
	if !strings.Contains(got.output, `"body":{"format":"markdown","url":"https://example.com/"}}`) {
		t.Errorf("a keyless fetch's body: %s", got.output)
	}

	path, _ := keylessStatePath(envOf(map[string]string{"HOME": home}))
	requests, credits := int64(41), int64(87)
	for _, c := range []struct {
		about string
		state keylessState
		left  string
	}{
		{"what was left earlier today", keylessState{RequestsRemaining: &requests, CreditsRemaining: &credits, At: dryRunNow.Add(-28 * time.Minute)}, "; 41 requests and 87 credits were left after this machine's last keyless call, at 14:02 UTC."},
		{"credits alone", keylessState{CreditsRemaining: &credits, At: dryRunNow.Add(-28 * time.Minute)}, "; 87 credits were left after this machine's last keyless call, at 14:02 UTC."},
		{"what was left yesterday", keylessState{RequestsRemaining: &requests, CreditsRemaining: &credits, At: dryRunNow.Add(-15 * time.Hour)}, "."},
		{"a state that says nothing was left", keylessState{At: dryRunNow.Add(-28 * time.Minute)}, "."},
	} {
		if err := writePrivate(path, c.state); err != nil {
			t.Fatal(err)
		}
		if got, want := cost("search", "coffee"), strings.Replace(allowance, "%s", "5", 1)+c.left; got != want {
			t.Errorf("%s: %q, want %q", c.about, got, want)
		}
	}
}

// A part of a page after the first comes from the local copy the first part
// saved, so its dry run would send nothing.
func TestADryRunOfALaterPartSendsNoRequest(t *testing.T) {
	base := api(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat("A line of the page.\n", 100))
	})
	vars := map[string]string{"HOME": t.TempDir(), "STRING_API_KEY": "test-key", "STRING_API_BASE_URL": base}
	if first := runAt(t, []string{"fetch", "https://example.com", "--max-tokens", "50"}, vars, dryRunNow); first.status != 0 {
		t.Fatalf("the first part: exit %d, stderr %q", first.status, first.errors)
	}
	part := []string{"fetch", "https://example.com", "--max-tokens", "50", "--offset", "50", "--dry-run"}
	got := dryRunAt(t, maps.Clone(vars), execCtx{}, part...)
	if want := "# A dry run: string sent nothing.\n# Cost: nothing, from the local copy of the page the first part saved.\n"; got.status != 0 || got.output != want {
		t.Errorf("the second part: exit %d, stdout:\n%s\nwant:\n%s", got.status, got.output, want)
	}
	got = dryRunAt(t, maps.Clone(vars), execCtx{}, append(part, "--json")...)
	if want := `{"dry_run":{"request":null,"cost":"nothing, from the local copy of the page the first part saved"}}` + "\n"; got.output != want {
		t.Errorf("the second part, --json: %s", got.output)
	}
	// Another page has no copy, so its part would be fetched.
	got = dryRunAt(t, maps.Clone(vars), execCtx{}, "fetch", "https://example.org", "--max-tokens", "50", "--offset", "50", "--dry-run")
	if !strings.Contains(got.output, "\nPOST "+base+"/fetch\n") {
		t.Errorf("a part with no copy: %s", got.output)
	}
}

// A dry run prints its request whole: --fields chooses fields of an answer,
// and --events records a wait, and a dry run has neither. fetch's notice
// about --json is left out, since --json already gives JSON.
func TestADryRunPrintsItsRequestWhatever(t *testing.T) {
	for _, list := range [][]string{
		{"search", "coffee", "--fields", "title,url", "--dry-run"},
		{"search", "coffee", "--fields", "title,url", "--dry-run", "--json"},
		{"fetch", "https://example.com", "--format", "json", "--fields", "statusCode", "--dry-run", "--json"},
		{"request", "POST", "https://api.example.com/orders", "--fields", "statusCode", "--dry-run", "--json"},
		{"sitemap", "submit", "https://example.com", "--approve", "--wait", "--events", "--dry-run"},
		{"fetch", "https://example.com", "--dry-run", "--json"},
	} {
		got := dryRunAt(t, map[string]string{"STRING_API_KEY": "test-key"}, execCtx{}, list...)
		whole := strings.HasPrefix(got.output, "# A dry run: string sent nothing.\n# Cost: ") || strings.HasPrefix(got.output, `{"dry_run":{"request":{"method":"POST"`)
		if got.status != 0 || !whole || strings.Contains(got.output, `"type"`) || got.errors != "" {
			t.Errorf("%v: exit %d, stderr %q, stdout:\n%s", list, got.status, got.errors, got.output)
		}
	}
}

// dryRunManifest is a site whose actions bill each way the manifest lists.
const dryRunManifest = `{"manifestVersion":2,"sites":[{"name":"yelp","title":"Yelp","version":"1.0.0","description":"Yelp business records.","actions":[
	{"name":"business","description":"Read business records.","input":{"type":"object","required":["items"],"additionalProperties":false,"properties":{
		"items":{"type":"array","items":{"type":"string","minLength":2},"minItems":1,"maxItems":3},
		"sort":{"type":"string","enum":["rating","distance"]},
		"limit":{"type":["null","integer"],"minimum":1,"maximum":50},
		"note":{"type":"string","maxLength":5}}},
		"requests":{"min":1,"max":2,"per":"item"},"billing":{"mode":"passthrough"}},
	{"name":"search","description":"Search.","input":{"type":"object","required":["term"],"properties":{"term":{"type":"string"},"pages":{"type":"integer"}}},
		"requests":{"min":1,"max":2,"per":"page","setup":1},"billing":{"mode":"passthrough"}},
	{"name":"lookup","description":"Many ids at once.","input":{"type":"object","properties":{"items":{"type":"array","items":{"type":"string"}},"tags":{"type":"array","items":{"type":"string"}}}},
		"requests":{"min":1,"max":1,"per":"batch","size":25},"billing":{"mode":"multiplier","factor":1.5}},
	{"name":"profile","description":"A list named for what it holds.","input":{"type":"object","required":["users"],"properties":{"users":{"type":["null","array"],"items":{"type":"string"}}}},
		"requests":{"min":1,"max":3,"per":"item"},"billing":{"mode":"passthrough"}},
	{"name":"video","description":"One item, no list.","input":{"type":"object","properties":{"video":{"type":"string"}}},
		"requests":{"min":1,"max":1,"per":"item"},"billing":{"mode":"passthrough"}},
	{"name":"compare","description":"Two lists.","input":{"type":"object","properties":{"users":{"type":"array","items":{"type":"string"}},"tags":{"type":"array","items":{"type":"string"}}}},
		"requests":{"min":1,"max":2,"per":"item"},"billing":{"mode":"passthrough"}},
	{"name":"posts","description":"Pages as maxPages.","input":{"type":"object","properties":{"maxPages":{"type":"integer"}}},
		"requests":{"min":1,"max":1,"per":"page","setup":4},"billing":{"mode":"passthrough"}},
	{"name":"thread","description":"Rows.","input":{"type":"object","properties":{"post":{"type":"string"}}},
		"requests":{"min":1,"max":5,"per":"run"},"billing":{"mode":"perRow","usd":0.001}},
	{"name":"menu","description":"One call.","input":{"type":"object","properties":{}},"requests":{"min":1,"max":1,"per":"run"},"billing":{"mode":"perCall","usd":0.05}},
	{"name":"hours","description":"Free.","input":{"type":"object","properties":{}},"requests":{"min":1,"max":1,"per":"run"},"billing":{"mode":"free"}},
	{"name":"photos","description":"Unlisted.","input":{"type":"object","properties":{}}}]}]}`

// integrations run --dry-run reads the manifest, checks the input against
// it as the API would, and prints the run's request and what the action
// lists it costs. It sends nothing more.
func TestADryRunOfAnIntegrationChecksTheInputAndSendsOnlyTheManifestRead(t *testing.T) {
	var asked []string
	base := api(t, func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.Path)
		io.WriteString(w, dryRunManifest)
	})
	upTo := func(requests, most string) string {
		return requests + ", each at your plan's rate: up to " + most + " at Starter rates"
	}
	nullLimit := inputFile(t, `{"items":["abc"],"limit":null}`)
	for _, c := range []struct {
		list []string
		cost string
		body string
	}{
		{[]string{"business", "--items", "abc", "--items", "def"}, upTo("2 to 4 requests", "$0.0192"), `{"items":["abc","def"]}`},
		{[]string{"business", "--items", "abc", "--limit", "50", "--sort", "rating"}, upTo("1 to 2 requests", "$0.0096"), `{"items":["abc"],"limit":50,"sort":"rating"}`},
		// Each bound takes its own value, and a length counts characters.
		{[]string{"business", "--items", "ab", "--items", "cd", "--items", "ef", "--limit", "1", "--note", "cafés"}, upTo("3 to 6 requests", "$0.0288"), `{"items":["ab","cd","ef"],"limit":1,"note":"cafés"}`},
		{[]string{"business", "--input", nullLimit}, upTo("1 to 2 requests", "$0.0096"), `{"items":["abc"],"limit":null}`},
		{[]string{"search", "--term", "pizza", "--pages", "3"}, upTo("3 to 7 requests", "$0.0336"), `{"pages":3,"term":"pizza"}`},
		{[]string{"search", "--term", "pizza"}, "1 to 2 requests a page and at most 1 more for the run, each at your plan's rate: up to $0.0096 a page plus $0.0048 at Starter rates", `{"term":"pizza"}`},
		{append([]string{"lookup", "--tags", "a"}, strings.Fields(strings.Repeat("--items x ", 30))...), "2 requests, each at 1.5 times your plan's rate: up to $0.0144 at Starter rates", `{"items":[` + strings.TrimSuffix(strings.Repeat(`"x",`, 30), ",") + `],"tags":["a"]}`},
		{[]string{"profile", "--users", "a", "--users", "b"}, upTo("2 to 6 requests", "$0.0288"), `{"users":["a","b"]}`},
		{[]string{"video", "--video", "v1"}, upTo("1 request", "$0.0048"), `{"video":"v1"}`},
		{[]string{"compare", "--users", "a", "--tags", "b"}, "1 to 2 requests an item, each at your plan's rate: up to $0.0096 an item at Starter rates", `{"tags":["b"],"users":["a"]}`},
		{[]string{"posts", "--maxPages", "3"}, upTo("3 to 7 requests", "$0.0336"), `{"maxPages":3}`},
		{[]string{"thread", "--post", "t3_1"}, "$0.001 a row it returns, its listed price; a run that returns no rows costs nothing", `{"post":"t3_1"}`},
		{[]string{"menu"}, "$0.05 for the run, its listed price", `{}`},
		{[]string{"hours"}, "nothing", `{}`},
		{[]string{"photos"}, "most actions bill each request they make at your plan's rate, and some bill per row: https://docs.usestring.ai/get-started/pricing#site-integrations", `{}`},
	} {
		asked = nil
		got := invoke(t, append(append([]string{"integrations", "run", "yelp"}, c.list...), "--dry-run"), base, "test-key-abcdefghijkl")
		want := "# A dry run: string sent nothing.\n# Cost: " + c.cost + ".\nPOST " + base + "/integrations/yelp/" + c.list[0] + "\nAuthorization: Bearer test-ke…\nContent-Type: application/json\nUser-Agent: " + userAgent(execCtx{}) + "\nX-String-Cli-Mode: non-interactive\nX-String-Command: integrations run\n\n" + c.body + "\n"
		if got.status != 0 || got.output != want || got.errors != "" || strings.Join(asked, ",") != "GET /v1/integrations/yelp" {
			t.Errorf("%v: exit %d, stderr %q, asked %v, stdout:\n%s\nwant:\n%s", c.list, got.status, got.errors, asked, got.output, want)
		}
	}

	// Input the API would refuse is refused here, with each problem.
	input := inputFile(t, `{"items":["abc"],"limit":2.5,"extra":true}`)
	for _, c := range []struct {
		list     []string
		problems string
	}{
		{[]string{"business", "--sort", "best", "--limit", "0", "--note", "toolong"}, `--items is required; --limit takes at least 1, not 0; --note takes at most 5 characters, not 7; --sort takes rating|distance, not "best"`},
		{[]string{"business", "--items", "a", "--items", "b", "--items", "cd", "--items", "ef"}, "--items takes at most 3 items, not 4; --items takes at least 2 characters, not 1"},
		{[]string{"business", "--limit", "51", "--input", input}, "extra is not one of its inputs; --limit takes at most 50, not 51"},
		{[]string{"business", "--input", input}, "extra is not one of its inputs; --limit takes null or an integer"},
		{[]string{"search"}, "--term is required"},
	} {
		asked = nil
		got := invoke(t, append(append([]string{"integrations", "run", "yelp"}, c.list...), "--dry-run"), base, "test-key")
		want := "error: yelp " + c.list[0] + " would refuse this input: " + c.problems + ".\n\nnext: run `string integrations list yelp` for its inputs\n"
		if got.status != exitUsage || got.output != "" || got.errors != want || strings.Join(asked, ",") != "GET /v1/integrations/yelp" {
			t.Errorf("%v: exit %d, asked %v, stderr:\n%s\nwant:\n%s", c.list, got.status, asked, got.errors, want)
		}
	}

	// Without a key, the run is refused before the manifest is read, as it
	// is without --dry-run.
	asked = nil
	if got := invoke(t, []string{"integrations", "run", "yelp", "menu", "--dry-run"}, base, ""); got.status != exitAuth || len(asked) != 0 {
		t.Errorf("keyless: exit %d, asked %v, stderr %q", got.status, asked, got.errors)
	}
}

// A dry run quotes String's price list, read without a key, and this
// release's prices when the list doesn't answer, which it says.
func TestADryRunQuotesStringsPriceList(t *testing.T) {
	const higher = `{"free":{"per1kUsd":{"browserPremium":6,"search":1.5},"keyless":{"requestsPerDayPerAddress":40,"creditsPerDayPerAddress":80}}}`
	const carried = " as this release has them, since String's price list didn't answer"
	const fetchRest = "; it depends on how String fetches the page, and is less on higher plans."
	key := map[string]string{"STRING_API_KEY": "test-key"}
	for _, c := range []struct {
		about  string
		prices string
		vars   map[string]string
		args   []string
		want   string
	}{
		{"a fetch", higher, key, []string{"fetch", "https://example.com"}, "# Cost: up to $0.006 for the fetch, at Starter rates" + fetchRest},
		{"a search with --aiOverview", higher, key, []string{"search", "coffee", "--aiOverview"}, "# Cost: up to $0.003 a page of about ten results, at Starter rates; less on higher plans."},
		{"a keyless fetch", higher, nil, []string{"fetch", "https://example.com"}, "# Cost: nothing, keyless: 1 of the 40 requests and 1 of the 80 credits an IP address has a day."},
		{"a list without the keyless allowance", `{"free":{"per1kUsd":{"browserPremium":6,"search":1.5},"keyless":null}}`, nil, []string{"search", "coffee"}, "# Cost: nothing, keyless: 1 of the 50 requests and 5 of the 100 credits an IP address has a day."},
		{"no list", "", key, []string{"fetch", "https://example.com"}, "# Cost: up to $0.0048 for the fetch, at Starter rates" + carried + fetchRest},
		{"a list without rates", `{"free":{"per1kUsd":null}}`, key, []string{"search", "coffee"}, "# Cost: up to $0.0012 a page of about ten results, at Starter rates" + carried + "; less on higher plans."},
		{"a list without a search rate", `{"free":{"per1kUsd":{"browserPremium":6}}}`, key, []string{"fetch", "https://example.com"}, "# Cost: up to $0.0048 for the fetch, at Starter rates" + carried + fetchRest},
		{"a list that isn't JSON", "<html>", key, []string{"fetch", "https://example.com"}, "# Cost: up to $0.0048 for the fetch, at Starter rates" + carried + fetchRest},
	} {
		vars := map[string]string{}
		maps.Copy(vars, c.vars)

		got := dryRunPriced(t, c.prices, vars, execCtx{}, append(c.args, "--dry-run")...)

		if lines := strings.Split(got.output, "\n"); got.status != 0 || got.errors != "" || len(lines) < 2 || lines[1] != c.want {
			t.Errorf("%s: exit %d, stderr %q, stdout:\n%s\nwant the line\n%s", c.about, got.status, got.errors, got.output, c.want)
		}
	}
}

// When this machine's last keyless call today left too little for the call,
// a dry run says String would ask for a payment, which string can't make.
func TestADryRunSaysWhenTheKeylessAllowanceCantPayForTheCall(t *testing.T) {
	home := t.TempDir()
	path, _ := keylessStatePath(envOf(map[string]string{"HOME": home}))
	none, few, plenty := int64(0), int64(4), int64(87)
	earlier, yesterday := dryRunNow.Add(-28*time.Minute), dryRunNow.Add(-15*time.Hour)
	payment := func(left, most string) string {
		return "# Cost: more than today's keyless allowance has left: " + left + " were left after this machine's last keyless call, at 14:02 UTC. String would then ask for up to " + most + " for the call, paid per call, which string can't do yet; string login gets a key."
	}
	for _, c := range []struct {
		about string
		state keylessState
		args  []string
		want  string
	}{
		{"no request left", keylessState{RequestsRemaining: &none, CreditsRemaining: &plenty, At: earlier}, []string{"fetch", "https://example.com"}, payment("0 requests and 87 credits", "$0.0048")},
		{"too few credits for a search", keylessState{RequestsRemaining: &plenty, CreditsRemaining: &few, At: earlier}, []string{"search", "coffee"}, payment("87 requests and 4 credits", "$0.0012")},
		{"too few credits for --executeJS", keylessState{CreditsRemaining: &few, At: earlier}, []string{"fetch", "https://example.com", "--executeJS"}, payment("4 credits", "$0.0048")},
		{"enough credits for a fetch", keylessState{RequestsRemaining: &plenty, CreditsRemaining: &few, At: earlier}, []string{"fetch", "https://example.com"}, "# Cost: nothing, keyless: 1 of the 50 requests and 1 of the 100 credits an IP address has a day; 87 requests and 4 credits were left after this machine's last keyless call, at 14:02 UTC."},
		{"none left yesterday", keylessState{RequestsRemaining: &none, CreditsRemaining: &none, At: yesterday}, []string{"fetch", "https://example.com"}, "# Cost: nothing, keyless: 1 of the 50 requests and 1 of the 100 credits an IP address has a day."},
	} {
		if err := writePrivate(path, c.state); err != nil {
			t.Fatal(err)
		}

		got := dryRunAt(t, map[string]string{"HOME": home}, execCtx{}, append(c.args, "--dry-run")...)

		if lines := strings.Split(got.output, "\n"); got.status != 0 || len(lines) < 2 || lines[1] != c.want {
			t.Errorf("%s: exit %d, stderr %q, stdout:\n%s\nwant the line\n%s", c.about, got.status, got.errors, got.output, c.want)
		}
	}
}
