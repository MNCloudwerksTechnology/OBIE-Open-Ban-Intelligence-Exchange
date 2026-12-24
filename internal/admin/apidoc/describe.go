// Package apidoc describes the stable calls of the admin API for machines,
// as an OpenAPI document made from the types the API uses, and tells whether
// a new description would break the users of an older one (ADR 0046).
package apidoc

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// Path is where the description is committed, from the root of the
// repository.
const Path = "documentation/spec/admin-api-1.openapi.json"

// eventSchema is the schema of the protocol's events, next to Path.
const eventSchema = "obie-0.1.schema.json"

// accessKey names the class of a call, an admin.Access, in the description.
const accessKey = "x-obie-access"

type object = map[string]any

// Describe returns the description of the stable calls.
func Describe() []byte {
	d := &describer{schemas: object{}}
	paths := object{}
	for _, c := range admin.Calls() {
		if !c.Stable {
			continue
		}
		path := strings.ReplaceAll(c.Path, "...}", "}")
		item, ok := paths[path].(object)
		if !ok {
			item = object{}
			paths[path] = item
		}
		item[strings.ToLower(c.Method)] = d.operation(&c, path)
	}
	doc := object{
		"openapi": "3.1.0",
		"info": object{
			"title":   "OBIE admin API",
			"version": "1",
			"description": "The stable calls of obied's admin API: HTTP on the Unix socket admin.socket, by default /run/obie/obie.sock. " +
				"New calls, new optional parameters and new fields may appear at any time, so ignore fields you do not know. " +
				"What goes away is marked as deprecated first. See documentation/operations/automation.md.",
		},
		"servers":    []any{object{"url": "http://obied", "description": "The host is ignored; connect to the Unix socket."}},
		"paths":      paths,
		"components": object{"schemas": d.schemas},
	}
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		panic(err) // strings, numbers, maps and lists always encode
	}
	return []byte(out.String())
}

// describer collects the schemas of the types it meets.
type describer struct{ schemas object }

func (d *describer) operation(c *admin.Call, path string) object {
	op := object{"summary": c.Summary, accessKey: string(c.Access)}
	if c.Deprecated != "" {
		op["deprecated"] = true
		op["description"] = "Deprecated since " + c.Deprecated + "."
	}
	var params []any
	if strings.HasSuffix(path, "/{indicator}") {
		params = append(params, object{"name": "indicator", "in": "path", "required": true, "schema": object{"type": "string"},
			"description": "An IPv4 or IPv6 address, a range in CIDR notation (its slash may be written as %2F) or a key such as ipv4:203.0.113.7."})
	}
	for _, p := range c.Query {
		params = append(params, object{"name": p.Name, "in": "query", "required": false, "schema": object{"type": "string"}, "description": p.Summary})
	}
	if params != nil {
		op["parameters"] = params
	}
	if c.Request != nil {
		op["requestBody"] = object{"required": true, "content": d.content(c.Request)}
	}
	answer := object{"description": "Done.", "content": d.content(c.Response)}
	responses := object{"200": answer}
	if c.Created {
		responses["201"] = answer
	}
	text := func(status int) object {
		return object{"description": http.StatusText(status) + ", with the reason as text.",
			"content": object{"text/plain": object{"schema": object{"type": "string"}}}}
	}
	for _, status := range append([]int{http.StatusForbidden}, c.Errors...) {
		responses[strconv.Itoa(status)] = text(status)
	}
	if c.Rejection != nil {
		responses[strconv.Itoa(http.StatusUnprocessableEntity)] = object{"description": "Rejected; nothing changed.", "content": d.content(c.Rejection)}
	}
	op["responses"] = responses
	return op
}

func (d *describer) content(v any) object {
	return object{"application/json": object{"schema": d.schema(reflect.TypeOf(v))}}
}

// schema returns the JSON schema of what encoding/json makes of a t.
func (d *describer) schema(t reflect.Type) object {
	switch t {
	case reflect.TypeFor[time.Time]():
		return object{"type": "string", "format": "date-time"}
	case reflect.TypeFor[admin.TTL]():
		return object{"type": []any{"integer", "string"}, "description": `Whole seconds, or a duration such as "12h" or "7d".`}
	case reflect.TypeFor[obieproto.Event]():
		return object{"$ref": eventSchema}
	}
	switch t.Kind() {
	case reflect.Pointer:
		return d.schema(t.Elem())
	case reflect.String:
		return object{"type": "string"}
	case reflect.Bool:
		return object{"type": "boolean"}
	case reflect.Int, reflect.Int64, reflect.Uint64:
		return object{"type": "integer"}
	case reflect.Float64:
		return object{"type": "number"}
	case reflect.Slice:
		return object{"type": "array", "items": d.schema(t.Elem())}
	case reflect.Map:
		return object{"type": "object", "additionalProperties": d.schema(t.Elem())}
	case reflect.Struct:
		return d.structSchema(t)
	}
	panic(fmt.Sprintf("apidoc: no schema for %s", t))
}

func (d *describer) structSchema(t reflect.Type) object {
	name := t.Name()
	if pkg := t.PkgPath(); strings.HasSuffix(pkg, "/blocking") {
		name = "Blocking" + name // its names are short: Status, Stop
	}
	ref := object{"$ref": "#/components/schemas/" + name}
	if _, ok := d.schemas[name]; ok {
		return ref
	}
	d.schemas[name] = nil // for a type that contains itself
	properties, required := object{}, []any{}
	for _, f := range reflect.VisibleFields(t) {
		tag := f.Tag.Get("json")
		if f.Anonymous && tag == "" {
			continue // its fields are among the visible ones
		}
		key, options, _ := strings.Cut(tag, ",")
		if key == "" || key == "-" {
			panic(fmt.Sprintf("apidoc: %s.%s has no JSON name", t, f.Name))
		}
		s := d.schema(f.Type)
		if strings.Contains(options, "omitempty") {
			properties[key] = s
			continue
		}
		required = append(required, key)
		// A pointer to a number that is not left out can be null.
		if f.Type.Kind() == reflect.Pointer && f.Type.Elem().Kind() != reflect.Struct {
			s["type"] = []any{s["type"], "null"}
		}
		properties[key] = s
	}
	s := object{"type": "object", "properties": properties}
	if len(required) > 0 {
		s["required"] = required
	}
	d.schemas[name] = s
	return ref
}
