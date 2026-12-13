//go:build unix

package indexer

import (
	"os"
	"syscall"
)

// deviceID is the disk (device) path is on, if the system says.
func deviceID(path string) (uint64, bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Dev), true
}
