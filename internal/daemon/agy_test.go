package daemon

import (
	"strings"
	"testing"
)

func TestAgyHeadlessCommands(t *testing.T) {
	perm, err := permissionArgs("agy", "default")
	joined := strings.Join(perm, " ")
	// Read-only: plan mode, plus read-only shell commands allowed so agy can
	// look around (headless agy auto-denies every unlisted command; seen live).
	if err != nil || !strings.HasPrefix(joined, "--mode plan --settings ") || !strings.Contains(joined, `command(cat)`) ||
		strings.Contains(joined, "command(rm)") || strings.Contains(joined, "command(git push)") {
		t.Fatalf("default perm %v %v", perm, err)
	}
	if p, _ := permissionArgs("agy", "bypass"); strings.Join(p, " ") != "--dangerously-skip-permissions" {
		t.Fatalf("bypass %v", p)
	}
	h, err := headlessCommand(&Session{SessionID: "pending-1", Agent: "agy"}, true, perm, "hi there")
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(h.cmd.Args, " ")
	if !strings.Contains(args, "-p hi there") || !strings.Contains(args, "--output-format json") || strings.Contains(args, "--conversation") {
		t.Fatalf("spawn args %s", args)
	}
	h, _ = headlessCommand(&Session{SessionID: "conv-9", Agent: "agy"}, false, perm, "again")
	if !strings.Contains(strings.Join(h.cmd.Args, " "), "--conversation conv-9") {
		t.Fatalf("resume args %v", h.cmd.Args)
	}
	ok := readFixture(t, "agy", "ok.json")
	if got := h.result(ok); got != "DONE" {
		t.Fatalf("reply %q", got)
	}
	if id := h.idFromLine(ok); id != "0be75a34-7b84-4d58-8a1a-8c72a65f3f4b" {
		t.Fatalf("id %q", id)
	}
	if got := h.result(readFixture(t, "agy", "error.json")); got != "" {
		t.Fatalf("error run must give no text, got %q", got)
	}
}

func TestAgyIsLocalOnlyAndHeadless(t *testing.T) {
	p := profile("agy")
	if p.stopHook || p.streams || p.visibleSpawn || p.promptHook || p.spawnIDKnown {
		t.Fatalf("%+v", p)
	}
	d, _ := newTestDaemon(t)
	d.mu.Lock()
	d.register("agy", "conv-1", "/tmp/x", "spawned")
	d.register("claude", "c-1", "/tmp/y", "interactive")
	d.mu.Unlock()
	infos := d.SnapshotSessions()
	for _, i := range infos {
		if i.Agent == "agy" {
			t.Fatal("agy sessions must not be synced to the hub")
		}
	}
	if !strings.Contains(footerFor("agy"), "sent back automatically") || strings.Contains(footerFor("agy"), "reply` tool") {
		t.Fatalf("agy footer: %q", footerFor("agy"))
	}
	if !strings.Contains(footerFor("claude"), "reply") {
		t.Fatalf("claude footer: %q", footerFor("claude"))
	}
}
