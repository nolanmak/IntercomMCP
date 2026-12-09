package daemon

import (
	"os"
	"testing"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func TestSwitchSettingAndHandOver(t *testing.T) {
	d, _ := setup2(t)
	req := sockapi.Request{Op: sockapi.OpSwitch, To: "codex"}
	if r := d.handle(req); r.Code != "no_session" {
		t.Fatalf("terminal switch: %+v", r)
	}
	req.Caller.SessionID = "bbbb2222"
	if r := d.handle(req); r.Code != "unsupported_agent" {
		t.Fatalf("Codex switch without confirmed prompt hook: %+v", r)
	}
	req.Caller.SessionID = "aaaa1111"
	if r := d.handle(req); !r.OK || r.SwitchTo != "codex" {
		t.Fatalf("set switch: %+v", r)
	}
	req.To = ""
	if r := d.handle(req); !r.OK || r.SwitchTo != "codex" {
		t.Fatalf("show switch: %+v", r)
	}
	stored, err := d.st.loadSessions()
	if err != nil || stored["aaaa1111"].SwitchTo != "codex" {
		t.Fatalf("switch setting not persisted: %v", err)
	}

	se := d.sessions["aaaa1111"]
	se.InFlight = "msg_handover"
	if r := event(t, d, "claude", "UserPromptSubmit", se.SessionID, os.Getpid(), nil); r.SwitchTo != "" || !se.TurnStarted {
		t.Fatalf("hand-over must record the turn without forwarding: %+v", r)
	}
	if r := event(t, d, "claude", "UserPromptSubmit", se.SessionID, os.Getpid(), nil); r.SwitchTo != "codex" {
		t.Fatalf("ordinary turn must forward: %+v", r)
	}
	for _, target := range []string{"back", "claude"} {
		req.To = "codex"
		d.handle(req)
		req.To = target
		if r := d.handle(req); !r.OK || r.SwitchTo != "" {
			t.Fatalf("clear with %q: %+v", target, r)
		}
	}
}

func TestAskReusesLocalThreadAndKeepsReplyOutOfInbox(t *testing.T) {
	d, f := setup2(t)
	sender := d.sessions["aaaa1111"]
	sender.Cwd = t.TempDir()
	req := sockapi.Request{Op: sockapi.OpAsk, To: "codex", Prompt: "remember this", Caller: sockapi.Caller{SessionID: sender.SessionID}}
	ask := func() string {
		t.Helper()
		r := d.handle(req)
		if !r.OK || r.Message == nil {
			t.Fatalf("enqueue ask: %+v", r)
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.deliverAll()
		if len(f.headless) == 0 {
			t.Fatal("ask did not start a headless run")
		}
		se := d.sessions[f.headless[len(f.headless)-1]]
		if se.InFlight != r.Message.ID || se.Cwd != sender.Cwd {
			t.Fatalf("unexpected ask session: %+v", se)
		}
		d.turnEnded(se, "answer")
		se.State = StateDormant
		view := d.view(r.Message.ID)
		if view.Reply == "" || len(d.st.queryMsgs("dir='in' AND party=?", sender.SessionID)) != 0 {
			t.Fatalf("ask reply was lost or delivered into the caller session: %+v", view)
		}
		return se.SessionID
	}
	if r := d.handle(sockapi.Request{Op: sockapi.OpSwitch, Caller: req.Caller, To: "google"}); !r.OK {
		t.Fatalf("switch setup: %+v", r)
	}
	first := ask()
	d.rekeySession(first, "real-codex-id")
	req.Op = sockapi.OpSwitch
	req.Prompt = "what did I tell you?"
	if second := ask(); second != "real-codex-id" {
		t.Fatalf("follow-up started a different session: %s", second)
	}
	if sender.SwitchTo != "google" {
		t.Fatalf("one-shot switch changed the setting: %q", sender.SwitchTo)
	}
}

func TestAskChecksDeliveryPolicy(t *testing.T) {
	d, _ := setup2(t)
	sender := d.sessions["aaaa1111"]
	sender.Cwd = t.TempDir()
	req := sockapi.Request{Op: sockapi.OpAsk, To: "codex", Prompt: "hello", Caller: sockapi.Caller{SessionID: sender.SessionID}}
	writePolicy(t, "receive = false\n")
	if r := d.handle(req); r.Code != protocol.RejectedByPolicy {
		t.Fatalf("ask bypassed delivery policy: %+v", r)
	}
	writePolicy(t, "receive = true\n")
	r := d.handle(req)
	if !r.OK || r.Message == nil {
		t.Fatalf("local ask incorrectly required spawn_roots: %+v", r)
	}
	r = d.handle(sockapi.Request{Op: sockapi.OpSend, Caller: req.Caller, Prompt: req.Prompt,
		Spawn: &protocol.Spawn{Agent: "codex", Cwd: sender.Cwd}})
	if !r.OK || r.Message.Failure == nil || r.Message.Failure.Reason != protocol.RejectedByPolicy {
		t.Fatalf("plain send bypassed spawn_roots: %+v", r)
	}
}

func TestAsksQueuedBeforeFirstRunShareOneSpawn(t *testing.T) {
	d, f := setup2(t)
	sender := d.sessions["aaaa1111"]
	sender.Cwd = t.TempDir()
	req := sockapi.Request{Op: sockapi.OpAsk, To: "codex", Prompt: "first", Caller: sockapi.Caller{SessionID: sender.SessionID}}
	first := d.handle(req).Message
	req.Prompt = "second"
	second := d.handle(req).Message
	if first == nil || second == nil || first.SessionID != second.SessionID {
		t.Fatalf("asks should share a session: %+v and %+v", first, second)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deliverAll()
	se := d.sessions[first.SessionID]
	if len(f.headless) != 1 || se.InFlight != first.ID {
		t.Fatalf("initial prompt must start first: runs %v, in flight %q", f.headless, se.InFlight)
	}
}
