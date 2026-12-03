//go:build !windows

package generalize

import (
	"io/fs"
	"syscall"
)

// fileUID returns the owner uid of info, or -1 if it is unknown.
func fileUID(info fs.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int64(st.Uid)
	}
	return -1
}
