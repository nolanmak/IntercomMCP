package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// watchRenderer prints watch frames (spec §8.3 `watch`).
type watchRenderer struct {
	w     io.Writer
	color bool
	width int // 0 = no cut
	full  bool
	json  bool
	loc   *time.Location

	bootID  string
	printed int64 // highest seq printed or skipped
	pending *pendingText
}

// pendingText is run.text being joined for one (session, message).
type pendingText struct {
	ev       sockapi.WatchEvent
	firstSeq int64
	lastSeq  int64
	at       time.Time
}

var glyphs = map[string]string{
	"msg.sent": "→", "msg.received": "←", "reply.sent": "⇢", "reply.received": "⇠", "msg.failed": "✗",
	"session.spawned": "+", "run.started": "▶", "run.ended": "■", "run.text": "·", "run.tool": "⚙", "run.tool_result": "↳",
}

var agentColors = map[string]string{"claude": "33", "codex": "36", "gemini": "35", "opencode": "32", "cli": "37"}

// watermark is the highest seq such that every event received up to it has
// been printed; pending joined text holds it back (§8.3).
func (r *watchRenderer) watermark() int64 {
	if r.pending != nil {
		return r.pending.firstSeq - 1
	}
	return r.printed
}

func (r *watchRenderer) handle(ev *sockapi.WatchEvent, now time.Time) {
	if r.json {
		b, _ := json.Marshal(ev)
		fmt.Fprintln(r.w, string(b))
		return
	}
	switch ev.Kind {
	case "watch.hello":
		if r.bootID != "" && ev.BootID != r.bootID {
			r.flush()
			r.raw("-- daemon restarted --")
			r.printed = 0
		}
		r.bootID = ev.BootID
		return
	case "watch.dropped":
		r.raw("-- dropped " + ev.Detail + " events --")
		return
	case "watch.gap":
		r.raw("-- gap: older events no longer held --")
		return
	}
	if ev.Seq != 0 && ev.Seq <= r.printed && r.pending == nil {
		return // already shown before a reconnect
	}
	if r.pending != nil && ev.Seq != 0 && ev.Seq <= r.pending.lastSeq {
		return
	}
	if ev.Kind == "run.text" {
		if p := r.pending; p != nil && p.ev.SessionID == ev.SessionID && p.ev.MsgID == ev.MsgID {
			p.ev.Text += ev.Text
			p.lastSeq, p.at = ev.Seq, now
			return
		}
		r.flush()
		r.pending = &pendingText{ev: *ev, firstSeq: ev.Seq, lastSeq: ev.Seq, at: now}
		return
	}
	if p := r.pending; p != nil && p.ev.SessionID == ev.SessionID && p.ev.MsgID == ev.MsgID {
		r.flush()
	}
	r.line(ev)
	if r.pending == nil && ev.Seq > r.printed {
		r.printed = ev.Seq
	}
}

// tick flushes joined text after 1 s without a new piece.
func (r *watchRenderer) tick(now time.Time) {
	if r.pending != nil && now.Sub(r.pending.at) >= time.Second {
		r.flush()
	}
}

func (r *watchRenderer) flush() {
	p := r.pending
	if p == nil {
		return
	}
	r.pending = nil
	r.line(&p.ev)
	if p.lastSeq > r.printed {
		r.printed = p.lastSeq
	}
}

func (r *watchRenderer) raw(s string) { fmt.Fprintln(r.w, s) }

func (r *watchRenderer) line(ev *sockapi.WatchEvent) {
	ts := ev.TS
	if t, err := time.Parse(time.RFC3339Nano, ev.TS); err == nil {
		loc := r.loc
		if loc == nil {
			loc = time.Local
		}
		ts = t.In(loc).Format("15:04:05")
	}
	text := ev.Text
	switch ev.Kind {
	case "msg.failed", "session.spawned", "run.started", "run.ended":
		text = ev.Detail
	case "run.tool":
		text = ev.Tool + ": " + ev.Text
	}
	text = strings.ReplaceAll(strings.TrimRight(text, "\n"), "\n", "↵")
	who := ev.Session + " (" + ev.Agent + ")"
	s := fmt.Sprintf("%s %s %s %s", ts, who, glyphs[ev.Kind], text)
	if !r.full && r.width > 0 {
		if rs := []rune(s); len(rs) > r.width {
			s = string(rs[:r.width-1]) + "…"
		}
	}
	if r.color {
		c := agentColors[ev.Agent]
		if c == "" {
			c = "37"
		}
		s = "\x1b[" + c + "m" + s + "\x1b[0m"
	}
	fmt.Fprintln(r.w, s)
}

// cmdWatch runs `intercom watch` (§8.3): render frames, reconnect on errors.
func cmdWatch(args []string) int {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	session := fs.String("session", "", "only this session (name or @ref)")
	thread := fs.String("thread", "", "only this thread")
	noBack := fs.Bool("no-backfill", false, "don't show events from before the watch started")
	asJSON := fs.Bool("json", false, "print raw frames")
	full := fs.Bool("full", false, "don't cut lines to the terminal width")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	tty := term.IsTerminal(int(os.Stdout.Fd()))
	r := &watchRenderer{w: os.Stdout, json: *asJSON, full: *full, color: tty && os.Getenv("NO_COLOR") == ""}
	if tty {
		if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil {
			r.width = w
		}
	}
	first := true
	for {
		req := sockapi.Request{Session: *session, Thread: *thread, BootID: r.bootID, AfterSeq: r.watermark()}
		if first && *noBack {
			f := false
			req.Backfill = &f
		}
		wc, err := sockapi.Watch(req)
		if err != nil {
			fmt.Fprintln(os.Stderr, "watch:", err, "(retrying every 2s)")
			time.Sleep(2 * time.Second)
			continue
		}
		code, retry := watchLoop(wc, r)
		wc.Close()
		if !retry {
			return code
		}
		first = false
		fmt.Fprintln(os.Stderr, "watch: daemon connection closed (retrying every 2s)")
		time.Sleep(2 * time.Second)
	}
}

// watchLoop reads frames until the connection ends; it reports whether to retry.
func watchLoop(wc *sockapi.WatchConn, r *watchRenderer) (int, bool) {
	frames := make(chan *sockapi.WatchEvent)
	errc := make(chan error, 1)
	go func() {
		for {
			ev, err := wc.Next()
			if err != nil {
				errc <- err
				return
			}
			frames <- ev
		}
	}()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case ev := <-frames:
			r.handle(ev, time.Now())
		case now := <-tick.C:
			r.tick(now)
		case err := <-errc:
			r.flush()
			var refused *sockapi.ErrWatchRefused
			if errors.As(err, &refused) {
				fmt.Fprintln(os.Stderr, "watch:", refused.Msg)
				return 1, false
			}
			return 0, true
		}
	}
}
