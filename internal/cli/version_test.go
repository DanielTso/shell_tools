package cli

import (
	"runtime/debug"
	"testing"
)

func TestResolveVersion(t *testing.T) {
	info := func(v string) *debug.BuildInfo { return &debug.BuildInfo{Main: debug.Module{Version: v}} }
	tests := []struct {
		name, stamped string
		info          *debug.BuildInfo
		want          string
	}{
		{"a release build keeps its stamp", "0.1.0", info("v9.9.9"), "0.1.0"},
		{"go install module@version", "dev", info("v0.1.0"), "0.1.0"},
		{"a local build without git details", "dev", info("(devel)"), "dev"},
		{"an empty module version", "dev", info(""), "dev"},
		{"no build details", "dev", nil, "dev"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveVersion(tt.stamped, tt.info); got != tt.want {
				t.Errorf("resolveVersion(%q) = %q, want %q", tt.stamped, got, tt.want)
			}
		})
	}
}
