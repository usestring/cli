package main

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// reply is one answer of the API: a status, a header as "Name: value", and a
// body.
type reply struct {
	status int
	header string
	body   string
}

var busy = reply{http.StatusServiceUnavailable, "", `{"error":"Unavailable"}`}

// replying answers each request with the next of replies, and the last once
// they run out, and counts the requests in sent.
func replying(t *testing.T, sent *atomic.Int32, replies ...reply) string {
	t.Helper()
	return api(t, func(w http.ResponseWriter, r *http.Request) {
		next := replies[min(int(sent.Add(1))-1, len(replies)-1)]
		if name, value, ok := strings.Cut(next.header, ": "); ok {
			w.Header().Set(name, value)
		}
		w.WriteHeader(next.status)
		io.WriteString(w, next.body)
	})
}

// retried runs string against base through client with a clock that each
// wait moves on, and every random draw pinned at draw, and returns what it
// printed and the waits it made.
func retried(t *testing.T, client *http.Client, base string, draw float64, list ...string) (result, []time.Duration) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	var waits []time.Duration
	clock := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	status := run(list, runtime{
		env:    envOf(map[string]string{"STRING_API_KEY": "test-key", "STRING_API_BASE_URL": base, "HOME": t.TempDir()}),
		client: client,
		stdin:  strings.NewReader(""),
		stdout: &stdout,
		stderr: &stderr,
		sleep:  func(d time.Duration) { waits = append(waits, d); clock = clock.Add(d) },
		now:    func() time.Time { return clock },
		random: func() float64 { return draw },
	})
	return result{status, stdout.String(), stderr.String()}, waits
}

// A fetch or a search that String turns away for now, with a 502, 503 or
// 504, is sent twice more, after about 0.5s and then 1.5s, and each retry
// says so on stderr before the error, which comes last as ever.
func TestFetchAndSearchAreSentAgainWhileStringIsBusy(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		for _, list := range [][]string{{"search", "coffee"}, {"fetch", "https://example.com"}, {"example.com"}} {
			var sent atomic.Int32
			got, waits := retried(t, http.DefaultClient, replying(t, &sent, reply{status, "", `{"error":"Unavailable"}`}), 0.5, list...)
			said := "Unavailable (HTTP " + strconv.Itoa(status) + ")"
			want := "retry 1 of 2 in 0.5s · " + said + "\nretry 2 of 2 in 1.5s · " + said + "\nerror: " + said + "\n"
			// A bare domain's note that https:// was added comes first.
			if list[0] == "example.com" {
				want = "example.com names no scheme, so string uses https://example.com/\n" + want
			}
			if got.status != exitUpstream || sent.Load() != 3 || !slices.Equal(waits, []time.Duration{500 * time.Millisecond, 1500 * time.Millisecond}) || got.errors != want || got.output != "" {
				t.Errorf("%d to %v: exit %d, sent %d, waits %v\nstderr %q\nwant   %q", status, list, got.status, sent.Load(), waits, got.errors, want)
			}
		}
	}

	// One that goes through on a retry prints its answer once, and the same
	// request went each time, its body and key included.
	var bodies, keys []string
	base := api(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies, keys = append(bodies, string(body)), append(keys, r.Header.Get("Authorization"))
		if len(bodies) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		io.WriteString(w, `{"results":[{"title":"Coffee"}]}`)
	})
	got, _ := retried(t, http.DefaultClient, base, 0.5, "search", "coffee")
	if got.status != 0 || got.output != `{"results":[{"title":"Coffee"}]}`+"\n" || len(bodies) != 2 || bodies[0] == "" || bodies[0] != bodies[1] || keys[0] != "Bearer test-key" || keys[1] != keys[0] || strings.Count(got.errors, "retry ") != 1 {
		t.Errorf("a search that went through on a retry: exit %d, bodies %q, keys %q\nstdout %q\nstderr %q", got.status, bodies, keys, got.output, got.errors)
	}
}

