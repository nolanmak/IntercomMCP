package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readFixture(t *testing.T, agent, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", agent, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// D20: Claude headless runs use stream-json; the reply is the last result line (S7 parity).
func TestClaudeHeadlessUsesStreamJSON(t *testing.T) {
	h, err := headlessCommand(&Session{SessionID: "id-1", Agent: "claude"}, false, nil, "hi")
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(h.cmd.Args, " ")
	if !strings.Contains(args, "--output-format stream-json") || !strings.Contains(args, "--verbose") {
		t.Fatalf("args: %s", args)
	}
	for name, want := range map[string]string{"ok.jsonl": "NONCE-71", "denied.jsonl": "DENIED", "resume-missing.jsonl": ""} {
		if got := h.result(readFixture(t, "claude", name)); got != want {
			t.Errorf("%s: got %q want %q", name, got, want)
		}
	}
	if got := h.result([]byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"x"}]}}` + "\n")); got != "" {
		t.Errorf("no result line must give no text, got %q", got)
	}
	if got := h.result([]byte(`{"type":"result","is_error":true,"result":"boom"}` + "\n")); got != "" {
		t.Errorf("is_error must give no text, got %q", got)
	}
}

// Spike results are recorded as profile fields (§7.9).
func TestAgentProfileSpikeFields(t *testing.T) {
	want := map[string][2]bool{"claude": {true, true}, "codex": {true, true}, "gemini": {false, false}, "opencode": {false, false}}
	for a, w := range want {
		p := profile(a)
		if p.streams != w[0] || p.visibleSpawn != w[1] {
			t.Errorf("%s: streams=%v visibleSpawn=%v want %v", a, p.streams, p.visibleSpawn, w)
		}
	}
}

// One line reader per run feeds every consumer in order and keeps the whole output (§7.9).
func TestReadRunLines(t *testing.T) {
	var seen []string
	out, err := readRunLines(strings.NewReader("a\nbb\nccc"), 1<<20, func(l []byte) { seen = append(seen, string(l)) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(seen, ",") != "a,bb,ccc" || !bytes.Equal(out, []byte("a\nbb\nccc\n")) {
		t.Fatalf("seen=%v out=%q", seen, out)
	}
	if _, err := readRunLines(strings.NewReader(strings.Repeat("x", 100)+"\n"), 10, func([]byte) {}); err == nil {
		t.Fatal("a line over the limit must end reading with an error")
	}
}
