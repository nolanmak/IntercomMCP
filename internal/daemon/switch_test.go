package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func sw(d *Daemon, sid, target string) *sockapi.Response {
	return d.handle(sockapi.Request{Op: sockapi.OpSwitch, Caller: sockapi.Caller{SessionID: sid}, Target: target})
}

func TestSwitchSetShowClear(t *testing.T) {
	d, _ := newTestDaemon(t)
	event(t, d, "claude", "SessionStart", "cl-1", 4321, nil)
	if r := sw(d, "cl-1", "codex"); !r.OK || r.Address != "codex" {
		t.Fatalf("set: %+v", r)
	}
	if r := sw(d, "cl-1", ""); r.Address != "codex" {
		t.Fatalf("show: %+v", r)
	}
	if r := sw(d, "cl-1", "claude"); !r.OK || r.Address != "" {
		t.Fatalf("switching to the own agent clears: %+v", r)
	}
	sw(d, "cl-1", "google")
	if r := sw(d, "cl-1", "back"); !r.OK || r.Address != "" {
		t.Fatalf("back clears: %+v", r)
	}
	if r := sw(d, "cl-1", "gpt"); r.OK || r.Code != "bad_target" {
		t.Fatalf("bad target: %+v", r)
	}
	if r := sw(d, "", "codex"); r.OK || r.Code != "no_session" {
		t.Fatalf("no session: %+v", r)
	}
	event(t, d, "codex", "SessionStart", "cx-1", 5555, nil)
	if r := sw(d, "cx-1", "claude"); !r.OK || r.Address != "claude" {
		t.Fatalf("codex sessions can switch (S10: additionalContext works): %+v", r)
	}
	event(t, d, "opencode", "SessionStart", "oc-1", 6666, nil)
	if r := sw(d, "oc-1", "claude"); r.OK || r.Code != "unsupported" {
		t.Fatalf("opencode has no prompt hook: %+v", r)
	}
}

// The prompt hook is told to forward only the user's own typed messages.
func TestSwitchHookEligibility(t *testing.T) {
	d, _ := setup2(t)
	sw(d, "aaaa1111", "codex")
	prompt := func(p string) *sockapi.Response {
		b, _ := json.Marshal(map[string]any{"session_id": "aaaa1111", "cwd": "/tmp/aaaa1111", "prompt": p})
		return d.handle(sockapi.Request{Op: sockapi.OpSessionEvent, Agent: "claude", Event: "UserPromptSubmit", Payload: b})
	}
	if r := prompt("what is wrong with calc.py"); r.Switch != "codex" {
		t.Fatalf("typed message should be forwarded: %+v", r)
	}
	event(t, d, "claude", "Stop", "aaaa1111", 0, nil)
	if r := prompt("/switch back"); r.Switch != "" {
		t.Fatal("/switch commands are handled by the slash command")
	}
	event(t, d, "claude", "Stop", "aaaa1111", 0, nil)
	if r := prompt("$switch back"); r.Switch != "" {
		t.Fatal("$switch (Codex) is handled by the hook itself")
	}
	event(t, d, "claude", "Stop", "aaaa1111", 0, nil)
	if r := prompt("<intercom-message id=\"msg_X\" from=\"a/b/c\">hi</intercom-message>"); r.Switch != "" {
		t.Fatal("intercom deliveries are never forwarded")
	}
	event(t, d, "claude", "Stop", "aaaa1111", 0, nil)
	// Our own hand-over: a message is in flight and its turn hasn't started.
	send(t, d, "bbbb2222", "aaaa1111", "from codex")
	d.mu.Lock()
	m := d.nextDeliverable(d.sessions["aaaa1111"])
	d.handOver(d.sessions["aaaa1111"], m, false)
	d.mu.Unlock()
	if r := prompt("from codex"); r.Switch != "" {
		t.Fatal("a handed-over message is not forwarded")
	}
}

// Hooks registered twice fire two UserPromptSubmit events for one prompt; only
// one may forward it, or the target gets the message twice (seen live).
func TestSwitchDuplicatePromptForwardsOnce(t *testing.T) {
	d, _ := setup2(t)
	sw(d, "aaaa1111", "codex")
	at := time.Now().UnixNano()
	fire := func(ht int64) string {
		b, _ := json.Marshal(map[string]any{"session_id": "aaaa1111", "cwd": "/tmp/aaaa1111", "prompt": "continue"})
		return d.handle(sockapi.Request{Op: sockapi.OpSessionEvent, Agent: "claude", Event: "UserPromptSubmit", Payload: b, HookTime: ht}).Switch
	}
	first, second := fire(at), fire(at+50_000)
	if first != "codex" || second != "" {
		t.Fatalf("first=%q second=%q", first, second)
	}
}
