package admin

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/MNCloudwerksTechnology/obie/internal/httpserver"
	"github.com/MNCloudwerksTechnology/obie/internal/peercred"
)

// admitReaders returns listen, after which the group of readers may connect
// to the socket at path. The socket's mode stays closed to everyone else:
// the group gets an entry in its access control list, and one in that of the
// socket's directory if it could not pass that. A failure is logged and only
// keeps the group out.
func admitReaders(listen httpserver.ListenFunc, path string, readers peercred.Policy, log *slog.Logger) httpserver.ListenFunc {
	return func(ctx context.Context) (net.Listener, error) {
		ln, err := listen(ctx)
		if err != nil || readers.GID < 0 {
			return ln, err
		}
		gid := uint32(readers.GID) // #nosec G115 -- a group ID the system gave out.
		if err := grantGroup(path, gid, aclRead|aclWrite); err != nil {
			log.Warn("cannot open the admin socket to the read-only group; its members get permission denied",
				"group", readers.Group, "socket", path, "error", err,
				"next", "put admin.socket on a file system with POSIX access control lists, such as /run, and restart the node")
			return ln, nil
		}
		if dir := filepath.Dir(path); !groupPasses(dir, gid) {
			if err := grantGroup(dir, gid, aclExecute); err != nil {
				log.Warn("cannot open the directory of the admin socket to the read-only group; its members get permission denied",
					"group", readers.Group, "directory", dir, "error", err,
					"next", fmt.Sprintf("let the group pass the directory: sudo setfacl -m g:%s:x %s", readers.Group, dir))
			}
		}
		return ln, nil
	}
}

// groupPasses reports whether the mode of dir lets a member of gid who is
// not its owner pass it.
func groupPasses(dir string, gid uint32) bool {
	fi, err := os.Stat(dir)
	if err != nil {
		return false
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Gid == gid {
		return fi.Mode().Perm()&0o010 != 0
	}
	return fi.Mode().Perm()&0o001 != 0
}

// Permissions and tags of the entries of a POSIX access control list, as
// the kernel stores it (linux/posix_acl_xattr.h).
const (
	aclExecute uint16 = 1
	aclWrite   uint16 = 2
	aclRead    uint16 = 4

	aclUserObj  uint16 = 0x01
	aclGroupObj uint16 = 0x04
	aclGroup    uint16 = 0x08
	aclMask     uint16 = 0x10
	aclOther    uint16 = 0x20

	aclVersion     uint32 = 2
	aclNoID        uint32 = 1<<32 - 1
	aclHeaderBytes        = 4
	aclEntryBytes         = 8
)

// aclEntry is an entry of an access control list.
type aclEntry struct {
	Tag, Perm uint16
	ID        uint32
}

// modeACL returns the list equivalent to the permission bits of mode.
func modeACL(mode os.FileMode) []aclEntry {
	bits := func(shift int) uint16 { return uint16(mode.Perm()>>shift) & 7 } // #nosec G115 -- nine bits.
	return []aclEntry{{aclUserObj, bits(6), aclNoID}, {aclGroupObj, bits(3), aclNoID}, {aclOther, bits(0), aclNoID}}
}

// withGroup returns acl with perm for the group gid. The mask, which caps
// what groups may do, is widened by it; a list without one gets what its
// owning group had, so that nobody else gains anything.
func withGroup(acl []aclEntry, gid uint32, perm uint16) []aclEntry {
	acl = slices.DeleteFunc(slices.Clone(acl), func(e aclEntry) bool { return e.Tag == aclGroup && e.ID == gid })
	acl = append(acl, aclEntry{aclGroup, perm, gid})
	mask := slices.IndexFunc(acl, func(e aclEntry) bool { return e.Tag == aclMask })
	if mask < 0 {
		mask = len(acl)
		owner := acl[slices.IndexFunc(acl, func(e aclEntry) bool { return e.Tag == aclGroupObj })]
		acl = append(acl, aclEntry{aclMask, owner.Perm, aclNoID})
	}
	acl[mask].Perm |= perm
	slices.SortStableFunc(acl, func(a, b aclEntry) int {
		if a.Tag != b.Tag {
			return int(a.Tag) - int(b.Tag)
		}
		if a.ID < b.ID {
			return -1
		}
		return 1
	})
	return acl
}

func encodeACL(acl []aclEntry) []byte {
	out := binary.LittleEndian.AppendUint32(nil, aclVersion)
	for _, e := range acl {
		out = binary.LittleEndian.AppendUint16(out, e.Tag)
		out = binary.LittleEndian.AppendUint16(out, e.Perm)
		out = binary.LittleEndian.AppendUint32(out, e.ID)
	}
	return out
}

func decodeACL(data []byte) ([]aclEntry, error) {
	if len(data) < aclHeaderBytes || (len(data)-aclHeaderBytes)%aclEntryBytes != 0 ||
		binary.LittleEndian.Uint32(data) != aclVersion {
		return nil, errors.New("unknown form of the access control list")
	}
	var acl []aclEntry
	for e := data[aclHeaderBytes:]; len(e) > 0; e = e[aclEntryBytes:] {
		acl = append(acl, aclEntry{binary.LittleEndian.Uint16(e), binary.LittleEndian.Uint16(e[2:]), binary.LittleEndian.Uint32(e[4:])})
	}
	if !slices.ContainsFunc(acl, func(e aclEntry) bool { return e.Tag == aclGroupObj }) {
		return nil, errors.New("the access control list has no owning group")
	}
	return acl, nil
}
