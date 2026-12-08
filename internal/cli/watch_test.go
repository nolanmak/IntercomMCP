package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func ev(seq int64, sid, kind, text string) *sockapi.WatchEvent {
	return &sockapi.WatchEvent{Seq: seq, TS: "2026-12-08T20:01:02.000Z", SessionID: sid, Session: "s-" + sid, Agent: "codex", Kind: kind, MsgID: "m1", Text: text}
}

func newTestRenderer(full bool) (*watchRenderer, *bytes.Buffer) {
	var b bytes.Buffer
	r := &watchRenderer{w: &b, width: 60, full: full, loc: time.UTC}
	return r, &b
}

func TestRenderGlyphsAndControl(t *testing.T) {
	r, b := newTestRenderer(false)
	now := time.Now()
	r.handle(&sockapi.WatchEvent{Kind: "watch.hello", BootID: "b1"}, now)
	r.handle(ev(1, "a", "msg.sent", "review this"), now)
	tool := ev(2, "a", "run.tool", "ls -la")
	tool.Tool = "shell"
	r.handle(tool, now)
	failed := ev(3, "a", "msg.failed", "")
	failed.Detail = "session_gone"
	r.handle(failed, now)
	r.handle(&sockapi.WatchEvent{Kind: "watch.dropped", Detail: "7"}, now)
	r.handle(&sockapi.WatchEvent{Kind: "watch.gap"}, now)
	out := b.String()
	for _, want := range []string{"20:01:02 s-a (codex) → review this", "⚙ shell: ls -la", "✗ session_gone", "-- dropped 7 events --", "-- gap: older events no longer held --"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b[") {
		t.Error("no color expected")
	}
}

func TestRenderJoinsRunTextAndHoldsWatermark(t *testing.T) {
	r, b := newTestRenderer(false)
	now := time.Now()
	r.handle(ev(1, "a", "run.text", "Hel"), now)
	r.handle(ev(2, "b", "msg.sent", "other session"), now) // other session prints; text still pending
	r.handle(ev(3, "a", "run.text", "lo"), now)
	if r.watermark() != 0 {
		t.Fatalf("pending text at seq 1 must hold the watermark at 0, got %d", r.watermark())
	}
	r.handle(ev(4, "a", "run.ended", ""), now)
	out := b.String()
	if !strings.Contains(out, "· Hello") || strings.Count(out, "·") != 1 {
		t.Fatalf("join failed:\n%s", out)
	}
	if r.watermark() != 4 {
		t.Fatalf("watermark %d", r.watermark())
	}
	r.handle(ev(5, "a", "run.text", "late"), now)
	r.tick(now.Add(2 * time.Second))
	if !strings.Contains(b.String(), "· late") {
		t.Fatal("idle flush after 1s")
	}
}

func TestRenderNewlinesWidthAndFull(t *testing.T) {
	r, b := newTestRenderer(false)
	r.handle(ev(1, "a", "msg.sent", "line1\nline2 "+strings.Repeat("x", 200)), time.Now())
	line := strings.TrimRight(b.String(), "\n")
	if !strings.Contains(line, "line1↵line2") || len([]rune(line)) > 60 {
		t.Fatalf("got %q (%d runes)", line, len([]rune(line)))
	}
	r2, b2 := newTestRenderer(true)
	r2.handle(ev(1, "a", "msg.sent", strings.Repeat("y", 200)), time.Now())
	if !strings.Contains(b2.String(), strings.Repeat("y", 200)) {
		t.Fatal("--full must not cut to width")
	}
}

func TestRenderRestartAndSkipPrinted(t *testing.T) {
	r, b := newTestRenderer(false)
	now := time.Now()
	r.handle(&sockapi.WatchEvent{Kind: "watch.hello", BootID: "b1"}, now)
	r.handle(ev(5, "a", "msg.sent", "x"), now)
	r.handle(&sockapi.WatchEvent{Kind: "watch.hello", BootID: "b1"}, now) // reconnect, same daemon
	r.handle(ev(5, "a", "msg.sent", "x"), now)                            // re-sent by backfill: skip
	if strings.Count(b.String(), "→ x") != 1 {
		t.Fatalf("duplicate after reconnect:\n%s", b.String())
	}
	r.handle(&sockapi.WatchEvent{Kind: "watch.hello", BootID: "b2"}, now)
	if !strings.Contains(b.String(), "-- daemon restarted --") || r.watermark() != 0 {
		t.Fatalf("restart: %q wm=%d", b.String(), r.watermark())
	}
}

func TestRenderJSON(t *testing.T) {
	var b bytes.Buffer
	r := &watchRenderer{w: &b, json: true}
	r.handle(ev(1, "a", "msg.sent", "hi"), time.Now())
	if !strings.Contains(b.String(), `"kind":"msg.sent"`) {
		t.Fatal(b.String())
	}
}
