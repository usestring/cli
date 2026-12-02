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
	"time"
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
	if op.command == "sitemap" {
		return crawlCost(op)
	}
	p := c.priceList()
	each := p.searchPage
	if jsTruthy(field(op.body, "aiOverview")) {
		each *= 2
	}
	switch {
	case op.command == "search" && c.key == "":
		return keylessCost(c.rt, p, 5, each)
	case op.command == "search":
		return "up to " + dollars(each) + " a page of about ten results, at Starter rates" + p.source() + "; less on higher plans"
	case c.key == "":
		credits := 1
		if jsTruthy(field(op.body, "executeJS")) {
			credits = 5
		}
		return keylessCost(c.rt, p, credits, p.fetch)
	}
	cost := "up to " + dollars(p.fetch) + " for the fetch, at Starter rates" + p.source() + "; it depends on how String fetches the page, and is less on higher plans"
	if field(op.body, "jsonSchema") != nil {
		cost += ", and jsonSchema adds a fee that grows with the page and the schema"
	}
	return cost
}

// keylessCost is what a keyless call that counts credits costs: nothing, out
// of the day's allowance, with what this machine's last keyless call today
// said was left of it. Where that can't pay for the call, String asks for a
// payment instead, of at most most dollars, which string can't make yet.
func keylessCost(rt runtime, p prices, credits int, most float64) string {
	said := fmt.Sprintf("nothing, keyless: 1 of the %d requests and %d of the %d credits an IP address has a day", p.keylessRequests, credits, p.keylessCredits)
	state, now := lastKeyless(rt.env), rt.clock()
	left := state.leftToday(now)
	switch {
	case left == "":
		return said
	case state.lacks(now, credits):
		return fmt.Sprintf("more than today's keyless allowance has left: %s were left after this machine's last keyless call, at %s. String would then ask for up to %s for the call, paid per call, which string can't do yet; string login gets a key", left, clockTime(state.At, now), dollars(most))
	}
	return fmt.Sprintf("%s; %s were left after this machine's last keyless call, at %s", said, left, clockTime(state.At, now))
}

// prices are what a dry run quotes: the most a fetch costs, in a browser on
// a premium proxy, and what a page of search results costs, at the Starter
// rates that a call without a plan or a key pays, and the keyless allowance
// an address has a day. They come from String's price list, or from this
// release when the list doesn't answer, which carried says.
type prices struct {
	fetch, searchPage float64
	keylessRequests   int
	keylessCredits    int
	carried           bool
}

// releasePrices are the prices on String's pricing page when this release
// was made: https://docs.usestring.ai/get-started/pricing
var releasePrices = prices{fetch: mostAFetchCosts, searchPage: mostASearchPageCosts, keylessRequests: 50, keylessCredits: 100, carried: true}

// priceListLimit is how long a dry run waits for the price list before it
// quotes this release's prices.
const priceListLimit = 5 * time.Second

// priceList reads String's price list, which is public, so it goes without a
// key. Anything it can't read leaves this release's prices.
func (c apiClient) priceList() prices {
	public := c
	public.key = ""
	public.rt.usualLimit = priceListLimit
	data, err := public.call(&operation{method: "GET", path: "/pricing"})
	var list struct {
		Free struct {
			Per1kUsd *struct {
				BrowserPremium float64 `json:"browserPremium"`
				Search         float64 `json:"search"`
			} `json:"per1kUsd"`
			Keyless *struct {
				Requests int `json:"requestsPerDayPerAddress"`
				Credits  int `json:"creditsPerDayPerAddress"`
			} `json:"keyless"`
		} `json:"free"`
	}
	if err != nil || json.Unmarshal(data, &list) != nil || list.Free.Per1kUsd == nil || list.Free.Per1kUsd.BrowserPremium <= 0 || list.Free.Per1kUsd.Search <= 0 {
		return releasePrices
	}
	read := prices{fetch: list.Free.Per1kUsd.BrowserPremium / 1000, searchPage: list.Free.Per1kUsd.Search / 1000, keylessRequests: releasePrices.keylessRequests, keylessCredits: releasePrices.keylessCredits}
	if allowance := list.Free.Keyless; allowance != nil && allowance.Requests > 0 && allowance.Credits > 0 {
		read.keylessRequests, read.keylessCredits = allowance.Requests, allowance.Credits
	}
	return read
}

// source says where the prices come from, when they are this release's.
func (p prices) source() string {
	if p.carried {
		return " as this release has them, since String's price list didn't answer"
	}
	return ""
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
