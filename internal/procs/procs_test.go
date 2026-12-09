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
