package daemon

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func TestNormalizeGeminiEvents(t *testing.T) {
	ev, p := normalizeEvent("gemini", "AfterAgent", []byte(`{"session_id":"g1","prompt_response":"done"}`))
	var m map[string]any
	_ = json.Unmarshal(p, &m)
	if ev != "Stop" || m["last_assistant_message"] != "done" {
		t.Fatalf("got %s %s", ev, p)
	}
	if ev, _ := normalizeEvent("gemini", "BeforeAgent", nil); ev != "UserPromptSubmit" {
		t.Fatal(ev)
	}
	if ev, _ := normalizeEvent("claude", "Stop", nil); ev != "Stop" {
		t.Fatal(ev)
	}
}

func TestOpencodeResult(t *testing.T) {
	out := `{"type":"step_start","sessionID":"s","part":{"messageID":"m1"}}
{"type":"text","sessionID":"s","part":{"messageID":"m1","type":"text","text":"thinking about it"}}
{"type":"text","sessionID":"s","part":{"messageID":"m2","type":"text","text":"HEL"}}
{"type":"text","sessionID":"s","part":{"messageID":"m2","type":"text","text":"LO"}}
{"type":"step_finish","sessionID":"s","part":{"messageID":"m2"}}`
	if got := opencodeResult([]byte(out)); got != "HELLO" {
		t.Fatalf("got %q", got)
	}
}

func TestPermissionMapping(t *testing.T) {
	for _, a := range AgentNames() {
		for _, mode := range []string{"default", "edits", "bypass"} {
			if _, err := permissionArgs(a, mode); err != nil {
				t.Errorf("%s/%s: %v", a, mode, err)
			}
		}
	}
	if _, err := permissionArgs("gemini", "yolo"); err == nil {
		t.Fatal("unknown mode must fail closed")
	}
}

func TestHeadlessCommands(t *testing.T) {
	for _, a := range AgentNames() {
		h, err := headlessCommand(&Session{SessionID: "id-1", Agent: a}, false, nil, "hi")
		if err != nil {
			t.Fatalf("%s: %v", a, err)
		}
		args := strings.Join(h.cmd.Args, " ")
		if !strings.Contains(args, "id-1") || !strings.Contains(args, "hi") {
			t.Errorf("%s resume args: %s", a, args)
		}
		h.cleanup()
	}
}

func TestGeminiHeadlessJSONFallback(t *testing.T) {
	for _, spawn := range []bool{false, true} {
		h, err := headlessCommand(&Session{SessionID: "gem-1", Agent: "gemini"}, spawn, nil, "hello")
		if err != nil {
			t.Fatal(err)
		}
		sessionFlag := "--resume"
		if spawn {
			sessionFlag = "--session-id"
		}
		want := "-p hello -o json " + sessionFlag + " gem-1"
		if got := strings.Join(h.cmd.Args[1:], " "); got != want {
			t.Errorf("Gemini arguments = %q, want %q", got, want)
		}
		if got := h.result([]byte(`{"response":"done"}`)); got != "done" {
			t.Errorf("Gemini reply = %q, want done", got)
		}
	}
}

// Gemini fires BeforeAgent again for a stop-hook continuation, so the
// hand-over must not count as the turn start (else the repeat ends the turn).
func TestGeminiStopHookDelivery(t *testing.T) {
	d, _ := newTestDaemon(t)
	gev := func(name string, extra map[string]any) *sockapi.Response {
		p := map[string]any{"session_id": "gem1", "cwd": "/tmp/gem"}
		for k, v := range extra {
			p[k] = v
		}
		b, _ := json.Marshal(p)
		return d.handle(sockapi.Request{Op: sockapi.OpSessionEvent, Agent: "gemini", Event: name, Payload: b})
	}
	gev("SessionStart", nil)
	event(t, d, "claude", "SessionStart", "aaaa1111", 0, nil)
	gev("BeforeAgent", nil)
	id := send(t, d, "aaaa1111", "gem", "hello gemini").Message.ID
	r := gev("AfterAgent", map[string]any{"prompt_response": "human turn done"})
	if r.Block == "" {
		t.Fatalf("expected stop-hook block, got %+v", r)
	}
	d.handle(sockapi.Request{Op: sockapi.OpPrinted, ID: r.BlockID})
	gev("BeforeAgent", nil) // continuation turn start
	gev("AfterAgent", map[string]any{"prompt_response": "hi claude", "stop_hook_active": true})
	if st := status(d, id); st.Status != protocol.StReplied || !strings.Contains(st.Reply, "hi claude") {
		t.Fatalf("got %+v", st)
	}
}

// OpenCode has no stop-hook; it is reached by its plugin's subscription (push).
func TestOpencodeAdapters(t *testing.T) {
	d, _ := newTestDaemon(t)
	var queued []string
	d.runOpencodeQueue = func(url, pw, sid, text string) error { queued = append(queued, url+"|"+sid); return nil }
	b, _ := json.Marshal(map[string]any{"session_id": "ses_1", "cwd": "/tmp/oc"})
	d.handle(sockapi.Request{Op: sockapi.OpSessionEvent, Agent: "opencode", Event: "SessionStart", Payload: b, Caller: sockapi.Caller{AgentPID: 4242}})
	d.mu.Lock()
	ad := d.availableAdapters(d.sessions["ses_1"])
	d.mu.Unlock()
	for _, a := range ad {
		if a == "stop-hook" {
			t.Fatalf("opencode must not offer stop-hook: %v", ad)
		}
	}
	d.mu.Lock()
	d.sessions["ses_1"].AgentURL = "http://127.0.0.1:9"
	d.mu.Unlock()
	event(t, d, "claude", "SessionStart", "aaaa1111", 0, nil)
	send(t, d, "aaaa1111", "oc", "hello opencode")
	d.mu.Lock()
	d.deliverAll()
	d.mu.Unlock()
	if len(queued) != 1 || queued[0] != "http://127.0.0.1:9|ses_1" {
		t.Fatalf("queued=%v", queued)
	}
}
