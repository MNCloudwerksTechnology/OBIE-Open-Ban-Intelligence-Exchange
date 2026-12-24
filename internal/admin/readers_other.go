//go:build !linux

package admin

import "errors"

// grantGroup always fails: where the kernel does not tell who connects, the
// file mode is all that protects the socket, so nobody else may be let in.
func grantGroup(string, uint32, uint16) error {
	return errors.New("read-only access needs Linux")
}