// A 429 is sent again only when it asks for a wait of 10s or less, after at
// least that wait. So is a 502, 503 or 504 that gives a Retry-After. One that
// String says not to retry, any other status, and a call that isn't a fetch or
// a search, are never sent again.
func TestOnlyWhatCanGoThroughIsSentAgain(t *testing.T) {
	limited := func(header, body string) reply { return reply{http.StatusTooManyRequests, header, body} }
	for _, c := range []struct {
		about string
		reply reply
		list  []string
		sent  int32
		waits []time.Duration
	}{
		{"a 429 that asks for 3s", limited("Retry-After: 3", `{"error":"Too many requests"}`), []string{"search", "coffee"}, 3, []time.Duration{3 * time.Second, 3 * time.Second}},
		{"a 429 that asks for 10s", limited("Retry-After: 10", `{"error":"Too many requests"}`), []string{"fetch", "https://example.com"}, 3, []time.Duration{10 * time.Second, 10 * time.Second}},
		{"a 429 that asks in its body", limited("", `{"error":"Too many requests","retry_after_seconds":2}`), []string{"search", "coffee"}, 3, []time.Duration{2 * time.Second, 2 * time.Second}},
		{"a 429 that asks for a wait shorter than the backoff", limited("Retry-After: 1", `{"error":"Too many requests"}`), []string{"search", "coffee"}, 3, []time.Duration{time.Second, 1500 * time.Millisecond}},
		{"a 429 that asks for 11s", limited("Retry-After: 11", `{"error":"Too many requests"}`), []string{"search", "coffee"}, 1, nil},
		{"a 429 that asks for years", limited("Retry-After: 99999999999", `{"error":"Too many requests"}`), []string{"search", "coffee"}, 1, nil},
		{"a 429 that doesn't say", limited("", `{"error":"Too many requests"}`), []string{"search", "coffee"}, 1, nil},
		{"a 503 that asks for 2s", reply{http.StatusServiceUnavailable, "Retry-After: 2", `{"error":"Unavailable"}`}, []string{"search", "coffee"}, 3, []time.Duration{2 * time.Second, 2 * time.Second}},
		{"a 503 that asks for 30s", reply{http.StatusServiceUnavailable, "Retry-After: 30", `{"error":"Unavailable"}`}, []string{"search", "coffee"}, 1, nil},
		{"a 503 not to retry", reply{http.StatusServiceUnavailable, "", `{"error":"Unavailable","retryable":false}`}, []string{"fetch", "https://example.com"}, 1, nil},
		{"a 500", reply{http.StatusInternalServerError, "", `{"error":"Internal error"}`}, []string{"search", "coffee"}, 1, nil},
		{"a 400", reply{http.StatusBadRequest, "", `{"error":"bad query"}`}, []string{"search", "coffee"}, 1, nil},
		{"a 401", reply{http.StatusUnauthorized, "", `{"error":"Invalid key"}`}, []string{"search", "coffee"}, 1, nil},
		{"a 402", reply{http.StatusPaymentRequired, "", `{"error":"Out of credit"}`}, []string{"fetch", "https://example.com"}, 1, nil},
		{"a request", busy, []string{"request", "POST", "https://example.com/orders", "--body", "{}"}, 1, nil},
		{"a crawl's status", busy, []string{"sitemap", "status", "job-1"}, 1, nil},
		{"the balance", busy, []string{"balance"}, 1, nil},
	} {
		var sent atomic.Int32
		got, waits := retried(t, http.DefaultClient, replying(t, &sent, c.reply), 0.5, c.list...)
		if got.status == 0 || sent.Load() != c.sent || !slices.Equal(waits, c.waits) || strings.Count(got.errors, "retry ") != len(c.waits) {
			t.Errorf("%s: exit %d, sent %d, waits %v, want %d and %v\nstderr %q", c.about, got.status, sent.Load(), waits, c.sent, c.waits, got.errors)
		}
	}
}

// stall holds an answer back until the client gives up on it, or 10s pass.
// The server sees the client go only once the request's body is read.
func stall(r *http.Request) {
	io.Copy(io.Discard, r.Body)
	select {
	case <-r.Context().Done():
	case <-time.After(10 * time.Second):
	}
}

// countingTransport fails every request with err, as failingTransport does,
// and counts them in sent.
type countingTransport struct {
	err  error
	sent *atomic.Int32
}

func (c countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	c.sent.Add(1)
	return nil, c.err
}

