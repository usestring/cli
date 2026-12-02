package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// integrationSite is one site's entry in the catalog or its manifest. Only
// the manifest carries each action's input schema and examples.
type integrationSite struct {
	Name        string              `json:"name"`
	Title       string              `json:"title"`
	Description string              `json:"description"`
	Version     string              `json:"version"`
	Actions     []integrationAction `json:"actions"`
}

// integrationAction is one of a site's actions.
type integrationAction struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Input       inputSchema `json:"input"`
	Examples    []struct {
		Input map[string]any `json:"input"`
	} `json:"examples"`
	// Requests and Billing are what a run costs, as the action lists it.
	Requests requestBand   `json:"requests"`
	Billing  actionBilling `json:"billing"`
}

// inputSchema is an action's input, a JSON Schema object.
type inputSchema struct {
	Properties map[string]schemaProperty `json:"properties"`
	Required   []string                  `json:"required"`
	// AdditionalProperties is false when the action takes no input but its
	// properties.
	AdditionalProperties json.RawMessage `json:"additionalProperties"`
}

type schemaProperty struct {
	Type        json.RawMessage `json:"type"`
	Description string          `json:"description"`
	Enum        []any           `json:"enum"`
	Items       *schemaProperty `json:"items"`
	// The bounds on a value, which --dry-run checks.
	Minimum   *float64 `json:"minimum"`
	Maximum   *float64 `json:"maximum"`
	MinLength *int     `json:"minLength"`
	MaxLength *int     `json:"maxLength"`
	MinItems  *int     `json:"minItems"`
	MaxItems  *int     `json:"maxItems"`
}

// requestBand is how many requests one unit of an action's work makes: each
// entry of its items, each batch of up to size of them, each page of results
// asked for, or the run itself, and at most setup more once.
type requestBand struct {
	Min   int    `json:"min"`
	Max   int    `json:"max"`
	Per   string `json:"per"`
	Size  int    `json:"size"`
	Setup int    `json:"setup"`
}

// actionBilling is how a run is charged: passthrough bills each request it
// makes at its own rate, perCall and perRow a price in USD for the run or
// each row, multiplier the requests' cost times factor, and free nothing.
type actionBilling struct {
	Mode   string  `json:"mode"`
	USD    float64 `json:"usd"`
	Factor float64 `json:"factor"`
}

// types are the property's JSON Schema types: one, or a list such as
// ["null", "integer"].
func (p schemaProperty) types() []string {
	var one string
	if json.Unmarshal(p.Type, &one) == nil {
		return []string{one}
	}
	var many []string
	_ = json.Unmarshal(p.Type, &many)
	return many
}

// typeName is the property's JSON Schema type, reading a nullable
// ["null", "integer"] as integer.
func (p schemaProperty) typeName() string {
	types := p.types()
	if len(types) == 1 {
		return types[0]
	}
	for _, name := range types {
		if name != "null" {
			return name
		}
	}
	return ""
}

func (p schemaProperty) kind() kind {
	switch p.typeName() {
	case "string":
		return text
	case "integer":
		return integer
	case "number":
		return number
	case "boolean":
		return boolean
	case "array":
		if p.Items != nil {
			switch p.Items.typeName() {
			case "string":
				return textList
			case "integer":
				return integerList
			case "number":
				return numberList
			}
		}
		return object
	case "object":
		return object
	}
	return textOrObject
}

// hint is the value a flag takes, for the help.
func (p schemaProperty) hint() string {
	if len(p.Enum) > 0 {
		values := make([]string, len(p.Enum))
		for i, value := range p.Enum {
			values[i] = fmt.Sprint(value)
		}
		return " " + strings.Join(values, "|")
	}
	switch p.kind() {
	case boolean:
		return ""
	case integer, number:
		return " N"
	case textList:
		return " TEXT (repeatable)"
	case integerList, numberList:
		return " N (repeatable)"
	case object:
		return " JSON"
	}
	return " TEXT"
}

