package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/peercred"
)

// asUser returns the context of a connection by uid.
func asUser(uid uint32) context.Context {
	return context.WithValue(context.Background(), credKey{}, credResult{cred: peercred.Cred{UID: uid, GID: 100}})
}

// TestCallsAdmitByClass makes every declared call as an administrator, as a
// member of the read-only group and as somebody else.
func TestCallsAdmitByClass(t *testing.T) {
	groups := func(uid uint32) ([]string, error) {
		return map[uint32][]string{1001: {"100", "990"}, 1002: {"100", "991"}, 1003: {"990", "991"}}[uid], nil
	}
	admins := peercred.Policy{SelfUID: 997, Group: "obie", GID: 990, GroupsOf: groups}
	readers := peercred.Policy{SelfUID: 997, Group: "obie-read", GID: 991, GroupsOf: groups}
	info := testInfo()
	info.Console = &fakeConsole{}
	reloads := 0
	info.Reload = func(context.Context) (ReloadResponse, error) { reloads++; return ReloadResponse{}, nil }
	h := authorize(admins, readers, Handler(info, discardLogger()), discardLogger())
	do := func(c *Call, uid uint32) (int, string) {
		path := strings.Replace(c.Path, "{indicator...}", "203.0.113.9", 1)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(c.Method, path, strings.NewReader("{}")).WithContext(asUser(uid)))
		return rec.Code, rec.Body.String()
	}
	classes := map[Access]int{}
	for _, c := range Calls() {
		classes[c.Access]++
		if c.Access != AccessRead && c.Access != AccessChange && c.Access != AccessConsoleToken {
			t.Errorf("%s has the class %q", c.Pattern(), c.Access)
		}
		if (c.Method == http.MethodGet) != (c.Access == AccessRead) && c.Access != AccessConsoleToken {
			t.Errorf("%s has the class %s", c.Pattern(), c.Access)
		}
		if c.Access == AccessConsoleToken && c.Stable {
			t.Errorf("%s hands out the token and is stable", c.Pattern())
		}
		for uid, admitted := range map[uint32]bool{0: true, 997: true, 1001: true, 1002: c.Access == AccessRead, 1003: true, 1004: false} {
			code, body := do(&c, uid)
			if (code != http.StatusForbidden) != admitted || code == http.StatusMethodNotAllowed {
				t.Errorf("%s as uid %d = %d %q, admitted should be %v", c.Pattern(), uid, code, body, admitted)
			}
			if uid == 1002 && !admitted && !strings.HasPrefix(body, ReadOnlyRefusal+`: members of the group "obie-read"`) {
				t.Errorf("%s refused with %q", c.Pattern(), body)
			}
			if uid == 1002 && strings.Contains(body, "token-") {
				t.Errorf("%s gives a reader the token: %q", c.Pattern(), body)
			}
		}
	}
	if classes[AccessConsoleToken] != 2 || reloads != 4 {
		t.Errorf("classes %v, reloads %d; want 2 token calls and only the administrators' reloads", classes, reloads)
	}

	// Without a read-only group nobody is one.
	h = authorize(admins, peercred.Policy{GID: -1}, Handler(info, discardLogger()), discardLogger())
	if code, _ := do(&calls[0], 1002); code != http.StatusForbidden {
		t.Errorf("without a read-only group: %d", code)
	}
}

func TestUndeclaredCallPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a call without a class was registered")
		}
	}()
	router{http.NewServeMux(), discardLogger()}.HandleFunc("GET /v1/new", func(http.ResponseWriter, *http.Request) {})
}

// TestReloadAnswers: a rejection is JSON with every problem, and the client
// returns it as it was; the text of a node without that works as well.
func TestReloadAnswers(t *testing.T) {
	path := socketPath(t)
	info := testInfo()
	want := &RejectedReload{Message: "invalid configuration:\n  a\n  b", Problems: []ConfigProblem{
		{Key: "node.mode", Line: 3, Message: "a"}, {File: "/etc/obie/allow.txt", Message: strings.Repeat("b", 100<<10)}}}
	info.Reload = func(context.Context) (ReloadResponse, error) { return ReloadResponse{}, want }
	s := New(path, "obie-no-such-group", info, discardLogger())
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	_, err := NewClient(path).Reload(context.Background())
	got, ok := err.(*RejectedReload) //nolint:errorlint // exactly this type
	if !ok || got.Message != want.Message || len(got.Problems) != 2 || got.Problems[0] != want.Problems[0] || got.Problems[1] != want.Problems[1] {
		t.Errorf("Reload = %v", err)
	}
}
