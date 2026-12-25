//go:build unix

package service

import (
	"os"
	"syscall"
)

// inodeOf is the file's inode.
func inodeOf(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Ino)
	}
	return 0
}

// diskOf is the number of the mounted disk the file is on. One mounted anew
// can have another.
func diskOf(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev)
	}
	return 0
}
