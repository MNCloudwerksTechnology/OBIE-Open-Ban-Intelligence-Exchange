//go:build linux

package admin

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/peercred"
)

func TestWithGroup(t *testing.T) {
	const gid = 991
	for name, tc := range map[string]struct {
		acl  []aclEntry
		perm uint16
		want []aclEntry
	}{
		"the socket": {modeACL(0o660), aclRead | aclWrite,
			[]aclEntry{{aclUserObj, 6, aclNoID}, {aclGroupObj, 6, aclNoID}, {aclGroup, 6, gid}, {aclMask, 6, aclNoID}, {aclOther, 0, aclNoID}}},
		"the directory": {modeACL(0o750), aclExecute,
			[]aclEntry{{aclUserObj, 7, aclNoID}, {aclGroupObj, 5, aclNoID}, {aclGroup, 1, gid}, {aclMask, 5, aclNoID}, {aclOther, 0, aclNoID}}},
		"other groups stay": {[]aclEntry{{aclUserObj, 7, aclNoID}, {aclGroupObj, 0, aclNoID}, {aclGroup, 4, 50}, {aclGroup, 4, gid}, {aclGroup, 4, 2000},
			{aclMask, 4, aclNoID}, {aclOther, 0, aclNoID}}, aclExecute,
			[]aclEntry{{aclUserObj, 7, aclNoID}, {aclGroupObj, 0, aclNoID}, {aclGroup, 4, 50}, {aclGroup, 1, gid}, {aclGroup, 4, 2000},
				{aclMask, 5, aclNoID}, {aclOther, 0, aclNoID}}},
	} {
		got := withGroup(tc.acl, gid, tc.perm)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
		if back, err := decodeACL(encodeACL(got)); err != nil || !reflect.DeepEqual(back, got) {
			t.Errorf("%s: encoded and decoded: %v, %v", name, back, err)
		}
	}
	for _, bad := range [][]byte{nil, {2, 0, 0}, {1, 0, 0, 0}, encodeACL(modeACL(0o600))[:13], encodeACL(nil)} {
		if acl, err := decodeACL(bad); err == nil {
			t.Errorf("decodeACL(%v) = %v", bad, acl)
		}
	}
}

// TestSocketAdmitsReaders: the socket and its directory open to the
// read-only group and to nobody else, and its members only read.
func TestSocketAdmitsReaders(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root is always admitted")
	}
	g, err := user.LookupGroupId(strconv.Itoa(os.Getgid()))
	if err != nil {
		t.Skipf("primary group has no name: %v", err)
	}
	path := socketPath(t)
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil { // #nosec G302 -- a directory
		t.Fatal(err)
	}
	info := testInfo()
	info.ReadOnlyGroup, info.Console = g.Name, &fakeConsole{}
	var logs bytes.Buffer
	policy := peercred.Policy{SelfUID: os.Getuid() + 1, Group: "obie", GID: -1}
	s := newServer(path, "obie-no-such-group", policy, info, slog.New(slog.NewTextHandler(&logs, nil)))
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	if strings.Contains(logs.String(), "access control list") {
		t.Skipf("no access control lists here: %s", logs.String())
	}

	for file, perm := range map[string]uint16{path: aclRead | aclWrite, filepath.Dir(path): aclExecute} {
		buf := make([]byte, 1024)
		n, err := syscall.Getxattr(file, aclAttribute, buf)
		if err != nil {
			t.Fatal(err)
		}
		acl, err := decodeACL(buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		if acl[len(acl)-1] != (aclEntry{aclOther, 0, aclNoID}) || acl[2] != (aclEntry{aclGroup, perm, uint32(os.Getgid())}) { // #nosec G115 -- a group ID
			t.Errorf("%s: %v", file, acl)
		}
		if err := grantGroup(file, uint32(os.Getgid()), perm); err != nil { // #nosec G115 -- a group ID
			t.Errorf("granting again: %v", err)
		}
	}

	client := NewClient(path)
	if _, err := client.Status(context.Background()); err != nil {
		t.Errorf("Status as a reader = %v", err)
	}
	for name, call := range map[string]func() error{
		"override": func() error {
			_, err := client.SetOverride(context.Background(), OverrideRequest{Indicator: "203.0.113.7", Action: ActionForceBlock})
			return err
		},
		"console": func() error { _, err := client.Console(context.Background()); return err },
		"reload":  func() error { _, err := client.Reload(context.Background()); return err },
	} {
		var apiErr *APIError
		if err := call(); !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusForbidden || !strings.HasPrefix(apiErr.Message, ReadOnlyRefusal) {
			t.Errorf("%s as a reader = %v, want 403", name, err)
		}
	}
}

// TestMissingReadOnlyGroup: the node starts, says so, and opens nothing.
func TestMissingReadOnlyGroup(t *testing.T) {
	path := socketPath(t)
	info := testInfo()
	info.ReadOnlyGroup = "obie-no-such-group"
	var logs bytes.Buffer
	s := New(path, "obie-no-such-group", info, slog.New(slog.NewTextHandler(&logs, nil)))
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	if !strings.Contains(logs.String(), "read-only group not found") {
		t.Errorf("logs = %s", logs.String())
	}
	if _, err := syscall.Getxattr(path, aclAttribute, make([]byte, 1024)); !errors.Is(err, syscall.ENODATA) && !errors.Is(err, syscall.ENOTSUP) {
		t.Errorf("the socket got an access control list: %v", err)
	}
}
