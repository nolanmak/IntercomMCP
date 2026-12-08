package setup

import (
	"errors"
	"strings"
	"testing"

	"github.com/nolanmak/IntercomMCP/internal/policy"
)

func TestDoctorTmux(t *testing.T) {
	for _, tt := range []struct {
		name, version string
		err           error
		wantWarning   bool
	}{
		{name: "minimum", version: "tmux 3.2\n"},
		{name: "letter suffix", version: "tmux 3.2a\n"},
		{name: "double digit minor", version: "tmux 3.10\n"},
		{name: "new major", version: "tmux 4.0\n"},
		{name: "old", version: "tmux 3.1c\n", wantWarning: true},
		{name: "unknown", version: "tmux next\n", wantWarning: true},
		{name: "missing", err: errors.New("not installed"), wantWarning: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var warnings, info []string
			reportTmux([]byte(tt.version), tt.err,
				func(s string) { warnings = append(warnings, s) },
				func(s string) { info = append(info, s) })
			if tt.wantWarning {
				if len(warnings) != 1 || len(info) != 0 || !strings.Contains(warnings[0], "tmux 3.2") {
					t.Fatalf("warnings = %q, info = %q", warnings, info)
				}
			} else if len(info) != 1 || len(warnings) != 0 || !strings.Contains(info[0], strings.TrimSpace(tt.version)) {
				t.Fatalf("warnings = %q, info = %q", warnings, info)
			}
		})
	}
}

func TestDoctorSpawnRoots(t *testing.T) {
	pol := policy.Defaults()
	var warnings []string
	warn := func(s string) { warnings = append(warnings, s) }
	reportSpawnRoots(pol, warn)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "spawn_roots") {
		t.Fatalf("warnings for empty spawn_roots = %q", warnings)
	}
	warnings = nil
	pol.SpawnRoots = []string{t.TempDir()}
	reportSpawnRoots(pol, warn)
	if len(warnings) != 0 {
		t.Fatalf("warnings for configured spawn_roots = %q", warnings)
	}
}
