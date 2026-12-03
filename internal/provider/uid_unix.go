//go:build !windows

package provider

import (
	"os"
	"syscall"
)

// fileUID returns the owner of path, used to skip other users' processes in /proc.
func fileUID(path string) (int, bool) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return int(s.Uid), true
	}
	return 0, false
}
