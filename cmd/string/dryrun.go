package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

// The most one call with a key costs, in USD: the Starter rates on String's
// pricing page, the highest of its plans, for a fetch in a browser on a
// premium proxy and for a page of search results, which --aiOverview
// doubles. They change only with that page:
// https://docs.usestring.ai/get-started/pricing
const (
	mostAFetchCosts      = 0.0048
	mostASearchPageCosts = 0.0012
)

// dollars writes an amount in USD as money is written, $0.0048, $2.50 or
// $5, rounded to a millionth so that float arithmetic leaves no tail.
func dollars(usd float64) string {
	amount := strconv.FormatFloat(math.Round(usd*1e6)/1e6, 'f', -1, 64)
	if dot := strings.IndexByte(amount, '.'); dot >= 0 && len(amount)-dot == 2 {
		amount += "0"
	}
	return "$" + amount
}

// dryRun is what --dry-run prints: the request string would send, with the
// key cut to its first characters as whoami shows it, and what it would cost.
// Request is nil when nothing would be sent.
type dryRun struct {
	Request *shownRequest `json:"request"`
	Cost    string        `json:"cost"`
}

type shownRequest struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    json.RawMessage   `json:"body,omitempty"`
}

// rehearse prints what op would send and cost, and sends nothing. The
// request is built as call builds it, headers and all.
func (c apiClient) rehearse(op *operation, cost string) error {
	shown := dryRun{Cost: cost}
	if op.maxTokens > 0 && op.offset > 0 {
		if _, ok := readCopy(c.rt, op.body); ok {
			shown.Cost = "nothing, from the local copy of the page the first part saved"
			return c.rt.printDryRun(shown)
		}
	}
	body, err := encodeBody(op)
	if err != nil {
		return err
	}
	request, err := c.newRequest(context.Background(), op, body)
	if err != nil {
		return err
	}
	c.rt.attribute(request)
	shown.Request = &shownRequest{Method: request.Method, URL: request.URL.String(), Headers: map[string]string{}, Body: body}
	for name := range request.Header {
		value := request.Header.Get(name)
		if name == "Authorization" {
			value = "Bearer " + keyPrefix(c.key)
		}
		shown.Request.Headers[name] = value
	}
	return c.rt.printDryRun(shown)
}

// printDryRun writes shown to stdout: with --json as one {"dry_run":{...}}
// object, and otherwise as an HTTP client's .http file has a request, after
// comment lines that say it wasn't sent and what it would cost.
func (rt runtime) printDryRun(shown dryRun) error {
	out := rt.stdout
	if rt.fields != nil {
		// --fields picks fields of the answer, and a dry run gets none.
		out = rt.fields.out
	}
	if rt.json {
		return write(out, append(plainJSON(map[string]dryRun{"dry_run": shown}), '\n'))
	}
	var text strings.Builder
	fmt.Fprintf(&text, "# A dry run: string sent nothing.\n# Cost: %s.\n", shown.Cost)
	if r := shown.Request; r != nil {
		fmt.Fprintf(&text, "%s %s\n", r.Method, r.URL)
		for _, name := range slices.Sorted(maps.Keys(r.Headers)) {
			fmt.Fprintf(&text, "%s: %s\n", name, r.Headers[name])
		}
		if len(r.Body) > 0 {
			fmt.Fprintf(&text, "\n%s\n", r.Body)
		}
	}
	return write(out, []byte(text.String()))
}

// cost says what op would cost. It is an estimate: what String charges for a
// fetch depends on how it fetches the page, and a crawl costs its quote.
func (c apiClient) cost(op *operation) string {
	switch {
	case op.command == "sitemap":
		return crawlCost(op)
	case op.command == "search" && c.key == "":
		return keylessCost(c.rt, 5)
	case op.command == "search":
		each := mostASearchPageCosts
		if jsTruthy(field(op.body, "aiOverview")) {
			each *= 2
		}
		return "up to " + dollars(each) + " a page of about ten results, at Starter rates; less on higher plans"
	case c.key == "":
		credits := 1
		if jsTruthy(field(op.body, "executeJS")) {
			credits = 5
		}
		return keylessCost(c.rt, credits)
	}
	cost := "up to " + dollars(mostAFetchCosts) + " for the fetch, at Starter rates; it depends on how String fetches the page, and is less on higher plans"
	if field(op.body, "jsonSchema") != nil {
		cost += ", and jsonSchema adds a fee that grows with the page and the schema"
	}
	return cost
}

// keylessCost is what a keyless call that counts credits costs: nothing, out
// of the day's allowance, with what this machine's last keyless call today
// said was left of it.
func keylessCost(rt runtime, credits int) string {
	said := fmt.Sprintf("nothing, keyless: 1 of the 50 requests and %d of the 100 credits an IP address has a day", credits)
	state, now := lastKeyless(rt.env), rt.clock()
	if left := state.leftToday(now); left != "" {
		return fmt.Sprintf("%s; %s were left after this machine's last keyless call, at %s", said, left, clockTime(state.At, now))
	}
	return said
}

// crawlCost says how a crawl is quoted: maxPages pages, 10 unless it says,
// and one more with useSitemap, at String's rate per page. The crawl never
// costs more than budgetUsd, which is the quote unless it says.
func crawlCost(op *operation) string {
	pages, of := int64(10), "the default maxPages"
	switch n := field(op.body, "maxPages").(type) {
	case int64:
		pages, of = n, "maxPages"
	case float64:
		pages, of = int64(n), "maxPages"
	}
	if jsTruthy(field(op.body, "useSitemap")) {
		pages, of = pages+1, of+", plus 1 for useSitemap"
	}
	quote := fmt.Sprintf("the quote for %d pages (%s) at String's rate per page", pages, of)
	if !op.approve {
		return "nothing to submit, which gets " + quote + "; nothing is crawled or charged until the quote is approved"
	}
	limit := "the quote"
	if budget, ok := field(op.body, "budgetUsd").(float64); ok {
		limit = "budgetUsd, " + dollars(budget)
	}
	return quote + ", which --approve accepts at once; the crawl never costs more than " + limit
}
