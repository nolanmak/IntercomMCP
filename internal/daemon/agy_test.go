package daemon

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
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
	if !strings.Contains(args, "-p hi there") || !strings.Contains(args, "--output-format stream-json") || strings.Contains(args, "--conversation") {
		t.Fatalf("spawn args %s", args)
	}
	h, _ = headlessCommand(&Session{SessionID: "conv-9", Agent: "agy"}, false, perm, "again")
	if !strings.Contains(strings.Join(h.cmd.Args, " "), "--conversation conv-9") {
		t.Fatalf("resume args %v", h.cmd.Args)
	}
	ok := readFixture(t, "agy", "tool.jsonl")
	if got := h.result(ok); got != "AGY-DONE" {
		t.Fatalf("reply %q", got)
	}
	// The first line already names the conversation, so watch events carry the real session id.
	first, _, _ := bytes.Cut(ok, []byte("\n"))
	if id := h.idFromLine(first); id != "0be75a34-7b84-4d58-8a1a-8c72a65f3f4b" {
		t.Fatalf("id %q", id)
	}
	// A failed resume names an id that doesn't exist, a refused tool ends with an empty reply, and a
	// run cut off before its result has none.
	for name, out := range map[string][]byte{
		"error": readFixture(t, "agy", "error.jsonl"), "denied": readFixture(t, "agy", "denied.jsonl"), "cut off": ok[:len(ok)/2],
	} {
		if got := h.result(out); got != "" {
			t.Fatalf("%s run must give no text, got %q", name, got)
		}
	}
}

