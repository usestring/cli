package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
)

// paymentOffer is what a 402 offers a caller without a key: the most one
// call can cost, as the API's next_actions say, and each way String takes the
// payment, from the PAYMENT-REQUIRED header (x402) and from WWW-Authenticate:
// Payment (MPP). string can't pay yet, so it only reports them, for an agent
// that can pay some other way or for the person it asks.
type paymentOffer struct {
	MaxUSD string       `json:"max_usd,omitempty"`
	Offers []paymentWay `json:"offers"`
}

// paymentWay is one way to pay, in one shape for both protocols. Scheme is
// x402's, such as upto; Method and Intent are MPP's, such as tempo and charge.
// Amount is as the offer gives it: x402's in the asset's smallest unit, MPP's
// in units of the currency, which Asset names for both. PayTo is the address
// that would be paid.
type paymentWay struct {
	Protocol string `json:"protocol"`
	Scheme   string `json:"scheme,omitempty"`
	Method   string `json:"method,omitempty"`
	Intent   string `json:"intent,omitempty"`
	Network  string `json:"network,omitempty"`
	Asset    string `json:"asset,omitempty"`
	Amount   string `json:"amount,omitempty"`
	PayTo    string `json:"pay_to,omitempty"`
	Expires  string `json:"expires,omitempty"`
}

// paymentOffered reads what a 402 offers, or nil when it offers no payment,
// as from a server without pay-per-call.
func paymentOffered(header http.Header, actions json.RawMessage) *paymentOffer {
	offer := &paymentOffer{Offers: x402Offers(header.Get("PAYMENT-REQUIRED"))}
	for _, challenge := range header.Values("WWW-Authenticate") {
		if way, ok := mppOffer(challenge); ok {
			offer.Offers = append(offer.Offers, way)
		}
	}
	var steps []struct {
		Type     string `json:"type"`
		MaxPrice string `json:"max_price_usd"`
	}
	_ = json.Unmarshal(actions, &steps)
	for _, step := range steps {
		if step.Type == "payment" && step.MaxPrice != "" {
			offer.MaxUSD = step.MaxPrice
			break
		}
	}
	if offer.MaxUSD == "" && len(offer.Offers) == 0 {
		return nil
	}
	return offer
}

// x402Offers reads the options in an x402 PAYMENT-REQUIRED header, which is
// a PaymentRequired object in base64.
func x402Offers(header string) []paymentWay {
	data, ok := unbase64(header)
	var required struct {
		Accepts []struct {
			Scheme  string `json:"scheme"`
			Network string `json:"network"`
			Amount  string `json:"amount"`
			Asset   string `json:"asset"`
			PayTo   string `json:"payTo"`
		} `json:"accepts"`
	}
	if !ok || json.Unmarshal(data, &required) != nil {
		return []paymentWay{}
	}
	ways := make([]paymentWay, 0, len(required.Accepts))
	for _, a := range required.Accepts {
		ways = append(ways, paymentWay{Protocol: "x402", Scheme: a.Scheme, Network: a.Network, Asset: a.Asset, Amount: a.Amount, PayTo: a.PayTo})
	}
	return ways
}

// mppOffer reads a WWW-Authenticate challenge of the Payment scheme, whose
// request parameter holds the charge as JSON in base64url.
func mppOffer(challenge string) (paymentWay, bool) {
	scheme, params, _ := strings.Cut(strings.TrimSpace(challenge), " ")
	if !strings.EqualFold(scheme, "Payment") {
		return paymentWay{}, false
	}
	values := authParams(params)
	way := paymentWay{Protocol: "mpp", Method: values["method"], Intent: values["intent"], Expires: values["expires"]}
	var request struct {
		Amount    string `json:"amount"`
		Currency  string `json:"currency"`
		Recipient string `json:"recipient"`
	}
	if data, ok := unbase64(values["request"]); ok && json.Unmarshal(data, &request) == nil {
		way.Amount, way.Asset, way.PayTo = request.Amount, request.Currency, request.Recipient
	}
	return way, true
}

// unbase64 decodes base64 in either alphabet, padded or not.
func unbase64(text string) ([]byte, bool) {
	text = strings.TrimRight(strings.TrimSpace(text), "=")
	for _, encoding := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		if data, err := encoding.DecodeString(text); err == nil {
			return data, true
		}
	}
	return nil, false
}

// authParams reads the parameters of a WWW-Authenticate challenge: name=value
// pairs split by commas, each value bare or a quoted string in which a
// backslash escapes the character after it. Names are lowercased.
func authParams(params string) map[string]string {
	values := map[string]string{}
	for {
		name, rest, ok := strings.Cut(strings.TrimLeft(params, " \t,"), "=")
		if !ok {
			return values
		}
		rest = strings.TrimLeft(rest, " \t")
		var value strings.Builder
		if strings.HasPrefix(rest, `"`) {
			i := 1
			for ; i < len(rest) && rest[i] != '"'; i++ {
				if rest[i] == '\\' && i+1 < len(rest) {
					i++
				}
				value.WriteByte(rest[i])
			}
			params = rest[min(i+1, len(rest)):]
		} else {
			bare, after, _ := strings.Cut(rest, ",")
			value.WriteString(strings.TrimSpace(bare))
			params = after
		}
		values[strings.ToLower(strings.TrimSpace(name))] = value.String()
	}
}

// ways names each way a 402 offers, as a line of text says them.
func (o *paymentOffer) ways() string {
	var named []string
	for _, way := range o.Offers {
		switch way.Protocol {
		case "x402":
			name := "x402 " + way.Scheme
			if way.Network != "" {
				name += " on " + way.Network
			}
			named = append(named, strings.TrimSpace(name))
		case "mpp":
			named = append(named, strings.TrimSpace("MPP "+way.Method+" "+way.Intent))
		}
	}
	return joinAnd(named)
}