// A request that got no answer, or an answer that broke off, is sent again,
// but not when TLS failed or a sandbox blocks the network, which would only
// come again, nor when a time limit ran out.
func TestALostConnectionIsTriedAgain(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: &net.AddrError{Err: "connection refused", Addr: "api.example.test:443"}}
	unknown := &net.DNSError{Err: "no such host", Name: "api.example.test", IsNotFound: true}
	certificate := &tls.CertificateVerificationError{Err: errors.New("x509: certificate signed by unknown authority")}
	for _, c := range []struct {
		about   string
		err     error
		sandbox bool
		sent    int32
		said    string
	}{
		{"a refused connection", refused, false, 3, " · string couldn't connect to api.example.test\nretry 2 of 2 in "},
		{"a name that doesn't resolve", unknown, false, 3, " · string couldn't find api.example.test: the name doesn't resolve\nretry 2 of 2 in "},
		{"a connection lost before the answer", io.ErrUnexpectedEOF, false, 3, " · string lost the connection to api.example.test before an answer came\nretry 2 of 2 in "},
		{"a certificate refused", certificate, false, 1, "error: string couldn't make a secure connection to api.example.test.\n"},
		{"a sandbox that blocks the network", unknown, true, 1, "error: string couldn't reach api.example.test: the sandbox this command runs in blocks the network.\n"},
	} {
		var sent atomic.Int32
		vars := map[string]string{"STRING_API_KEY": "test-key", "STRING_API_BASE_URL": "https://api.example.test/v1"}
		if c.sandbox {
			vars["CODEX_SANDBOX_NETWORK_DISABLED"] = "1"
		}
		got, _ := runWith(t, &http.Client{Transport: countingTransport{c.err, &sent}}, vars, "search", "coffee")
		if got.status != exitFailure || sent.Load() != c.sent || !strings.Contains(got.errors, c.said) {
			t.Errorf("%s: exit %d, sent %d, want %d\nstderr %q", c.about, got.status, sent.Load(), c.sent, got.errors)
		}
	}

	// An answer cut off before its end is tried again too.
	var sent atomic.Int32
	base := api(t, func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, `{"results":[`)
	})
	got, _ := retried(t, http.DefaultClient, base, 0.5, "search", "coffee")
	host := strings.TrimSuffix(strings.TrimPrefix(base, "http://"), "/v1")
	if got.status != exitFailure || sent.Load() != 3 || !strings.HasPrefix(got.errors, "retry 1 of 2 in 0.5s · string lost the connection to "+host+" before the whole answer came\n") {
		t.Errorf("an answer cut off: exit %d, sent %d\nstderr %q", got.status, sent.Load(), got.errors)
	}

	// One that runs out of time isn't.
	sent.Store(0)
	base = api(t, func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		stall(r)
	})
	got, _ = retried(t, http.DefaultClient, base, 0.5, "search", "coffee", "--timeout", "300ms")
	if got.status != exitTimeout || sent.Load() != 1 || strings.Contains(got.errors, "retry ") {
		t.Errorf("a search that ran out of time: exit %d, sent %d\nstderr %q", got.status, sent.Load(), got.errors)
	}
}

// --retries N sets how many retries at most, 0 turns them off, and the waits
// after the second go on growing threefold. fetch and search take it; other
// commands refuse it.
func TestRetriesSetsHowManyTimes(t *testing.T) {
	for _, c := range []struct {
		list  []string
		sent  int32
		waits []time.Duration
	}{
		{[]string{"search", "coffee", "--retries", "0"}, 1, nil},
		{[]string{"search", "coffee", "--retries=1"}, 2, []time.Duration{500 * time.Millisecond}},
		{[]string{"fetch", "https://example.com", "--retries", "5"}, 6, []time.Duration{500 * time.Millisecond, 1500 * time.Millisecond, 4500 * time.Millisecond, 10 * time.Second, 10 * time.Second}},
	} {
		var sent atomic.Int32
		got, waits := retried(t, http.DefaultClient, replying(t, &sent, busy), 0.5, c.list...)
		if got.status != exitUpstream || sent.Load() != c.sent || !slices.Equal(waits, c.waits) {
			t.Errorf("%v: exit %d, sent %d, waits %v\nstderr %q", c.list, got.status, sent.Load(), waits, got.errors)
		}
	}
	for list, said := range map[string]string{
		"search coffee --retries=-1":                   "error: --retries must be a nonnegative integer\n",
		"fetch https://example.com --retries two":      "error: --retries must be a nonnegative integer\n",
		"fetch https://example.com --retries 1.5":      "error: --retries must be a nonnegative integer\n",
		"request POST https://example.com --retries 1": "error: Unknown option '--retries'.",
		"sitemap status job-1 --retries 1":             "error: Unknown option '--retries'.",
	} {
		var sent atomic.Int32
		got, _ := retried(t, http.DefaultClient, replying(t, &sent, busy), 0.5, strings.Fields(list)...)
		if got.status != exitUsage || sent.Load() != 0 || !strings.HasPrefix(got.errors, said) {
			t.Errorf("string %s: exit %d, sent %d\nstderr %q", list, got.status, sent.Load(), got.errors)
		}
	}
}

