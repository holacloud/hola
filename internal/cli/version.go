package cli

import (
	"runtime/debug"
	"strings"
)

// BuildVersion is the version hola reports: Version when it was set at build
// time (-ldflags), else the module version recorded by `go install
// github.com/holacloud/hola/cmd/hola@<version>` (a tag such as v0.1.0 or a
// pseudo-version), else "dev" plus the VCS revision of a local build.
func BuildVersion() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return Version
	}
	return buildVersion(Version, bi)
}

func buildVersion(set string, bi *debug.BuildInfo) string {
	if set != "" && set != "dev" {
		return set
	}
	if v := bi.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	var rev, modified string
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			modified = s.Value
		}
	}
	if rev == "" {
		return "dev"
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	v := "dev+" + rev
	if modified == "true" {
		v += "-dirty"
	}
	return strings.TrimSpace(v)
}
