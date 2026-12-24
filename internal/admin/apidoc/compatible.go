package apidoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
)

// Compatible returns an error that names everything by which the description
// next breaks programs written for the description published: a call, a
// parameter, a field or an answer that is gone or has another type, or
// something new that a request must have. Calls that published marks as
// deprecated may go; new calls and new optional parts may come (ADR 0046).
func Compatible(published, next []byte) error {
	var o, n object
	if err := json.Unmarshal(published, &o); err != nil {
		return fmt.Errorf("the published description: %w", err)
	}
	if err := json.Unmarshal(next, &n); err != nil {
		return fmt.Errorf("the new description: %w", err)
	}
	c := &comparison{old: o, next: n, seen: map[string]bool{}}
	for _, path := range slices.Sorted(maps.Keys(at(o, "paths"))) {
		item := at(o, "paths", path)
		for _, method := range slices.Sorted(maps.Keys(item)) {
			call := strings.ToUpper(method) + " " + path
			was, is := at(item, method), at(n, "paths", path, method)
			if is == nil {
				if was["deprecated"] != true {
					c.breaks("%s is gone, and was not deprecated", call)
				}
				continue
			}
			c.operation(call, was, is)
		}
	}
	return errors.Join(c.problems...)
}

// at returns the object at keys below o; nil if there is none.
func at(o object, keys ...string) object {
	for _, k := range keys {
		o, _ = o[k].(object)
	}
	return o
}

type comparison struct {
	old, next object
	// seen holds the pairs of schemas compared or being compared.
	seen     map[string]bool
	problems []error
}

func (c *comparison) breaks(format string, args ...any) {
	c.problems = append(c.problems, fmt.Errorf("breaks the stable admin API: "+format, args...))
}

func (c *comparison) operation(call string, was, is object) {
	if was[accessKey] != is[accessKey] && is[accessKey] != string(admin.AccessRead) {
		c.breaks("%s: the access class changed from %v to %v", call, was[accessKey], is[accessKey])
	}
	before, now := parameters(was), parameters(is)
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if now[name] == nil {
			c.breaks("%s: the parameter %s is gone", call, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(now)) {
		if now[name]["required"] == true && (before[name] == nil || before[name]["required"] != true) {
			c.breaks("%s: the parameter %s is required now", call, name)
		}
	}
	const jsonType = "application/json"
	oldBody, newBody := at(was, "requestBody", "content", jsonType, "schema"), at(is, "requestBody", "content", jsonType, "schema")
	switch {
	case (oldBody == nil) != (newBody == nil):
		c.breaks("%s: whether it has a request body changed", call)
	case oldBody != nil:
		c.schema(call+": request", oldBody, newBody, true)
	}
	for _, status := range slices.Sorted(maps.Keys(at(was, "responses"))) {
		content := at(was, "responses", status, "content")
		for _, kind := range slices.Sorted(maps.Keys(content)) {
			after := at(is, "responses", status, "content", kind, "schema")
			if after == nil {
				c.breaks("%s: the answer %s as %s is gone", call, status, kind)
				continue
			}
			c.schema(call+": answer "+status, at(content, kind, "schema"), after, false)
		}
	}
}

// parameters returns the parameters of an operation by place and name.
func parameters(op object) map[string]object {
	out := map[string]object{}
	list, _ := op["parameters"].([]any)
	for _, p := range list {
		if o, ok := p.(object); ok {
			out[fmt.Sprintf("%v (%v)", o["name"], o["in"])] = o
		}
	}
	return out
}

// schema compares the schema of a value a program sends (request) or reads.
func (c *comparison) schema(where string, was, is object, request bool) {
	oldRef, newRef := was["$ref"], is["$ref"]
	if oldRef != nil && newRef != nil {
		pair := fmt.Sprint(oldRef, " ", newRef, " ", request)
		if c.seen[pair] {
			return
		}
		c.seen[pair] = true
	}
	was, is = resolve(c.old, was), resolve(c.next, is)
	if was["$ref"] != is["$ref"] || !reflect.DeepEqual(was["type"], is["type"]) || was["format"] != is["format"] {
		c.breaks("%s: the type changed from %v to %v", where, kind(was), kind(is))
		return
	}
	for _, key := range []string{"items", "additionalProperties"} {
		if before, now := at(was, key), at(is, key); before != nil && now != nil {
			c.schema(where+"[]", before, now, request)
		} else if (before == nil) != (now == nil) {
			c.breaks("%s: the type of its elements changed", where)
		}
	}
	before, now := at(was, "properties"), at(is, "properties")
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if now[name] == nil {
			c.breaks("%s: the field %s is gone", where, name)
			continue
		}
		c.schema(where+"."+name, at(before, name), at(now, name), request)
	}
	needed, needs := required(was), required(is)
	if request {
		needed, needs = needs, needed
	}
	for _, name := range needed {
		if !slices.Contains(needs, name) {
			if request {
				c.breaks("%s: the field %s is required now", where, name)
			} else {
				c.breaks("%s: the field %s can be missing now", where, name)
			}
		}
	}
}

// resolve follows a reference within doc; a reference to another file stays.
func resolve(doc, schema object) object {
	ref, _ := schema["$ref"].(string)
	if name, ok := strings.CutPrefix(ref, "#/components/schemas/"); ok {
		return at(doc, "components", "schemas", name)
	}
	return schema
}

func required(schema object) []string {
	list, _ := schema["required"].([]any)
	out := make([]string, len(list))
	for i, v := range list {
		out[i], _ = v.(string)
	}
	return out
}

// kind names the type of a schema.
func kind(schema object) any {
	if ref := schema["$ref"]; ref != nil {
		return ref
	}
	if f := schema["format"]; f != nil {
		return fmt.Sprintf("%v (%v)", schema["type"], f)
	}
	return schema["type"]
}
