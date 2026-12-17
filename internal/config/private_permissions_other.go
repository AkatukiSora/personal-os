//go:build !unix

package config

import "os"

func effectiveGroupID() uint32 {
	return 0
}

func fileGroupID(os.FileInfo) (uint32, bool) {
	return 0, false
}
