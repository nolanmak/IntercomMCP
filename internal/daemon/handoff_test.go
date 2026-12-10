package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func TestRenderTranscript(t *testing.T) {
	p := filepath.Join("testdata", "claude", "transcript.jsonl")
	text, off, err := renderTranscript(p, 0, 60000)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"User: fix the average bug in calc.py", "Claude: Let me look at calc.py.", "Claude ran Bash: cat calc.py", "→ def average(xs):", "Claude: The bug is the - 1."} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	for _, bad := range []string{"secret reasoning", "local-command-caveat", "old context", "<command-name>"} {
		if strings.Contains(text, bad) {
			t.Errorf("must skip %q:\n%s", bad, text)
		}
	}
	fi, _ := os.Stat(p)
	if off != fi.Size() {
		t.Fatalf("offset %d want %d", off, fi.Size())
	}
	// Nothing new since off.
	if again, _, _ := renderTranscript(p, off, 60000); strings.TrimSpace(again) != "" {
		t.Fatalf("delta should be empty, got %q", again)
	}
	// Cap keeps the most recent part.
	short, _, _ := renderTranscript(p, 0, 60)
	if !strings.HasPrefix(short, "(earlier conversation omitted)") || !strings.Contains(short, "run the tests next") {
		t.Fatalf("cap: %q", short)
	}
}

func TestSessionPermissionMapping(t *testing.T) {
	cases := map[string]string{
		"default":           "-s read-only",
		"plan":              "-s read-only",
		"acceptEdits":       "-s workspace-write",
		"bypassPermissions": "--dangerously-bypass-approvals-and-sandbox",
	}
	for mode, want := range cases {
		args, ok := sessionPermArgs("codex", mode)
		if !ok || !strings.Contains(strings.Join(args, " "), want) {
			t.Errorf("codex %s: %v", mode, args)
		}
	}
	if args, ok := sessionPermArgs("agy", "bypassPermissions"); !ok || strings.Join(args, " ") != "--dangerously-skip-permissions" {
		t.Errorf("agy bypass %v", args)
	}
	if _, ok := sessionPermArgs("codex", "weird"); ok {
		t.Error("unknown mode falls back to policy")
	}
}

// A switch forward carries the session history the first time and only the
// delta after; the run uses the session's mode; activity comes back.
func TestSwitchHandoffAsk(t *testing.T) {
	d, _ := newTestDaemon(t)
	tr := filepath.Join(t.TempDir(), "s.jsonl")
	b, _ := os.ReadFile(filepath.Join("testdata", "claude", "transcript.jsonl"))
	_ = os.WriteFile(tr, b, 0o600)
	event(t, d, "claude", "SessionStart", "cl-h", 4242, map[string]any{"transcript_path": tr})
	req := sockapi.Request{Op: sockapi.OpAsk, Caller: sockapi.Caller{SessionID: "cl-h"}, Target: "codex", Prompt: "continue",
		WaitS: 1, Handoff: true, Transcript: tr, PermissionMode: "bypassPermissions"}
	r := d.handle(req)
	if !r.OK {
		t.Fatal(r)
	}
	d.mu.Lock()
	in := d.st.getMsg(r.Message.ID, "in")
	mode := d.st.askMode(r.Message.ID)
	d.mu.Unlock()
	body := in.Env.Body
	if !strings.Contains(body, "handed to you (codex)") || !strings.Contains(body, "fix the average bug") || !strings.HasSuffix(strings.TrimSpace(body), "continue") {
		t.Fatalf("first forward body:\n%s", body)
	}
	if mode != "bypassPermissions" {
		t.Fatalf("mode %q", mode)
	}
	if w := d.wrapMsg(&Session{Agent: "codex"}, in); strings.Contains(w, "`reply` tool") {
		t.Fatalf("ask footer must not mention the reply tool:\n%s", w)
	}
	d.ring.emit(sockapi.WatchEvent{Kind: "run.tool", MsgID: r.Message.ID, Tool: "shell", Text: "python3 -m pytest"})
	runAndAnswer(t, d, "Fixed it.")
	r = d.viewWithActivity(r.Message.ID)
	if len(r.Activity) != 1 || r.Activity[0] != "$ python3 -m pytest" {
		t.Fatalf("activity %v", r.Activity)
	}
	// Second forward: nothing new in the transcript, so no history block.
	req.Prompt = "now run the tests"
	r2 := d.handle(req)
	d.mu.Lock()
	in2 := d.st.getMsg(r2.Message.ID, "in")
	d.mu.Unlock()
	if strings.Contains(in2.Env.Body, "fix the average bug") {
		t.Fatalf("second forward must carry only the delta:\n%s", in2.Env.Body)
	}
}

func TestRenderCodexRollout(t *testing.T) {
	text, _, err := renderTranscript(filepath.Join("testdata", "codex", "rollout.jsonl"), 0, 60000)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"User: Run ls and tell me how many files there are.", "Codex ran exec: ls", "→ calc.py test_calc.py", "Codex ran shell:", "Codex: There are 2 files."} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	for _, bad := range []string{"system instructions", "environment_context"} {
		if strings.Contains(text, bad) {
			t.Errorf("must skip %q:\n%s", bad, text)
		}
	}
}
