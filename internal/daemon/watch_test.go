package daemon

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func kinds(evs []sockapi.WatchEvent, msgID string) []string {
	var out []string
	for _, e := range evs {
		if msgID == "" || e.MsgID == msgID {
			out = append(out, e.Kind+"@"+e.Session)
		}
	}
	return out
}

func TestWatchEventTruncation(t *testing.T) {
	r := newWatchRing(10, 10)
	long := strings.Repeat("é", 3000) // 6000 bytes
	r.emit(sockapi.WatchEvent{Kind: "run.text", Text: long})
	ev := r.snapshot()[0]
	if len(ev.Text) > eventTextMax || !strings.HasSuffix(ev.Text, "…[truncated]") || !utf8.ValidString(ev.Text) {
		t.Fatalf("len=%d valid=%v tail=%q", len(ev.Text), utf8.ValidString(ev.Text), ev.Text[len(ev.Text)-20:])
	}
	if ev.Seq != 1 || ev.TS == "" {
		t.Fatalf("seq=%d ts=%q", ev.Seq, ev.TS)
	}
}

func TestRingKeepsNewest(t *testing.T) {
	r := newWatchRing(3, 10)
	for i := 0; i < 5; i++ {
		r.emit(sockapi.WatchEvent{Kind: "run.text"})
	}
	s := r.snapshot()
	if len(s) != 3 || s[0].Seq != 3 || s[2].Seq != 5 {
		t.Fatalf("%+v", s)
	}
}

// Local round trip: each side's events, in order (§7.12).
func TestLocalMessageEvents(t *testing.T) {
	d, _ := setup2(t)
	id := send(t, d, "aaaa1111", "bbbb2222", "say pong").Message.ID
	d.mu.Lock()
	d.deliverAll()
	d.mu.Unlock()
	event(t, d, "codex", "UserPromptSubmit", "bbbb2222", 0, nil)
	event(t, d, "codex", "Stop", "bbbb2222", 0, map[string]any{"last_assistant_message": "pong"})
	got := strings.Join(kinds(d.ring.snapshot(), id), ",")
	if got != "msg.sent@aaaa1111,msg.received@bbbb2222,reply.sent@bbbb2222,reply.received@aaaa1111" {
		t.Fatalf("prompt events: %s", got)
	}
	var reply []string
	for _, e := range d.ring.snapshot() {
		if strings.HasPrefix(e.Kind, "reply.") {
			reply = append(reply, e.Kind+"@"+e.Session)
			if !strings.Contains(e.Text, "pong") {
				t.Errorf("reply text %q", e.Text)
			}
		}
	}
	if strings.Join(reply, ",") != "reply.sent@bbbb2222,reply.received@aaaa1111" {
		t.Fatalf("reply events: %v", reply)
	}
}

func TestMsgFailedEvents(t *testing.T) {
	d, _ := setup2(t)
	id := send(t, d, "aaaa1111", "bbbb2222", "q").Message.ID
	d.handle(sockapi.Request{Op: sockapi.OpForget, Name: "bbbb2222"})
	var failed []string
	for _, e := range d.ring.snapshot() {
		if e.Kind == "msg.failed" && e.MsgID == id {
			failed = append(failed, e.Session+":"+e.Detail)
		}
	}
	if len(failed) != 2 {
		t.Fatalf("want a msg.failed for each side, got %v", failed)
	}
}