// problems are what the API would refuse in input, as the action's schema
// says: an input it needs that is missing, one it doesn't take, and each
// value of the wrong type, or out of its bounds. Each names the flag that
// sets the input.
func (s inputSchema) problems(input map[string]any) []string {
	var found []string
	for _, name := range s.Required {
		if _, ok := input[name]; !ok {
			found = append(found, "--"+name+" is required")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(input)) {
		property, known := s.Properties[name]
		switch {
		case known:
			found = append(found, property.problems("--"+name, decoded(input[name]))...)
		case string(s.AdditionalProperties) == "false":
			found = append(found, name+" is not one of its inputs")
		}
	}
	// One list's items can each have the same problem.
	var once []string
	for _, problem := range found {
		if !slices.Contains(once, problem) {
			once = append(once, problem)
		}
	}
	return once
}

// decoded is value as JSON decodes it: a number is a float64, and a list
// a []any.
func decoded(value any) any {
	var plain any
	encoded, _ := json.Marshal(value)
	_ = json.Unmarshal(encoded, &plain)
	return plain
}

// problems are what the property's schema refuses in value, said of the
// flag name.
func (p schemaProperty) problems(name string, value any) []string {
	if !p.fits(value) {
		return []string{name + " takes " + p.what()}
	}
	var found []string
	if len(p.Enum) > 0 && !slices.ContainsFunc(p.Enum, func(allowed any) bool { return reflect.DeepEqual(allowed, value) }) {
		found = append(found, fmt.Sprintf("%s takes%s, not %s", name, p.hint(), plainJSON(value)))
	}
	number := func(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }
	switch v := value.(type) {
	case float64:
		if p.Minimum != nil && v < *p.Minimum {
			found = append(found, fmt.Sprintf("%s takes at least %s, not %s", name, number(*p.Minimum), number(v)))
		}
		if p.Maximum != nil && v > *p.Maximum {
			found = append(found, fmt.Sprintf("%s takes at most %s, not %s", name, number(*p.Maximum), number(v)))
		}
	case string:
		length := utf8.RuneCountInString(v)
		if p.MinLength != nil && length < *p.MinLength {
			found = append(found, fmt.Sprintf("%s takes at least %d characters, not %d", name, *p.MinLength, length))
		}
		if p.MaxLength != nil && length > *p.MaxLength {
			found = append(found, fmt.Sprintf("%s takes at most %d characters, not %d", name, *p.MaxLength, length))
		}
	case []any:
		if p.MinItems != nil && len(v) < *p.MinItems {
			found = append(found, fmt.Sprintf("%s takes at least %d items, not %d", name, *p.MinItems, len(v)))
		}
		if p.MaxItems != nil && len(v) > *p.MaxItems {
			found = append(found, fmt.Sprintf("%s takes at most %d items, not %d", name, *p.MaxItems, len(v)))
		}
		if p.Items != nil {
			for _, item := range v {
				found = append(found, p.Items.problems(name, item)...)
			}
		}
	}
	return found
}

// fits says that value, as JSON decodes it, is of one of the property's
// types, or that the property names none.
func (p schemaProperty) fits(value any) bool {
	types := p.types()
	return len(types) == 0 || slices.ContainsFunc(types, func(name string) bool {
		switch v := value.(type) {
		case nil:
			return name == "null"
		case bool:
			return name == "boolean"
		case string:
			return name == "string"
		case float64:
			return name == "number" || name == "integer" && v == math.Trunc(v)
		case []any:
			return name == "array"
		case map[string]any:
			return name == "object"
		}
		return false
	})
}

// what says which values the property's types take.
func (p schemaProperty) what() string {
	words := map[string]string{"string": "text", "integer": "an integer", "number": "a number", "boolean": "true or false", "array": "a list", "object": "a JSON object", "null": "null"}
	var said []string
	for _, name := range p.types() {
		said = append(said, cmp.Or(words[name], name))
	}
	return strings.Join(said, " or ")
}

// actionCost says what a run with input would cost, as the action lists its
// billing. A run that bills its requests is estimated from the action's band
// of them, each at the most a fetch costs at Starter rates.
func actionCost(billing actionBilling, band requestBand, schema inputSchema, input map[string]any) string {
	switch billing.Mode {
	case "free":
		return "nothing"
	case "perCall":
		return dollars(billing.USD) + " for the run, its listed price"
	case "perRow":
		return dollars(billing.USD) + " a row it returns, its listed price; a run that returns no rows costs nothing"
	case "passthrough", "multiplier":
		rate, factor := "your plan's rate", 1.0
		if billing.Mode == "multiplier" {
			rate, factor = strconv.FormatFloat(billing.Factor, 'f', -1, 64)+" times your plan's rate", billing.Factor
		}
		most := func(requests int) string { return dollars(float64(requests) * mostAFetchCosts * factor) }
		if units, ok := band.units(schema, input); ok {
			high := band.Max*units + band.Setup
			return fmt.Sprintf("%s, each at %s: up to %s at Starter rates", requestCount(band.Min*units, high), rate, most(high))
		}
		unit, ok := map[string]string{"item": "an item", "batch": "a batch", "page": "a page"}[band.Per]
		switch {
		case ok && band.Setup > 0:
			return fmt.Sprintf("%s %s and at most %d more for the run, each at %s: up to %s %s plus %s at Starter rates", requestCount(band.Min, band.Max), unit, band.Setup, rate, most(band.Max), unit, most(band.Setup))
		case ok:
			return fmt.Sprintf("%s %s, each at %s: up to %s %s at Starter rates", requestCount(band.Min, band.Max), unit, rate, most(band.Max), unit)
		}
	}
	return "most actions bill each request they make at your plan's rate, and some bill per row: https://docs.usestring.ai/get-started/pricing#site-integrations"
}

// units is how many of the band's units of work a run with input asks for,
// and false when the input doesn't say. Items, and batches of them, are the
// entries of the action's list: items, or else the one list it takes, such
// as users. An action that takes no list reads one item. Pages are pages,
// or maxPages.
func (b requestBand) units(schema inputSchema, input map[string]any) (int, bool) {
	switch b.Per {
	case "run":
		return 1, true
	case "item", "batch":
		var lists []string
		for name, property := range schema.Properties {
			if slices.Contains(property.types(), "array") {
				lists = append(lists, name)
			}
		}
		if slices.Contains(lists, "items") {
			lists = []string{"items"}
		}
		units := 1
		if len(lists) > 1 {
			return 0, false
		}
		if len(lists) == 1 {
			items, isList := decoded(input[lists[0]]).([]any)
			if !isList {
				return 0, false
			}
			units = len(items)
		}
		if b.Per == "batch" && b.Size > 0 {
			units = (units + b.Size - 1) / b.Size
		}
		return units, true
	case "page":
		for _, name := range []string{"pages", "maxPages"} {
			if pages, isNumber := decoded(input[name]).(float64); isNumber {
				return int(pages), true
			}
		}
	}
	return 0, false
}

// requestCount says how many requests from low to high are.
func requestCount(low, high int) string {
	switch {
	case low == high && high == 1:
		return "1 request"
	case low == high:
		return fmt.Sprintf("%d requests", high)
	}
	return fmt.Sprintf("%d to %d requests", low, high)
}

func integrationsCommand(list []string, rt runtime) error {
	if len(list) == 0 {
		list = []string{"list"}
	}
	if slices.Contains([]string{"--help", "-h", "help"}, list[0]) {
		return write(rt.stdout, []byte(helpFor("integrations")))
	}
	// string integrations --full is string integrations list --full.
	if strings.HasPrefix(list[0], "-") {
		list = append([]string{"list"}, list...)
	}
	key, err := apiKey(rt.env)
	if err != nil {
		return &failure{exit: exitAuth, code: "invalid_key", message: err.Error()}
	}
	base, err := apiBaseURL(rt.env)
	if err != nil {
		return usage(err)
	}
	caller := apiClient{rt: rt, base: base, key: key}
	switch list[0] {
	case "list":
		return listIntegrations(caller, list[1:])
	case "run":
		return runIntegration(caller, list[1:])
	}
	return usage(fmt.Errorf("Unknown integrations command: %s. Use list or run.", list[0]))
}

func listIntegrations(caller apiClient, list []string) error {
	parsed, err := parse(list, spec{switches: []string{"full"}})
	if err != nil {
		return usage(err)
	}
	if parsed.help {
		return write(caller.rt.stdout, []byte(helpFor("integrations")))
	}
	if len(parsed.positionals) > 1 {
		return usage(fmt.Errorf("Usage: string integrations list [SITE]"))
	}
	path := "/integrations"
	if len(parsed.positionals) == 1 {
		path += "/" + encodeURIComponent(parsed.positionals[0])
	}
	data, err := caller.call(&operation{method: "GET", path: path})
	if err != nil {
		return err
	}
	if caller.rt.json {
		return caller.emit(&operation{}, data)
	}
	var catalog struct {
		Sites []integrationSite `json:"sites"`
	}
	if err := json.Unmarshal(data, &catalog); err != nil {
		return err
	}
	var out strings.Builder
	if len(parsed.positionals) == 0 && parsed.switches["full"] {
		fmt.Fprintf(&out, "%d site integrations. string integrations list SITE shows an action's flags.\n", len(catalog.Sites))
		for _, site := range catalog.Sites {
			fmt.Fprintf(&out, "\n%-14s %s\n", site.Name, brief(site.Description))
			for _, action := range site.Actions {
				fmt.Fprintf(&out, "  %-12s %s\n", action.Name, brief(action.Description))
			}
		}
		return write(caller.rt.stdout, []byte(out.String()))
	}
	// The catalog is one line a site, its name and its actions' names, so
	// that a reader finds a site without paging through what each action
	// does: --full says that, and list SITE gives an action's flags.
	if len(parsed.positionals) == 0 {
		width := 0
		for _, site := range catalog.Sites {
			width = max(width, len(site.Name))
		}
		fmt.Fprintf(&out, "%d site integrations and their actions. string integrations list SITE shows an action's flags, and --full what each action does.\n\n", len(catalog.Sites))
		for _, site := range catalog.Sites {
			names := make([]string, len(site.Actions))
			for i, action := range site.Actions {
				names[i] = action.Name
			}
			fmt.Fprintf(&out, "%-*s  %s\n", width, site.Name, strings.Join(names, ", "))
		}
		return write(caller.rt.stdout, []byte(out.String()))
	}
	for _, site := range catalog.Sites {
		fmt.Fprintf(&out, "%s %s: %s\n", site.Name, site.Version, site.Description)
		for _, action := range site.Actions {
			out.WriteString("\n")
			writeAction(&out, site.Name, action)
		}
	}
	return write(caller.rt.stdout, []byte(out.String()))
}

// writeAction writes how to run one of site's actions: the command, what it
// does, each flag with what it takes, the required ones first, and an example.
func writeAction(out *strings.Builder, site string, action integrationAction) {
	names := flagOrder(action.Input.Properties, action.Input.Required)
	fmt.Fprintf(out, "string integrations run %s %s\n  %s\n", site, action.Name, action.Description)
	for _, name := range names {
		property := action.Input.Properties[name]
		required := ""
		if slices.Contains(action.Input.Required, name) {
			required = "(required) "
		}
		fmt.Fprintf(out, "  --%s%s\n      %s%s\n", name, property.hint(), required, property.Description)
	}
	if len(action.Examples) > 0 {
		fmt.Fprintf(out, "  Example: string integrations run %s %s%s\n", site, action.Name, exampleFlags(action.Examples[0].Input, names))
	}
}

func runIntegration(caller apiClient, list []string) error {
	if len(list) < 2 || strings.HasPrefix(list[0], "-") || strings.HasPrefix(list[1], "-") {
		if slices.Contains(list, "--help") {
			return write(caller.rt.stdout, []byte(helpFor("integrations")))
		}
		return usage(fmt.Errorf("Usage: string integrations run SITE ACTION [--FIELD VALUE ...]"))
	}
	siteName, actionName := list[0], list[1]
	// An action's help comes from its manifest, which needs no key. Any -h
	// is --help by now, and a --help after -- is an argument, not a request.
	help := slices.Contains(beforeDashes(list[2:]), "--help")
	if caller.key == "" && !help {
		return &failure{
			exit:     exitAuth,
			code:     "key_required",
			message:  "string integrations run needs a key. string integrations list works without one.",
			helpURL:  helpURL,
			nextStep: needsKey,
		}
	}
	data, err := caller.call(&operation{method: "GET", path: "/integrations/" + encodeURIComponent(siteName)})
	if err != nil {
		return err
	}
	var manifest struct {
		Sites []integrationSite `json:"sites"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil || len(manifest.Sites) == 0 {
		return fmt.Errorf("The API sent no manifest for %s", siteName)
	}
	site := manifest.Sites[0]
	var names []string
	for _, action := range site.Actions {
		names = append(names, action.Name)
		if action.Name != actionName {
			continue
		}
		fields := map[string]kind{}
		for name, property := range action.Input.Properties {
			fields[name] = property.kind()
		}
		parsed, err := parse(list[2:], spec{options: []string{"output"}, switches: []string{"dry-run"}, fields: fields})
		if err != nil {
			return usage(err)
		}
		if parsed.help {
			var out strings.Builder
			writeAction(&out, site.Name, action)
			return write(caller.rt.stdout, []byte(out.String()))
		}
		if len(parsed.positionals) > 0 {
			return usage(fmt.Errorf("Unexpected argument %q: every input is a flag, such as --%s", parsed.positionals[0], firstOr(flagOrder(action.Input.Properties, action.Input.Required), "FIELD")))
		}
		body, err := requestFields(parsed, caller.rt.stdin)
		if err != nil {
			return usage(err)
		}
		op := &operation{method: "POST", path: "/integrations/" + encodeURIComponent(siteName) + "/" + encodeURIComponent(actionName), body: body, output: parsed.values["output"], changes: true}
		// A dry run checks the input against the manifest it has read, as
		// the API would, and sends nothing more.
		if parsed.switches["dry-run"] {
			if found := action.Input.problems(body); len(found) > 0 {
				return &failure{exit: exitUsage, code: "invalid_usage", message: fmt.Sprintf("%s %s would refuse this input: %s.", siteName, actionName, strings.Join(found, "; ")), nextStep: "run `" + commandLine([]string{"integrations", "list", siteName}) + "` for its inputs"}
			}
			return caller.rehearse(op, actionCost(action.Billing, action.Requests, action.Input, body))
		}
		// An action can drive a site through several pages, so it gets
		// longer than one fetch.
		long := caller
		long.rt.usualLimit = integrationRequestLimit
		response, err := long.call(op)
		if err != nil {
			return err
		}
		return caller.emit(op, response)
	}
	return usage(fmt.Errorf("%s has no action %q. Its actions are %s.", siteName, actionName, strings.Join(names, ", ")))
}

// flagOrder lists an action's input fields, the required ones first.
func flagOrder(properties map[string]schemaProperty, required []string) []string {
	names := slices.Collect(maps.Keys(properties))
	slices.SortFunc(names, func(a, b string) int {
		ra, rb := slices.Index(required, a), slices.Index(required, b)
		switch {
		case ra >= 0 && rb >= 0:
			return ra - rb
		case ra >= 0:
			return -1
		case rb >= 0:
			return 1
		}
		return strings.Compare(a, b)
	})
	return names
}

// plainWord is a word every shell takes as it is. An @ is plain after the
// first character, as in an email address; a leading one means something to
// PowerShell.
var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./:%+=,-][A-Za-z0-9_./:%+=,@-]*$`)

// exampleFlags writes an example input as the flags that send it.
func exampleFlags(input map[string]any, order []string) string {
	var out strings.Builder
	for _, name := range order {
		value, ok := input[name]
		if !ok {
			continue
		}
		switch v := value.(type) {
		case bool:
			if v {
				fmt.Fprintf(&out, " --%s", name)
			} else {
				fmt.Fprintf(&out, " --%s=false", name)
			}
		case []any:
			if slices.ContainsFunc(v, func(item any) bool { _, isObject := item.(map[string]any); return isObject }) {
				encoded, _ := json.Marshal(v)
				fmt.Fprintf(&out, " --%s %s", name, shellQuote(string(encoded)))
				continue
			}
			for _, item := range v {
				fmt.Fprintf(&out, " --%s %s", name, shellQuote(fmt.Sprint(item)))
			}
		case map[string]any:
			encoded, _ := json.Marshal(v)
			fmt.Fprintf(&out, " --%s %s", name, shellQuote(string(encoded)))
		default:
			fmt.Fprintf(&out, " --%s %s", name, shellQuote(fmt.Sprint(v)))
		}
	}
	return out.String()
}

func shellQuote(value string) string {
	if plainWord.MatchString(value) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// brief is a description's first sentence, cut to fit one line.
func brief(description string) string {
	if end := strings.Index(description, ". "); end >= 0 {
		description = description[:end+1]
	}
	if len([]rune(description)) > 100 {
		description = string([]rune(description)[:99]) + "…"
	}
	return description
}

func firstOr(names []string, fallback string) string {
	if len(names) == 0 {
		return fallback
	}
	return names[0]
}
