//go:build !linux

package store

import (
	"errors"
	"io/fs"
)

// statfs is only implemented on Linux, where nodes run; elsewhere the store
// does not watch its disk.
func statfs(string) (diskSpace, error) { return diskSpace{}, errors.ErrUnsupported }

func allocated(info fs.FileInfo) int64 { return info.Size() }