// The retries stay within the request's time limit: a retry whose wait would
// end at or past it isn't made, and one that is made gets only what is left.
func TestRetriesStayWithinTheTimeLimit(t *testing.T) {
	for _, c := range []struct {
		timeout string
		reply   reply
		sent    int32
	}{
		{"1s", busy, 2},
		{"2s", busy, 2},
		{"3s", busy, 3},
		{"2s", reply{http.StatusTooManyRequests, "Retry-After: 2", `{"error":"Too many requests"}`}, 1},
		{"0", busy, 3},
	} {
		var sent atomic.Int32
		got, _ := retried(t, http.DefaultClient, replying(t, &sent, c.reply), 0.5, "search", "coffee", "--timeout", c.timeout)
		if sent.Load() != c.sent || got.status == 0 {
			t.Errorf("--timeout %s, %d: exit %d, sent %d, want %d\nstderr %q", c.timeout, c.reply.status, got.status, sent.Load(), c.sent, got.errors)
		}
	}

	// The first answer here takes 2s of the 3s, and the wait 0.375s, so the
	// retry has 0.625s: it stops then, at the request's limit, which the error
	// names, and not 3s later.
	var mu sync.Mutex
	clock := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	moveOn := func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(d)
	}
	var sent atomic.Int32
	base := api(t, func(w http.ResponseWriter, r *http.Request) {
		if sent.Add(1) == 1 {
			moveOn(2 * time.Second)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		stall(r)
	})
	var stderr bytes.Buffer
	started := time.Now()
	status := run([]string{"search", "coffee", "--timeout", "3s"}, runtime{
		env:    envOf(map[string]string{"STRING_API_KEY": "test-key", "STRING_API_BASE_URL": base, "HOME": t.TempDir()}),
		client: http.DefaultClient, stdin: strings.NewReader(""), stdout: io.Discard, stderr: &stderr,
		sleep: moveOn,
		now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return clock
		},
		random: func() float64 { return 0 },
	})
	if took := time.Since(started); status != exitTimeout || sent.Load() != 2 || took > 2*time.Second || !strings.Contains(stderr.String(), "took longer than 3s to answer") {
		t.Errorf("a retry with little time left: exit %d, sent %d, took %v\nstderr %q", status, sent.Load(), took, stderr.String())
	}
}

// Each wait is up to a quarter shorter or longer at random. -q leaves the
// retry lines out, and with --json the JSON error is still the last line.
func TestRetryWaitsAreSpreadAndCanBeQuiet(t *testing.T) {
	for draw, want := range map[float64][]time.Duration{
		0: {375 * time.Millisecond, 1125 * time.Millisecond},
		1: {625 * time.Millisecond, 1875 * time.Millisecond},
	} {
		var sent atomic.Int32
		got, waits := retried(t, http.DefaultClient, replying(t, &sent, busy), draw, "search", "coffee")
		if !slices.Equal(waits, want) || !strings.HasPrefix(got.errors, "retry 1 of 2 in "+briefWait(want[0])+" · ") {
			t.Errorf("draws of %v: waits %v, want %v\nstderr %q", draw, waits, want, got.errors)
		}
	}

	var sent atomic.Int32
	got, waits := retried(t, http.DefaultClient, replying(t, &sent, busy), 0.5, "search", "coffee", "-q")
	if sent.Load() != 3 || len(waits) != 2 || got.errors != "error: Unavailable (HTTP 503)\n" {
		t.Errorf("-q: sent %d, waits %v\nstderr %q", sent.Load(), waits, got.errors)
	}

	sent.Store(0)
	base := replying(t, &sent, busy)
	got, envelope := runWith(t, http.DefaultClient, map[string]string{"STRING_API_KEY": "test-key", "STRING_API_BASE_URL": base}, "search", "coffee", "--json")
	if sent.Load() != 3 || strings.Count(got.errors, "\n") != 3 || !strings.HasPrefix(got.errors, "retry 1 of 2 in ") || envelope["code"] != "upstream_error" || envelope["retryable"] != true {
		t.Errorf("--json: sent %d, envelope %v\nstderr %q", sent.Load(), envelope, got.errors)
	}
}
