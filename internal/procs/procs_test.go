package procs

import "testing"

func TestWalkAgentSkipsHelpersAndOtherAgents(t *testing.T) {
	tree := map[int]string{
		7: "/usr/bin/codex-linux-sandbox",
		6: "/usr/bin/claude",
		5: "/usr/bin/codex app-server",
		4: "/usr/bin/codex",
	}
	lookup := func(pid int) (int, string) { return pid - 1, tree[pid] }
	if got := walkAgent(7, "codex", lookup); got != 5 {
		t.Fatalf("found pid %d, want nearest exact codex pid 5", got)
	}
	if got := walkAgent(7, "claude", lookup); got != 6 {
		t.Fatalf("found pid %d, want claude pid 6", got)
	}
}

// Homebrew's agy is a wrapper that becomes a binary named antigravity (S8).
func TestAgyProcessNames(t *testing.T) {
	for args, want := range map[string]bool{
		"/opt/homebrew/Caskroom/antigravity-cli/1.5.26,58/antigravity -p hi": true,
		"/usr/local/bin/agy --mode plan":                                     true,
		"/bin/sh -c intercom hook agy Stop":                                  false,
		"/Applications/Antigravity.app/Contents/MacOS/Electron":              false,
	} {
		if isAgent(args, "agy") != want || exactAgent(args) != want {
			t.Errorf("%s: isAgent=%v exactAgent=%v, want %v", args, isAgent(args, "agy"), exactAgent(args), want)
		}
	}
	if isAgent("/usr/bin/claude", "agy") {
		t.Error("claude taken for agy")
	}
}
