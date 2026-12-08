package setup

import (
	"strings"
	"testing"

	"github.com/nolanmak/IntercomMCP/internal/policy"
)

func TestVisibleDoctorChecks(t *testing.T) {
	pol := policy.Defaults()
	claudeJSON := []byte(`{"projects":{"/code":{"hasTrustDialogAccepted":true},"/other":{"hasTrustDialogAccepted":false}}}`)
	join := func(ls []doctorLine) string {
		var b []string
		for _, l := range ls {
			b = append(b, l.level+" "+l.text)
		}
		return strings.Join(b, "\n")
	}
	got := join(visibleChecks(pol, "tmux 3.6a", claudeJSON, 0))
	if !strings.Contains(got, "info spawning disabled") || !strings.Contains(got, "max_visible = 4 (0 visible now)") {
		t.Fatalf("defaults:\n%s", got)
	}
	pol.SpawnRoots = []string{"/code/app", "/other"}
	got = join(visibleChecks(pol, "tmux 3.1c", claudeJSON, 2))
	for _, want := range []string{
		"warn visible spawn unavailable: tmux 3.2 or later is required (found tmux 3.1c)",
		"warn spawn root /other is not trusted in Claude",
		"max_visible = 4 (2 visible now)",
		"claude: streaming yes, visible spawn yes",
		"gemini: streaming no, visible spawn no",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "/code/app is not trusted") {
		t.Errorf("a child of a trusted folder is trusted:\n%s", got)
	}
	pol.MaxVisible = 0
	if got := join(visibleChecks(pol, "", nil, 0)); !strings.Contains(got, "warn max_visible = 0") || !strings.Contains(got, "warn visible spawn unavailable: tmux not found") {
		t.Fatalf("%s", got)
	}
}
