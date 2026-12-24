//go:build linux

package admin

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"syscall"
)

// aclAttribute is the extended attribute that holds the access control list
// of a file.
const aclAttribute = "system.posix_acl_access"

// grantGroup gives the group gid perm on the file at path, in addition to
// what others may do with it. Only the file's owner may do that.
func grantGroup(path string, gid uint32, perm uint16) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	acl := modeACL(fi.Mode())
	buf := make([]byte, 64<<10) // the most an attribute holds
	switch n, err := syscall.Getxattr(path, aclAttribute, buf); {
	case err == nil && n > 0:
		if acl, err = decodeACL(buf[:n]); err != nil {
			return err
		}
	case err != nil && !errors.Is(err, syscall.ENODATA):
		return fmt.Errorf("read the access control list: %w", err)
	}
	wanted := withGroup(acl, gid, perm)
	if slices.Equal(wanted, acl) {
		return nil // also if somebody else owns the file
	}
	if err := syscall.Setxattr(path, aclAttribute, encodeACL(wanted), 0); err != nil {
		return fmt.Errorf("set the access control list: %w", err)
	}
	return nil
}
