// Package version holds build metadata. The variables are set at link time:
//
//	go build -ldflags "-X github.com/example/clusterview/internal/version.Version=0.1.0 ..."
//
// Release builds get the semver from the git tag (see .github/workflows/release.yml); local
// builds get `git describe` output via the Makefile; plain `go build` reports "dev".
package version

import (
	"fmt"
	"runtime"
)

// Set via -ldflags -X. Must stay plain string variables (not constants) for -X to work.
var (
	// Version is the semantic version without a leading "v", e.g. "0.1.0".
	Version = "dev"
	// Commit is the git commit the binary was built from.
	Commit = "unknown"
	// BuildDate is the RFC 3339 UTC build time.
	BuildDate = "unknown"
)

// Info is the JSON-serializable build metadata.
type Info struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildDate string `json:"buildDate"`
	GoVersion string `json:"goVersion"`
	Platform  string `json:"platform"`
}

// Get returns the build metadata.
func Get() Info {
	return Info{
		Version:   Version,
		Commit:    Commit,
		BuildDate: BuildDate,
		GoVersion: runtime.Version(),
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
	}
}

// String is a one-line human-readable description.
func (i Info) String() string {
	return fmt.Sprintf("clusterview %s (commit %s, built %s, %s, %s)", i.Version, i.Commit, i.BuildDate, i.GoVersion, i.Platform)
}

// UserAgent identifies the operator to the Kubernetes API server (visible in audit logs).
func UserAgent() string {
	return fmt.Sprintf("clusterview/%s (%s)", Version, runtime.GOOS+"/"+runtime.GOARCH)
}
