package admin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"syscall"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/audit"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
)

// failingEraser fails every erasure with err.
type failingEraser struct{ err error }

func (e failingEraser) Erase(context.Context, netip.Prefix) (ErasureResponse, error) {
	return ErasureResponse{}, e.err
}

// TestErasureErrors: a disk that is full or read-only is named, also the one
// of the audit log; other errors are in the node's log.
func TestErasureErrors(t *testing.T) {
	full := &audit.SpaceError{Path: "/var/log/obie/audit.jsonl", Need: 62 << 20, Err: syscall.ENOSPC}
	for _, tt := range []struct {
		name string
		err  error
		code int
		want string
	}{
		{"audit log, full disk", errors.Join(nil, full), http.StatusInsufficientStorage,
			AuditNotErased + "the disk is full: a second copy of /var/log/obie/audit.jsonl needs up to 62.0 MiB; free up disk space"},
		{"small audit log, full disk", &audit.SpaceError{Path: "/var/log/obie/audit.jsonl", Need: 5000, Err: syscall.ENOSPC}, http.StatusInsufficientStorage,
			AuditNotErased + "the disk is full: a second copy of /var/log/obie/audit.jsonl needs up to 0.1 MiB; free up disk space"},
		{"audit log, read-only disk", &audit.SpaceError{Path: "/var/log/obie/audit.jsonl", Err: syscall.EROFS}, http.StatusInsufficientStorage,
			AuditNotErased + "the file system of /var/log/obie/audit.jsonl is read-only; "},
		{"store, full disk", errors.Join(&store.SpaceError{Dir: "/var/lib/obie/db"}, full), http.StatusInsufficientStorage, "the disk is full: 0.0 MiB free for /var/lib/obie/db"},
		{"other", errors.New("secret detail"), http.StatusInternalServerError, "erasing the address failed; see the obied log"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			info := testInfo()
			info.Eraser = failingEraser{tt.err}
			rec := httptest.NewRecorder()
			Handler(info, discardLogger()).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, ErasuresPath, strings.NewReader(`{"indicator":"85.10.0.7"}`)))
			if body := rec.Body.String(); rec.Code != tt.code || !strings.HasPrefix(body, tt.want) {
				t.Errorf("answer = %d %q, want %d %q", rec.Code, body, tt.code, tt.want)
			}
		})
	}
}
