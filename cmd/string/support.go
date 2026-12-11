package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	goruntime "runtime"
	"strings"
)

const supportUsage = "string support MESSAGE [--subject TEXT], or string support - to read MESSAGE from stdin"

// supportCommand emails String support for the account that owns the key in
// use, at once. The portal fixes where it goes and where replies go, the
// account's email, and says both; string sends only the message, its subject,
// and its own version and system, so support knows what ran.
func supportCommand(list []string, rt runtime) error {
	parsed, err := parse(list, spec{options: []string{"subject"}})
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
	key, err := apiKey(rt.env)
	if err != nil {
		return &failure{exit: exitAuth, code: "invalid_key", message: err.Error()}
	}
	if key == "" {
		return &failure{exit: exitAuth, code: "key_required", message: "string support needs a key: support answers the account that owns it.", helpURL: helpURL, nextStep: needsKey}
	}
	body := map[string]any{"message": message, "cli_version": version}
	if !rt.exec.doNotTrack {
		body["os"] = goruntime.GOOS + "/" + goruntime.GOARCH
	}
	if subject, ok := parsed.value("subject"); ok {
		body["subject"] = subject
	}
	portal := apiClient{rt: rt, base: portalURL + "/api/v1", key: key}
	data, err := portal.call(&operation{command: "support", method: "POST", path: "/support", body: body, changes: true})
	var refused *failure
	if errors.As(err, &refused) && refused.code == "trial_unclaimed" {
		// A trial key belongs to no person yet, so a reply would reach nobody.
		refused.nextStep = "ask the person you work for to claim this agent: `string trial claim --email ADDRESS`, then `string trial claim --poll`"
		refused.next = []nextCommand{{Type: stepTell, Why: "ask the person you work for to claim this agent onto their String account with string trial claim --email ADDRESS, then string trial claim --poll"}}
	}
	if err != nil {
		return err
	}
	var receipt struct {
		Sent    bool   `json:"sent"`
		To      string `json:"to"`
		ReplyTo string `json:"reply_to"`
	}
	if json.Unmarshal(data, &receipt) != nil || !receipt.Sent || receipt.To == "" || receipt.ReplyTo == "" {
		return &failure{exit: exitFailure, code: "unexpected_response", message: "The portal's answer did not say where the request went."}
	}
	if rt.json {
		return write(rt.stdout, append(bytes.TrimSpace(data), '\n'))
	}
	return write(rt.stdout, fmt.Appendf(nil, "Sent to String support at %s.\nReplies go to %s.\n", receipt.To, receipt.ReplyTo))
}
