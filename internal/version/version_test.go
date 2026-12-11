package version

import (
	"strings"
	"testing"
)

func TestGetReflectsLinkTimeVariables(t *testing.T) {
	old := Version
	t.Cleanup(func() { Version = old })

	Version = "1.2.3"
	info := Get()
	if info.Version != "1.2.3" || info.GoVersion == "" || !strings.Contains(info.Platform, "/") {
		t.Errorf("Get() = %+v", info)
	}
	if !strings.Contains(info.String(), "clusterview 1.2.3") {
		t.Errorf("String() = %q", info.String())
	}
	if !strings.HasPrefix(UserAgent(), "clusterview/1.2.3 ") {
		t.Errorf("UserAgent() = %q", UserAgent())
	}
}
