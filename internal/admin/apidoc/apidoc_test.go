package apidoc

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
)

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("../../..", path)) // #nosec G304 -- a file of the repository.
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestDescriptionIsCurrent: the committed description is what the code
// does, and the code breaks nothing the committed description promises.
func TestDescriptionIsCurrent(t *testing.T) {
	published, now := read(t, Path), Describe()
	if err := Compatible(published, now); err != nil {
		t.Errorf("%v\nPrograms rely on this. ADR 0048 says how a call or field is retired.", err)
	}
	if !bytes.Equal(published, now) {
		t.Errorf("%s differs from the code; regenerate it: go run ./packaging/gendocs -admin-api %s", Path, Path)
	}
}

// fill sets every field below v to a value, so that nothing is left out.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem())
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(time.Unix(1790000000, 5)))
			return
		}
		for i := range v.NumField() {
			if f := v.Field(i); f.CanSet() {
				fill(f)
			}
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0))
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		value := reflect.New(v.Type().Elem()).Elem()
		fill(value)
		v.SetMapIndex(reflect.ValueOf("key"), value)
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint64:
		v.SetUint(1)
	case reflect.Float64:
		v.SetFloat(0.5)
	}
}

// TestDescriptionMatchesTheTypes: an answer with every field set has the
// form described. Verdicts are left to the test with a running node, since
// the event schema wants a real one.
func TestDescriptionMatchesTheTypes(t *testing.T) {
	c, err := NewChecker(Describe(), read(t, "documentation/spec/"+eventSchema))
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, call := range admin.Calls() {
		if !call.Stable {
			continue
		}
		name := call.Method + " " + strings.ReplaceAll(call.Path, "...}", "}")
		for status, value := range map[int]any{http.StatusOK: call.Response, http.StatusUnprocessableEntity: call.Rejection} {
			if value == nil || strings.Contains(string(mustJSON(t, d(value))), eventSchema) {
				continue
			}
			v := reflect.New(reflect.TypeOf(value)).Elem()
			fill(v)
			if err := c.Check(name, status, "application/json", mustJSON(t, v.Interface())); err != nil {
				t.Error(err)
			}
			checked++
		}
	}
	if checked < 15 {
		t.Errorf("only %d answers were checked", checked)
	}
	if err := c.Check("GET /v1/status", http.StatusOK, "application/json", []byte(`{"version":1}`)); err == nil {
		t.Error("the checker accepts anything")
	}
	if err := c.Check("GET /v1/status", http.StatusTeapot, "text/plain", nil); err == nil {
		t.Error("the checker accepts a status that is not described")
	}
}

// d returns the schemas of value and all it holds.
func d(value any) object {
	d := &describer{schemas: object{}}
	d.schema(reflect.TypeOf(value))
	return d.schemas
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestCompatible(t *testing.T) {
	const op = "/v1/overrides"
	schema := func(doc object, name string) object { return at(doc, "components", "schemas", name) }
	for name, tc := range map[string]struct {
		change func(old, next object)
		want   string // "" if compatible
	}{
		"nothing":  {func(_, _ object) {}, ""},
		"new call": {func(_, n object) { at(n, "paths")["/v1/new"] = object{"get": object{}} }, ""},
		"call gone": {func(_, n object) { delete(at(n, "paths"), "/v1/peers") },
			"GET /v1/peers is gone, and was not deprecated"},
		"deprecated call gone": {func(o, n object) {
			at(o, "paths", "/v1/peers", "get")["deprecated"] = true
			delete(at(n, "paths"), "/v1/peers")
		}, ""},
		"method gone": {func(_, n object) { delete(at(n, "paths", op), "post") }, "POST /v1/overrides is gone"},
		"class narrowed": {func(_, n object) { at(n, "paths", "/v1/peers", "get")[accessKey] = "change" },
			"the access class changed from read to change"},
		"class widened": {func(_, n object) { at(n, "paths", op, "post")[accessKey] = "read" }, ""},
		"parameter gone": {func(_, n object) { delete(at(n, "paths", "/v1/decisions", "get"), "parameters") },
			"the parameter state (query) is gone"},
		"parameter required": {func(_, n object) {
			at(n, "paths", "/v1/peers", "get")["parameters"] = []any{object{"name": "x", "in": "query", "required": true}}
		}, "the parameter x (query) is required now"},
		"new field": {func(_, n object) { at(schema(n, "PeerResponse"), "properties")["new"] = object{"type": "string"} }, ""},
		"field gone": {func(_, n object) { delete(at(schema(n, "PeerResponse"), "properties"), "name") },
			"GET /v1/peers: answer 200.peers[]: the field name is gone"},
		"field of another type": {func(_, n object) { at(schema(n, "PeerResponse"), "properties", "trust_weight")["type"] = "string" },
			"trust_weight: the type changed from number to string"},
		"field left out": {func(_, n object) { schema(n, "PeerResponse")["required"] = []any{} },
			"the field peer_id can be missing now"},
		"field always there": {func(_, n object) {
			s := schema(n, "PeerResponse")
			s["required"] = append(s["required"].([]any), "name")
		}, ""},
		"request field required": {func(_, n object) {
			s := schema(n, "OverrideRequest")
			s["required"] = append(s["required"].([]any), "note")
		}, "POST /v1/overrides: request: the field note is required now"},
		"request field optional": {func(_, n object) { schema(n, "OverrideRequest")["required"] = []any{} }, ""},
		"answer gone": {func(_, n object) { delete(at(n, "paths", "/v1/reload", "post", "responses"), "422") },
			"POST /v1/reload: the answer 422 as application/json is gone"},
		"body gone": {func(_, n object) { delete(at(n, "paths", op, "post"), "requestBody") }, "whether it has a request body changed"},
		"other element": {func(_, n object) {
			at(schema(n, "ReloadResponse"), "properties", "applied", "items")["type"] = "integer"
		}, "applied[]: the type changed"},
	} {
		t.Run(name, func(t *testing.T) {
			var old, next object
			for _, doc := range []*object{&old, &next} {
				if err := json.Unmarshal(Describe(), doc); err != nil {
					t.Fatal(err)
				}
			}
			tc.change(old, next)
			err := Compatible(mustJSON(t, old), mustJSON(t, next))
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Compatible = %v, want %q", err, tc.want)
			}
		})
	}
	if Compatible([]byte("x"), Describe()) == nil || Compatible(Describe(), []byte("x")) == nil {
		t.Error("a broken document is compatible")
	}
}

// TestGuideListsEveryCall: the table for people has every call with its
// class.
func TestGuideListsEveryCall(t *testing.T) {
	guide := string(read(t, "documentation/operations/automation.md"))
	for _, c := range admin.Calls() {
		row := "| `" + c.Method + " " + strings.ReplaceAll(c.Path, "...}", "}") + "` | " + strings.ReplaceAll(string(c.Access), "-", " ") + " |"
		if !strings.Contains(guide, row) {
			t.Errorf("documentation/operations/automation.md has no row %q", row)
		}
	}
	if rows := strings.Count(guide, " /v1/"); rows < len(admin.Calls()) {
		t.Errorf("%d rows", rows)
	}
}
