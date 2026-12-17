//go:build unix

package config

import (
	"os"
	"syscall"
)

func effectiveGroupID() uint32 {
	return uint32(os.Getegid())
}

func fileGroupID(info os.FileInfo) (uint32, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint32(stat.Gid), true
}
