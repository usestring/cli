package main

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// x402Required is the PAYMENT-REQUIRED header of a 402 to a caller without a
// key: an upto payment of at most 4800 of USDC's smallest unit on Base.
var x402Required = base64.StdEncoding.EncodeToString([]byte(`{"x402Version":2,"error":"Payment required","resource":{"url":"https://request.usestring.ai/v1/fetch","mimeType":"application/json"},"accepts":[{"scheme":"upto","network":"eip155:8453","amount":"4800","asset":"0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913","payTo":"0x1111111111111111111111111111111111111111","maxTimeoutSeconds":300,"extra":{"name":"USD Coin","version":"2"}}]}`))

// mppRequest is the charge in the 402's MPP challenge, in base64url without
// padding.
var mppRequest = base64.RawURLEncoding.EncodeToString([]byte(`{"amount":"0.00025","currency":"0x20c0000000000000000000000000000000000000","recipient":"0x2222222222222222222222222222222222222222"}`))

// mppChallenge is the WWW-Authenticate challenge of the same 402.
var mppChallenge = `Payment id="ch_7", realm="request.usestring.ai", method="tempo", intent="charge", request="` + mppRequest + `", expires="2026-12-02T23:05:00Z"`

// paymentRequired is the body of the 402, as String sends it.
const paymentRequired = `{"error":"Payment required","signupUrl":"https://portal.usestring.ai/signup","code":"payment_required","message":"POST /fetch without an API key costs up to $0.0048 per call, paid with x402 or mpp. Or sign up free for an API key: https://portal.usestring.ai/signup.","retryable":false,"next_actions":[{"type":"payment","protocols":["x402","mpp"],"max_price_usd":"0.0048","instruction":"To pay per call, retry with PAYMENT-SIGNATURE for one of the options in PAYMENT-REQUIRED, or retry with Authorization: Payment for the charge in WWW-Authenticate."},{"type":"login","command":"string login","docs_url":"https://usestring.ai/auth.md"},{"type":"signup","url":"https://portal.usestring.ai/signup"},{"type":"tell_user","text":"String Web Access needs a per-call payment or an API key for this request."}]}`

// The two ways the 402 offers, as the --json error gives them.
const (
	x402Way = `{"protocol":"x402","scheme":"upto","network":"eip155:8453","asset":"0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913","amount":"4800","pay_to":"0x1111111111111111111111111111111111111111"}`
	mppWay  = `{"protocol":"mpp","method":"tempo","intent":"charge","asset":"0x20c0000000000000000000000000000000000000","amount":"0.00025","pay_to":"0x2222222222222222222222222222222222222222","expires":"2026-12-02T23:05:00Z"}`
)

// Without a key, a 402 is String's offer to take a payment for the call. The
// error says what it offers and that string can't pay yet, and the next step
// is a key.
func TestA402WithoutAKeySaysWhatStringOffersAndThatStringCantPayYet(t *testing.T) {
	baseURL := api(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("PAYMENT-REQUIRED", x402Required)
		w.Header().Add("WWW-Authenticate", `Bearer realm="request.usestring.ai"`)
		w.Header().Add("WWW-Authenticate", mppChallenge)
		w.WriteHeader(http.StatusPaymentRequired)
		io.WriteString(w, paymentRequired)
	})

	text := invoke(t, []string{"fetch", "https://example.com"}, baseURL, "")
	asJSON := invoke(t, []string{"fetch", "https://example.com", "--errors", "json"}, baseURL, "")

	wantText := "error: POST /fetch without an API key costs up to $0.0048 per call, paid with x402 or mpp. Or sign up free for an API key: https://portal.usestring.ai/signup. (HTTP 402)\n" +
		"  Offered: x402 upto on eip155:8453 and MPP tempo charge. string can't pay per call yet.\n" +
		"\nnext: run `string login` or set STRING_API_KEY\n"
	if text.status != exitPayment || text.errors != wantText || text.output != "" {
		t.Errorf("exit %d, stdout %q, stderr:\n%s\nwant:\n%s", text.status, text.output, text.errors, wantText)
	}
	payment := `"payment":{"max_usd":"0.0048","offers":[` + x402Way + `,` + mppWay + `]}`
	next := `"next_commands":[{"type":"login","command":"string login","argv":["string","login"]},{"type":"env","why":"set STRING_API_KEY to an API key from https://portal.usestring.ai/api-keys"}]`
	envelope, _ := decode(t, asJSON.errors).(map[string]any)["error"].(map[string]any)
	if asJSON.status != exitPayment || envelope["code"] != "payment_required" || envelope["reason"] != "payment_offered" || !strings.Contains(asJSON.errors, payment) || !strings.Contains(asJSON.errors, next) {
		t.Errorf("exit %d and the error\n%s\nwant code payment_required, reason payment_offered,\n%s\nand\n%s", asJSON.status, asJSON.errors, payment, next)
	}
}

