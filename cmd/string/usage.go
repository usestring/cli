package main

import (
	"encoding/json"
	"errors"
	"net/url"
)

const usageUsage = "string usage --start DATE [--end DATE] [--granularity day|hour] [--domain DOMAIN]"

// usageCommand prints GET /usage as the API sends it: the organization's
// fetches, searches, browser sessions and spend over a window, in total and
// for every day or hour. The API checks the window, so a bad date fails with
// its message rather than one of ours.
func usageCommand(list []string, rt runtime) error {
	parsed, err := parse(list, spec{options: []string{"start", "end", "granularity", "domain"}})
	if err != nil {
		return usage(err)
	}
	if parsed.help {
		return write(rt.stdout, []byte(helpFor("usage")))
	}
	if err := expectPositionals(parsed.positionals, 0, usageUsage); err != nil {
		return usage(err)
	}
	if _, ok := parsed.value("input"); ok {
		return usage(errors.New("--input does not apply to usage"))
	}
	query := url.Values{}
	for _, name := range []string{"start", "end", "granularity", "domain"} {
		if value, ok := parsed.value(name); ok {
			query.Set(name, value)
		}
	}
	if !query.Has("start") {
		return usage(errors.New("string usage needs --start, such as --start 2026-11-01. Usage: " + usageUsage))
	}
	key, err := apiKey(rt.env)
	if err != nil {
		return &failure{exit: exitAuth, code: "invalid_key", message: err.Error()}
	}
	if key == "" {
		return &failure{exit: exitAuth, code: "key_required", message: "string usage needs a key.", helpURL: helpURL, nextStep: needsKey}
	}
	base, err := apiBaseURL(rt.env)
	if err != nil {
		return usage(err)
	}
	caller := apiClient{rt: rt, base: base, key: key}
	op := &operation{method: "GET", path: "/usage?" + query.Encode()}
	data, err := caller.call(op)
	if err != nil {
		return err
	}
	if json.Unmarshal(data, &usageReport{}) != nil {
		return &failure{exit: exitFailure, code: "unexpected_response", message: "The API's answer was not a usage report."}
	}
	return caller.emit(op, data)
}

// usageReport is enough of GET /usage's answer to tell it from a page that is not one.
type usageReport struct {
	Start       string `json:"start"`
	End         string `json:"end"`
	Granularity string `json:"granularity"`
}
