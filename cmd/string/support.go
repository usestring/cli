package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	goruntime "runtime"
	"strings"
)

const supportUsage = "string support MESSAGE [--subject TEXT] [--email ADDRESS] [--name NAME], or string support - to read MESSAGE from stdin"

// supportCommand emails String support at once. With a key, the account that
// owns it asked, and replies go to the account's email. Without one, --email
// and --name say who asked, and replies go to --email, which String has not
// verified. The portal decides which, and says where the request went and
// where replies go. string sends the message, its subject, --email and
// --name, and its own version and system, so support knows what ran.
func supportCommand(list []string, rt runtime) error {
	parsed, err := parse(list, spec{options: []string{"subject", "email", "name"}})
	if err != nil {
		return usage(err)
	}
	if parsed.help {
		return write(rt.stdout, []byte(helpFor("support")))
	}
	if err := expectPositionals(parsed.positionals, 1, supportUsage); err != nil {
		return usage(err)
	}
	if _, ok := parsed.value("input"); ok {
		return usage(errors.New("--input does not apply to support"))
	}
	message := parsed.positionals[0]
	if message == "-" {
		data, err := io.ReadAll(rt.stdin)
		if err != nil {
			return err
		}
		message = string(data)
	}
	if strings.TrimSpace(message) == "" {
		return usage(errors.New("The message is empty. Usage: " + supportUsage))
	}
	// A blank --email or --name, as from a git config without one, says
	// nothing, so it isn't sent.
	email, _ := parsed.value("email")
	name, _ := parsed.value("name")
	email, name = strings.TrimSpace(email), strings.TrimSpace(name)
	asPerson := rt.suggested("support", "MESSAGE", "--email", "ADDRESS", "--name", "NAME")
	key, keyErr := apiKey(rt.env)
	switch {
	case keyErr != nil && email == "":
		return &failure{exit: exitAuth, code: "invalid_key", message: keyErr.Error(), nextStep: newKeyStep(rt.env) + ", or send it without a key: `" + asPerson + "`"}
	case key == "" && email == "":
		return &failure{
			exit:     exitAuth,
			code:     "key_or_email_required",
			message:  "string support needs a key or --email: support replies to the account that owns the key, or else to --email.",
			helpURL:  helpURL,
			nextStep: "send it as the person you work for, with their own email and name: `" + asPerson + "`, or run `" + rt.suggested("login") + "`",
		}
	}
	body := map[string]any{"message": message, "cli_version": version}
	if !rt.exec.doNotTrack {
		body["os"] = goruntime.GOOS + "/" + goruntime.GOARCH
	}
	if subject, ok := parsed.value("subject"); ok {
		body["subject"] = subject
	}
	if email != "" {
		body["email"] = email
	}
	if name != "" {
		body["name"] = name
	}
	// A key string can't use is one of the reasons to write to support, so
	// with --email the request goes without it, as from someone not signed in.
	portal := apiClient{rt: rt, base: portalURL + "/api/v1", key: key}
	data, err := portal.call(&operation{command: "support", method: "POST", path: "/support", body: body, changes: true})
	if err != nil {
		return supportRefusal(err, rt, email != "", asPerson)
	}
	var receipt struct {
		Sent       bool   `json:"sent"`
		To         string `json:"to"`
		ReplyTo    string `json:"reply_to"`
		Verified   *bool  `json:"verified"`
		KeyProblem string `json:"key_problem"`
	}
	if json.Unmarshal(data, &receipt) != nil || !receipt.Sent || receipt.To == "" || receipt.ReplyTo == "" {
		return &failure{exit: exitFailure, code: "unexpected_response", message: "The portal's answer did not say where the request went."}
	}
	if keyErr != nil && receipt.KeyProblem == "" {
		receipt.KeyProblem = "invalid_api_key"
		data = withMember(data, "key_problem", receipt.KeyProblem)
	}
	if rt.json {
		return write(rt.stdout, append(bytes.TrimSpace(data), '\n'))
	}
	said := fmt.Sprintf("Sent to String support (%s). Replies go to %s.\n", receipt.To, receipt.ReplyTo)
	// Without a key, the answer says the address isn't verified; one from
	// before that field existed came with a key, which is.
	if receipt.Verified != nil && !*receipt.Verified || receipt.Verified == nil && key == "" {
		said += "That address came from --email, and String has not verified it.\n"
	}
	switch receipt.KeyProblem {
	case "":
	case "key_expired":
		said += "The key has expired, so the request went without it; " + newKeyStep(rt.env) + ".\n"
	default:
		said += "The key was not valid, so the request went without it; " + newKeyStep(rt.env) + ".\n"
	}
	return write(rt.stdout, []byte(said))
}

// newKeyStep is how to replace a key String won't take. STRING_API_KEY wins
// over a key string login saves, so it comes first when it is set.
func newKeyStep(env func(string) (string, bool)) string {
	if key, _ := env("STRING_API_KEY"); key != "" {
		return "check STRING_API_KEY, or run `string login` to save a new key"
	}
	return "run `string login` to save a new key"
}

// supportRefusal adds to a refusal the way out that --email gives when it
// wasn't given: support can still reply to the person the agent works for
// when the key is refused or belongs to no person.
func supportRefusal(err error, rt runtime, emailed bool, asPerson string) error {
	var refused *failure
	if !errors.As(err, &refused) {
		return err
	}
	resend := "send it as the person you work for, with their own email and name: `" + asPerson + "`"
	switch {
	case refused.code == "trial_unclaimed":
		// A trial key belongs to no person yet, so a reply would reach nobody.
		claim := "ask the person you work for to claim this agent onto their String account with string trial claim --email ADDRESS, then string trial claim --poll"
		refused.nextStep = "ask the person you work for to claim this agent: `string trial claim --email ADDRESS`, then `string trial claim --poll`"
		refused.next = []nextCommand{{Type: stepTell, Why: claim}}
		if !emailed {
			refused.nextStep = resend + ", or " + refused.nextStep
			refused.next = append([]nextCommand{{Type: stepFix, Command: asPerson, Argv: shellWords(asPerson), Why: "send it with the email and name of the person you work for"}}, refused.next...)
		}
	case emailed:
	case refused.code == "no_account_email":
		refused.nextStep = resend
	case refused.status == http.StatusUnauthorized:
		refused.nextStep = newKeyStep(rt.env) + ", or " + resend
	}
	return err
}