// With a key, a 402 is the account out of credit, whatever else it carries:
// a key always wins over paying per call.
func TestA402WithAKeyIsTheAccountOutOfCredit(t *testing.T) {
	baseURL := api(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("PAYMENT-REQUIRED", x402Required)
		w.WriteHeader(http.StatusPaymentRequired)
		io.WriteString(w, `{"error":"Out of credit","code":"payment_required","message":"Your organization is out of credit.","next_actions":[{"type":"billing","action":"top_up","url":"https://portal.usestring.ai/billing"}]}`)
	})

	got := invoke(t, []string{"fetch", "https://example.com", "--errors", "json"}, baseURL, "test-key")

	envelope, _ := decode(t, got.errors).(map[string]any)["error"].(map[string]any)
	if _, paid := envelope["payment"]; got.status != exitPayment || envelope["reason"] != "out_of_credit" || paid || envelope["next_step"] != "add credit at https://portal.usestring.ai/billing" {
		t.Errorf("exit %d and the error %s", got.status, got.errors)
	}
}

// A 402 that offers no payment, as from a server without pay-per-call, says
// no reason it doesn't know.
func TestA402ThatOffersNoPaymentHasNoReason(t *testing.T) {
	baseURL := api(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		io.WriteString(w, `{"error":"Payment required"}`)
	})

	got := invoke(t, []string{"fetch", "https://example.com", "--errors", "json"}, baseURL, "")

	envelope, _ := decode(t, got.errors).(map[string]any)["error"].(map[string]any)
	_, reason := envelope["reason"]
	if _, paid := envelope["payment"]; got.status != exitPayment || reason || paid {
		t.Errorf("exit %d and the error %s", got.status, got.errors)
	}
}

func TestPaymentOffersAreReadWhateverTheirEncoding(t *testing.T) {
	maxPrice := json.RawMessage(`[{"type":"login","command":"string login"},{"type":"payment","max_price_usd":"0.0024"}]`)
	x402 := paymentWay{Protocol: "x402", Scheme: "upto", Network: "eip155:8453", Asset: "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913", Amount: "4800", PayTo: "0x1111111111111111111111111111111111111111"}
	mpp := paymentWay{Protocol: "mpp", Method: "tempo", Intent: "charge", Asset: "0x20c0000000000000000000000000000000000000", Amount: "0.00025", PayTo: "0x2222222222222222222222222222222222222222"}
	unpadded := strings.TrimRight(x402Required, "=")
	// urlLetters is a charge whose base64url has an _, which standard base64
	// writes as /.
	urlLetters := base64.RawURLEncoding.EncodeToString([]byte(`{"amount":"0.00025","currency":"0x20c0000000000000000000000000000000000000","recipient":"0x2222222222222222222222222222222222222222","externalId":"fetch?1"}`))
	if !strings.ContainsAny(urlLetters, "-_") {
		t.Fatalf("the charge %s has no letter only base64url has", urlLetters)
	}
	for _, c := range []struct {
		about       string
		x402        string
		challenges  []string
		actions     json.RawMessage
		want        *paymentOffer
		wantMissing bool
	}{
		{about: "nothing offered", wantMissing: true},
		{about: "only the price in next_actions", actions: maxPrice, want: &paymentOffer{MaxUSD: "0.0024", Offers: []paymentWay{}}},
		{about: "x402 in padded base64", x402: x402Required, want: &paymentOffer{Offers: []paymentWay{x402}}},
		{about: "x402 without padding", x402: unpadded, want: &paymentOffer{Offers: []paymentWay{x402}}},
		{about: "x402 that isn't base64", x402: "%%%", actions: maxPrice, want: &paymentOffer{MaxUSD: "0.0024", Offers: []paymentWay{}}},
		{about: "MPP with quoted values", challenges: []string{`Payment method="tempo", intent="charge", request="` + mppRequest + `"`}, want: &paymentOffer{Offers: []paymentWay{mpp}}},
		{about: "MPP whose charge has a letter only base64url has", challenges: []string{`Payment method="tempo", intent="charge", request="` + urlLetters + `"`}, want: &paymentOffer{Offers: []paymentWay{mpp}}},
		{about: "MPP with bare values and other spellings", challenges: []string{`payment Method=tempo,intent=charge , REQUEST=` + mppRequest + `=`}, want: &paymentOffer{Offers: []paymentWay{mpp}}},
		{about: "a quoted value with an escaped quote and a comma", challenges: []string{`Payment id="a\"b,c", method="tempo", intent="charge", request="` + mppRequest + `"`}, want: &paymentOffer{Offers: []paymentWay{mpp}}},
		{about: "a challenge of another scheme", challenges: []string{`Bearer realm="request.usestring.ai", method="tempo"`}, wantMissing: true},
		{about: "MPP whose request can't be read", challenges: []string{`Payment method="tempo", intent="charge", request="!!"`}, want: &paymentOffer{Offers: []paymentWay{{Protocol: "mpp", Method: "tempo", Intent: "charge"}}}},
	} {
		header := http.Header{}
		if c.x402 != "" {
			header.Set("PAYMENT-REQUIRED", c.x402)
		}
		for _, challenge := range c.challenges {
			header.Add("WWW-Authenticate", challenge)
		}

		got := paymentOffered(header, c.actions)

		if c.wantMissing && got != nil || !c.wantMissing && !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: read %+v, want %+v", c.about, got, c.want)
		}
	}
}
