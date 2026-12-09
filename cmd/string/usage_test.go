package main

import (
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestUsagePrintsTheAPIsReportAndFailsWhenItCant(t *testing.T) {
	const report = `{"start":"2026-11-01T00:00:00Z","end":"2026-11-02T00:00:00Z","granularity":"day","total":{"spend":0},"days":[],"domains":[]}`
	code, body := http.StatusOK, report
	var calls []string
	baseURL := api(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery+" "+r.Header.Get("Authorization"))
		w.WriteHeader(code)
		io.WriteString(w, body)
	})

	got := invoke(t, []string{"usage", "--start", "2026-11-01T09:00:00+02:00", "--end", "2026-11-02", "--granularity", "hour", "--domain", "example.com"}, baseURL, "test-key")
	want := []string{"GET /v1/usage?domain=example.com&end=2026-11-02&granularity=hour&start=2026-11-01T09%3A00%3A00%2B02%3A00 Bearer test-key"}
	if got.status != 0 || got.output != report+"\n" || !reflect.DeepEqual(calls, want) {
		t.Errorf("got %+v, calls %v", got, calls)
	}

	if got := invoke(t, []string{"usage", "--end", "2026-11-02"}, baseURL, "test-key"); got.status != exitUsage || !strings.Contains(got.errors, "--start") || len(calls) != 1 {
		t.Errorf("no --start %+v, calls %v", got, calls)
	}

	code, body = http.StatusForbidden, `{"error":"This API key does not have the usage scope","code":"key_scope_missing"}`
	if got := invoke(t, []string{"usage", "--start", "2026-11-01"}, baseURL, "test-key"); got.status != exitAuth || got.output != "" || strings.Contains(got.errors, "test-key") {
		t.Errorf("no usage scope %+v", got)
	}
	code, body = http.StatusBadRequest, `{"error":"Validation error","message":"The window can span at most 31 days"}`
	if got := invoke(t, []string{"usage", "--start", "2026-01-01"}, baseURL, "test-key"); got.status != exitUsage || !strings.Contains(got.errors, "31 days") {
		t.Errorf("window too long %+v", got)
	}
	code, body = http.StatusOK, "<html>Sign in</html>"
	if got := invoke(t, []string{"usage", "--start", "2026-11-01"}, baseURL, "test-key"); got.status != exitFailure || got.output != "" || !strings.Contains(got.errors, "not a usage report") {
		t.Errorf("not JSON %+v", got)
	}

	keyless := invoke(t, []string{"usage", "--start", "2026-11-01", "--json"}, baseURL, "")
	if keyless.status != exitAuth || decode(t, keyless.errors).(map[string]any)["error"].(map[string]any)["code"] != "key_required" || len(calls) != 4 {
		t.Errorf("keyless %+v, calls %v", keyless, calls)
	}
}
