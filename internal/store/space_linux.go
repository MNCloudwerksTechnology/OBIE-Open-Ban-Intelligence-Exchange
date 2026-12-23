package store

import (
	"io/fs"
	"syscall"

	"golang.org/x/sys/unix"
)

// statfs asks the kernel about the file system of dir.
func statfs(dir string) (diskSpace, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return diskSpace{}, err
	}
	block := uint64(st.Bsize) // #nosec G115 -- a block size is positive.
	return diskSpace{
		free: st.Bavail * block, total: st.Blocks * block,
		freeInodes: st.Ffree, inodes: st.Files,
		readOnly: st.Flags&unix.ST_RDONLY != 0,
	}, nil
}

// allocated is the disk space a file takes, which is less than its size for
// Badger's sparse logs.
func allocated(info fs.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Blocks * 512
	}
	return info.Size()
}
