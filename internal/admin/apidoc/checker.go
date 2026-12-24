package apidoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// base is where the checker keeps the description and the schemas it
// refers to.
const base = "file:///spec/"

// Checker checks answers of the admin API against its description; the
// tests use it.
type Checker struct {
	doc      object
	compiler *jsonschema.Compiler
}

// NewChecker returns a checker for description; events is the content of
// the protocol's event schema, which it refers to.
func NewChecker(description, events []byte) (*Checker, error) {
	c := &Checker{compiler: jsonschema.NewCompiler()}
	c.compiler.DefaultDraft(jsonschema.Draft2020)
	c.compiler.AssertFormat()
	for name, data := range map[string][]byte{"api.json": description, eventSchema: events} {
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if err := c.compiler.AddResource(base+name, doc); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return c, json.Unmarshal(description, &c.doc)
}

// Calls lists the calls described, as method and path.
func (c *Checker) Calls() []string {
	var out []string
	for path, item := range at(c.doc, "paths") {
		methods, _ := item.(object)
		for method := range methods {
			out = append(out, strings.ToUpper(method)+" "+path)
		}
	}
	slices.Sort(out)
	return out
}

// Check returns an error unless the description of call, a method and a
// described path, allows an answer with this status, content type and body.
func (c *Checker) Check(call string, status int, contentType string, body []byte) error {
	method, path, _ := strings.Cut(call, " ")
	kind, _, _ := strings.Cut(contentType, ";")
	keys := []string{"paths", path, strings.ToLower(method), "responses", strconv.Itoa(status), "content", kind, "schema"}
	if at(c.doc, keys...) == nil {
		return fmt.Errorf("%s: an answer %d as %q is not described", call, status, kind)
	}
	if kind != "application/json" {
		return nil
	}
	escape := strings.NewReplacer("~", "~0", "/", "~1", "{", "%7B", "}", "%7D")
	pointer := ""
	for _, k := range keys {
		pointer += "/" + escape.Replace(k)
	}
	schema, err := c.compiler.Compile(base + "api.json#" + pointer)
	if err != nil {
		return err
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s: %w", call, err)
	}
	if err := schema.Validate(value); err != nil {
		return fmt.Errorf("%s: answer %d: %w", call, status, err)
	}
	return nil
}