// A local headless spawn emits the §7.12 order, using a fake claude that
// prints a recorded stream.
func TestHeadlessSpawnEventOrder(t *testing.T) {
	d, _ := newTestDaemon(t)
	d.startHeadless = startHeadlessRun
	root := t.TempDir()
	home := os.Getenv("INTERCOM_HOME")
	if err := os.WriteFile(filepath.Join(home, "policy.toml"), []byte("spawn_roots = [\""+root+"\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(t.TempDir(), "claude")
	fixture, _ := filepath.Abs(filepath.Join("testdata", "claude", "denied.jsonl"))
	if err := os.WriteFile(fake, []byte("#!/bin/sh\ncat '"+fixture+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INTERCOM_CLAUDE_BIN", fake)
	r := d.handle(sockapi.Request{Op: sockapi.OpSend, To: "", Prompt: "touch a file", Spawn: &protocol.Spawn{Agent: "claude", Cwd: root}})
	if !r.OK {
		t.Fatalf("send: %+v", r)
	}
	id := r.Message.ID
	d.mu.Lock()
	d.deliverAll()
	d.mu.Unlock()
	d.waitTerminal(id, 10*time.Second)
	var got []string
	for _, e := range d.ring.snapshot() {
		if e.MsgID == id {
			got = append(got, e.Kind)
		}
	}
	want := "msg.sent,session.spawned,msg.received,run.started,run.tool,run.tool_result,run.text,run.ended,reply.sent,reply.received"
	if strings.Join(got, ",") != want {
		t.Fatalf("got  %s\nwant %s", strings.Join(got, ","), want)
	}
	for _, e := range d.ring.snapshot() {
		if e.Kind == "run.tool_result" && e.Tool != "Bash" {
			t.Errorf("tool_result should carry the tool name from the earlier tool_use, got %q", e.Tool)
		}
		if e.Kind == "run.ended" && e.Detail != "ok" {
			t.Errorf("run.ended detail %q", e.Detail)
		}
	}
}

func TestNormalizers(t *testing.T) {
	collect := func(agent, file string) ([]sockapi.WatchEvent, int) {
		n := newNormalizer(agent)
		var out []sockapi.WatchEvent
		for _, l := range strings.Split(strings.TrimSpace(string(readFixture(t, agent, file))), "\n") {
			out = append(out, n.line([]byte(l))...)
		}
		return out, n.dropped
	}
	evs, _ := collect("claude", "denied.jsonl")
	var c []string
	for _, e := range evs {
		c = append(c, e.Kind+"|"+e.Tool+"|"+trunc(e.Text, 12))
	}
	if strings.Join(c, ";") != "run.tool|Bash|{\"command\":\"…;run.tool_result|Bash|touch in '/t…;run.text||DENIED" {
		t.Fatalf("claude: %v", c)
	}
	evs, _ = collect("codex", "exec-tool.jsonl")
	c = nil
	for _, e := range evs {
		c = append(c, e.Kind+"|"+e.Tool+"|"+strings.TrimSpace(e.Text))
	}
	if !strings.Contains(strings.Join(c, ";"), "run.tool|shell|/bin/zsh -lc 'echo FIXTURE-ECHO';run.tool_result|shell|FIXTURE-ECHO;run.text||CODEX-DONE") {
		t.Fatalf("codex: %v", c)
	}
	n := newNormalizer("claude")
	n.line([]byte(`{"type":"brand_new_event"}`))
	n.line([]byte(`not json`))
	if n.dropped != 2 {
		t.Fatalf("dropped=%d", n.dropped)
	}
}

// watchClient opens a watch over an in-memory pipe and returns a frame reader.
func watchClient(t *testing.T, d *Daemon, req sockapi.Request) (func() map[string]any, net.Conn) {
	t.Helper()
	srv, cli := net.Pipe()
	go d.serveWatch(srv, req)
	r := bufio.NewReader(cli)
	return func() map[string]any {
		_ = cli.SetReadDeadline(time.Now().Add(3 * time.Second))
		line, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		var m map[string]any
		_ = json.Unmarshal(line, &m)
		return m
	}, cli
}

func TestWatchHelloBackfillAndFilters(t *testing.T) {
	d, _ := setup2(t)
	d.ring.emit(sockapi.WatchEvent{Kind: "run.text", SessionID: "aaaa1111", Thread: "t1", Text: "one"})
	d.ring.emit(sockapi.WatchEvent{Kind: "run.text", SessionID: "bbbb2222", Thread: "t2", Text: "two"})
	next, conn := watchClient(t, d, sockapi.Request{Op: sockapi.OpWatch, Session: "aaaa1111"})
	defer conn.Close()
	h := next()
	if h["kind"] != "watch.hello" || h["boot_id"] == "" || h["boot_id"] != d.ring.bootID {
		t.Fatalf("hello: %v", h)
	}
	if e := next(); e["text"] != "one" {
		t.Fatalf("backfill: %v", e)
	}
	d.ring.emit(sockapi.WatchEvent{Kind: "run.text", SessionID: "bbbb2222", Text: "other"})
	d.ring.emit(sockapi.WatchEvent{Kind: "run.text", SessionID: "aaaa1111", Text: "live"})
	if e := next(); e["text"] != "live" {
		t.Fatalf("live: %v", e)
	}
	// thread filter + after_seq
	next2, c2 := watchClient(t, d, sockapi.Request{Op: sockapi.OpWatch, Thread: "t2", AfterSeq: 1, BootID: d.ring.bootID})
	defer c2.Close()
	next2()
	if e := next2(); e["text"] != "two" {
		t.Fatalf("thread: %v", e)
	}
	// a different boot id ignores after_seq
	next3, c3 := watchClient(t, d, sockapi.Request{Op: sockapi.OpWatch, AfterSeq: 99, BootID: "old-boot"})
	defer c3.Close()
	next3()
	if e := next3(); e["text"] != "one" {
		t.Fatalf("boot mismatch should backfill all: %v", e)
	}
	// unknown session is an error response
	next4, c4 := watchClient(t, d, sockapi.Request{Op: sockapi.OpWatch, Session: "nope"})
	defer c4.Close()
	if e := next4(); e["error"] == nil {
		t.Fatalf("want error, got %v", e)
	}
}

func TestWatchGapAndDropped(t *testing.T) {
	d, _ := setup2(t)
	d.ring = newWatchRing(2, 2)
	for i := 0; i < 5; i++ {
		d.ring.emit(sockapi.WatchEvent{Kind: "run.text"})
	}
	next, conn := watchClient(t, d, sockapi.Request{Op: sockapi.OpWatch, AfterSeq: 1, BootID: d.ring.bootID})
	defer conn.Close()
	next()
	if e := next(); e["kind"] != "watch.gap" {
		t.Fatalf("want gap, got %v", e)
	}
	next()
	next() // the two ring events
	// Flood while the client is not reading: the buffer (2) drops the oldest.
	for i := 0; i < 6; i++ {
		d.ring.emit(sockapi.WatchEvent{Kind: "run.text"})
	}
	time.Sleep(100 * time.Millisecond)
	var sawDropped bool
	for i := 0; i < 3; i++ {
		if e := next(); e["kind"] == "watch.dropped" {
			sawDropped = true
		}
	}
	if !sawDropped {
		t.Fatal("want a watch.dropped frame")
	}
}

// The --session filter follows a re-key (alias map).
func TestWatchFollowsRekey(t *testing.T) {
	d, _ := newTestDaemon(t)
	d.mu.Lock()
	d.register("codex", "pending-abc", "/tmp/x", "spawned")
	d.mu.Unlock()
	d.ring.emit(sockapi.WatchEvent{Kind: "session.spawned", SessionID: "pending-abc"})
	d.rekeySession("pending-abc", "thread-1")
	ids := d.ring.idsFor("thread-1")
	if !ids["pending-abc"] || !ids["thread-1"] {
		t.Fatalf("aliases: %v", ids)
	}
}
