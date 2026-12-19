package version

import (
	goversion "go/version"
	"runtime"
)

var Version = "dev"

// revision is injected at link time by the image build
// (-X github.com/AkatukiSora/personal-os/internal/version.revision=<commit>).
var revision string

// Build is the build identity reported at startup. Each field is checked once
// in Current; a missing or malformed value is reported as unknown.
type Build struct {
	revision  string
	goVersion string
}

func Current() Build {
	var build Build
	if validRevision(revision) {
		build.revision = revision
	}
	if goversion.IsValid(runtime.Version()) {
		build.goVersion = runtime.Version()
	}
	return build
}

func (b Build) Revision() string {
	return orUnknown(b.revision)
}

func (b Build) GoVersion() string {
	return orUnknown(b.goVersion)
}

func orUnknown(value string) string {
	if value == "" {
		return "unknown"
	}
	return value
}

// validRevision accepts a lowercase hexadecimal SHA-1 or SHA-256 commit ID.
func validRevision(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c < '0' || c > '9' && c < 'a' || c > 'f' {
			return false
		}
	}
	return true
}