func TestAgyIsLocalOnly(t *testing.T) {
	p := profile("agy")
	if !p.stopHook || !p.streams || p.visibleSpawn || p.promptHook || p.spawnIDKnown {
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

func TestAgyNormalizer(t *testing.T) {
	collect := func(file string) string {
		n := newNormalizer("agy")
		var out []string
		for _, l := range strings.Split(strings.TrimSpace(string(readFixture(t, "agy", file))), "\n") {
			for _, e := range n.line([]byte(l)) {
				out = append(out, e.Kind+"|"+e.Tool+"|"+trunc(strings.Join(strings.Fields(e.Text), " "), 90))
			}
		}
		if n.dropped != 0 {
			t.Errorf("%s: dropped %d lines", file, n.dropped)
		}
		return strings.Join(out, ";")
	}
	if got, want := collect("tool.jsonl"), `run.tool|run_command|{"CommandLine":"echo FIXTURE-ECHO"};`+
		`run.tool_result|run_command|Command exited with code 0. Command output: FIXTURE-ECHO;run.text||AGY-DONE`; got != want {
		t.Errorf("tool run:\n got %s\nwant %s", got, want)
	}
	if got := collect("denied.jsonl"); !strings.HasPrefix(got, `run.tool|run_command|{"CommandLine":"ls -la"};run.tool_result|run_command|permission check failed`) {
		t.Errorf("a refused tool must show why: %s", got)
	}
	n := newNormalizer("agy")
	n.line([]byte(`{"event":"brand_new"}`))
	n.line([]byte(`not json`))
	if n.dropped != 2 {
		t.Errorf("dropped=%d", n.dropped)
	}
}

// agyEvent sends a hook payload as agy 1.5.26 does (S8).
func agyEvent(t *testing.T, d *Daemon, ev string, extra map[string]any) *sockapi.Response {
	t.Helper()
	p := map[string]any{"hookEventName": ev, "conversationId": "conv-1", "rootConversationId": "conv-1", "cwd": "/tmp/agywork", "transcriptPath": ""}
	for k, v := range extra {
		p[k] = v
	}
	b, _ := json.Marshal(p)
	return d.handleSessionEvent(sockapi.Request{Agent: "agy", Event: ev, Payload: b})
}

func TestLiveAgySessionReceivesAtTurnEndAndReplies(t *testing.T) {
	d, _ := newTestDaemon(t)
	event(t, d, "claude", "SessionStart", "aaaa1111", 0, nil)
	agyEvent(t, d, "SessionStart", nil)
	se := d.sessions["conv-1"]
	if se == nil || se.Name != "agywork" || se.Agent != "agy" || se.State != StateIdle {
		t.Fatalf("session: %+v", se)
	}
	agyEvent(t, d, "PreInvocation", map[string]any{"invocationNum": 0, "lastUserInput": "hi"})
	if se.State != StateBusy {
		t.Fatalf("turn start: %s", se.State)
	}
	id := send(t, d, "aaaa1111", "agywork", "hello agy").Message.ID
	r := agyEvent(t, d, "Stop", map[string]any{"terminationReason": "NO_TOOL_CALL", "fullyIdle": true})
	if !strings.Contains(r.Block, "hello agy") {
		t.Fatalf("expected the message at turn end, got %+v", r)
	}
	d.handle(sockapi.Request{Op: sockapi.OpPrinted, ID: r.BlockID})
	// The continuation is another model call in the same turn, not a new turn: it must not end the
	// message without a reply.
	agyEvent(t, d, "PreInvocation", map[string]any{"invocationNum": 1, "lastUserInput": "hi"})
	if st := status(d, id); st.Status != protocol.StDelivered {
		t.Fatalf("after continuation start: %+v", st)
	}
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(path, readFixture(t, "agy", "transcript.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	agyEvent(t, d, "Stop", map[string]any{"transcriptPath": path})
	if st := status(d, id); st.Status != protocol.StReplied || !strings.Contains(st.Reply, "S8-CONTINUED") {
		t.Fatalf("want the final text as the reply, got %+v", st)
	}
	if se.State != StateIdle {
		t.Fatalf("turn end: %s", se.State)
	}
}

// Subagents fire the same hooks with their own conversation id; they are not sessions.
func TestAgySubagentHooksAreIgnored(t *testing.T) {
	d, _ := newTestDaemon(t)
	agyEvent(t, d, "SessionStart", nil)
	agyEvent(t, d, "PreInvocation", map[string]any{"invocationNum": 0})
	child := map[string]any{"conversationId": "child-1", "invocationNum": 0}
	for _, ev := range []string{"SessionStart", "PreInvocation", "Stop"} {
		agyEvent(t, d, ev, child)
	}
	if se := d.sessions["conv-1"]; d.sessions["child-1"] != nil || se == nil || se.State != StateBusy {
		t.Fatalf("subagent changed sessions: %+v", d.sessions)
	}
}

func TestAgyTurnText(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) string {
		p := filepath.Join(dir, "t.jsonl")
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	full := string(readFixture(t, "agy", "transcript.jsonl"))
	if got := agyTurnText(write(full)); got != "S8-CONTINUED" {
		t.Errorf("got %q", got)
	}
	// Only the current turn counts: an old answer must not become the reply to a new prompt.
	if got := agyTurnText(write(full + `{"type":"USER_INPUT","content":"next"}` + "\n")); got != "" {
		t.Errorf("stale text %q", got)
	}
	// Long transcripts are read from the end.
	long := strings.Repeat(`{"type":"GENERIC","content":"`+strings.Repeat("x", 1000)+`"}`+"\n", 3000)
	if got := agyTurnText(write(long + full)); got != "S8-CONTINUED" {
		t.Errorf("long transcript %q", got)
	}
	for _, p := range []string{"", filepath.Join(dir, "missing"), write("not json\n")} {
		if got := agyTurnText(p); got != "" {
			t.Errorf("%q gave %q", p, got)
		}
	}
}

// agy ends a model turn while a command it put in the background still runs, then continues by
// itself when the command finishes. That is not the turn end: a message handed over there would get
// the answer to the earlier prompt as its reply (seen live).
func TestAgyStopWithBackgroundWorkIsNotATurnEnd(t *testing.T) {
	d, _ := newTestDaemon(t)
	event(t, d, "claude", "SessionStart", "aaaa1111", 0, nil)
	agyEvent(t, d, "SessionStart", nil)
	agyEvent(t, d, "PreInvocation", map[string]any{"invocationNum": 0})
	send(t, d, "aaaa1111", "agywork", "hello agy")
	if r := agyEvent(t, d, "Stop", map[string]any{"fullyIdle": false}); r.Block != "" || d.sessions["conv-1"].State != StateBusy {
		t.Fatalf("delivered into unfinished work: %+v, state %s", r, d.sessions["conv-1"].State)
	}
	if r := agyEvent(t, d, "Stop", map[string]any{"fullyIdle": true}); !strings.Contains(r.Block, "hello agy") {
		t.Fatalf("not delivered at the real turn end: %+v", r)
	}
}

// When that command finishes, agy starts model calls at 0 again. The message being answered must
// survive it.
func TestAgyWakeAfterBackgroundWorkKeepsTheMessage(t *testing.T) {
	d, _ := newTestDaemon(t)
	event(t, d, "claude", "SessionStart", "aaaa1111", 0, nil)
	agyEvent(t, d, "SessionStart", nil)
	agyEvent(t, d, "PreInvocation", map[string]any{"invocationNum": 0})
	id := send(t, d, "aaaa1111", "agywork", "run the tests").Message.ID
	r := agyEvent(t, d, "Stop", map[string]any{"fullyIdle": true})
	d.handle(sockapi.Request{Op: sockapi.OpPrinted, ID: r.BlockID})
	agyEvent(t, d, "PreInvocation", map[string]any{"invocationNum": 1})
	agyEvent(t, d, "Stop", map[string]any{"fullyIdle": false})
	agyEvent(t, d, "PreInvocation", map[string]any{"invocationNum": 0})
	if st := status(d, id); st.Status != protocol.StDelivered {
		t.Fatalf("waking up ended the message: %+v", st)
	}
	path := filepath.Join(t.TempDir(), "t.jsonl")
	_ = os.WriteFile(path, readFixture(t, "agy", "transcript.jsonl"), 0o600)
	agyEvent(t, d, "Stop", map[string]any{"fullyIdle": true, "transcriptPath": path})
	if st := status(d, id); st.Status != protocol.StReplied {
		t.Fatalf("want a reply, got %+v", st)
	}
	// Only the first start after a pause is a wake-up.
	agyEvent(t, d, "PreInvocation", map[string]any{"invocationNum": 0})
	if s := d.sessions["conv-1"].State; s != StateBusy {
		t.Fatalf("next turn: %s", s)
	}
}
