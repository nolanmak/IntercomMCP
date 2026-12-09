package hooks

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSwitchContext(t *testing.T) {
	var out struct {
		H struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	b := switchOutput("codex", "The bug is on line 2.", "", "", []string{"$ cat calc.py", "$ python3 -m pytest"})
	if json.Unmarshal(b, &out) != nil || out.H.Event != "UserPromptSubmit" {
		t.Fatalf("%s", b)
	}
	for _, want := range []string{"talking to codex", "verbatim", "codex:", "The bug is on line 2.", "Do not answer", "$ cat calc.py\n$ python3 -m pytest"} {
		if !strings.Contains(out.H.Context, want) {
			t.Errorf("missing %q in %q", want, out.H.Context)
		}
	}
	_ = json.Unmarshal(switchOutput("google", "", "turn_ended_without_reply", "", nil), &out)
	if !strings.Contains(out.H.Context, "google failed: turn_ended_without_reply") {
		t.Errorf("failure: %q", out.H.Context)
	}
	_ = json.Unmarshal(switchOutput("glm", "", "", "msg_9", nil), &out)
	if !strings.Contains(out.H.Context, "glm is still working (id msg_9)") {
		t.Errorf("timeout: %q", out.H.Context)
	}
}
