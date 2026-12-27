package daemon

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// Watch limits (§7.12). Variables so package tests can shrink them.
var (
	eventTextMax = 4096
	ringSize     = 5000
	watchBufSize = 1000
)

const truncMarker = "…[truncated]"

// watchRing is the daemon's memory-only ring of watch events (D19). It has
// its own lock so emitters never need the daemon lock and watchers never
// block the daemon.
type watchRing struct {
	mu      sync.Mutex
	size    int
	buf     int
	events  []sockapi.WatchEvent
	seq     int64
	bootID  string
	subs    map[*watchSub]struct{}
	aliases map[string]string // old session id -> new (re-keys)
	now     func() time.Time
}

func newWatchRing(size, buf int) *watchRing {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return &watchRing{size: size, buf: buf, bootID: hex.EncodeToString(b[:]),
		subs: map[*watchSub]struct{}{}, aliases: map[string]string{}, now: time.Now}
}

// cutText caps text at eventTextMax bytes on a rune boundary, marker included.
func cutText(s string) string {
	if len(s) <= eventTextMax {
		return s
	}
	n := eventTextMax - len(truncMarker)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + truncMarker
}

// emit stores ev in the ring and fans it out to matching watchers.
func (r *watchRing) emit(ev sockapi.WatchEvent) {
	ev.Text = cutText(ev.Text)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	ev.Seq = r.seq
	ev.TS = r.now().UTC().Format("2006-01-02T15:04:05.000Z")
	r.events = append(r.events, ev)
	if len(r.events) > r.size {
		r.events = append([]sockapi.WatchEvent(nil), r.events[len(r.events)-r.size:]...)
	}
	for s := range r.subs {
		if s.match(ev) {
			s.push(ev)
		}
	}
}

func (r *watchRing) snapshot() []sockapi.WatchEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]sockapi.WatchEvent(nil), r.events...)
}

// alias records a re-key so session filters and backfill follow it.
func (r *watchRing) alias(oldID, newID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.aliases[oldID] = newID
	for s := range r.subs {
		if s.ids != nil && s.ids[oldID] {
			s.ids[newID] = true
		}
	}
}

// idsFor returns id and every earlier id that was re-keyed into it.
func (r *watchRing) idsFor(id string) map[string]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.idsForLocked(id)
}

func (r *watchRing) idsForLocked(id string) map[string]bool {
	ids := map[string]bool{id: true}
	for changed := true; changed; {
		changed = false
		for o, n := range r.aliases {
			if ids[n] && !ids[o] {
				ids[o] = true
				changed = true
			}
		}
	}
	return ids
}

// watchSub is one watch connection's live queue (§7.12 backpressure).
type watchSub struct {
	ids     map[string]bool // nil = all sessions
	thread  string
	mu      sync.Mutex
	queue   []sockapi.WatchEvent
	cap     int
	dropped int
	wake    chan struct{}
}

func (s *watchSub) match(ev sockapi.WatchEvent) bool {
	if s.ids != nil && !s.ids[ev.SessionID] {
		return false
	}
	return s.thread == "" || ev.Thread == s.thread
}

// push queues ev, dropping the oldest unsent event when full. Never blocks.
func (s *watchSub) push(ev sockapi.WatchEvent) {
	s.mu.Lock()
	if len(s.queue) >= s.cap {
		s.queue = s.queue[1:]
		s.dropped++
	}
	s.queue = append(s.queue, ev)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *watchSub) take() ([]sockapi.WatchEvent, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, n := s.queue, s.dropped
	s.queue, s.dropped = nil, 0
	return q, n
}

// serveWatch runs one watch connection (§6.2, §7.12). It owns conn.
func (d *Daemon) serveWatch(conn net.Conn, req sockapi.Request) {
	defer conn.Close()
	enc := json.NewEncoder(conn)
	var ids map[string]bool
	if req.Session != "" {
		a, err := protocol.ParseAddress(req.Session)
		var se *Session
		why := "no_such_session"
		if err == nil {
			d.mu.Lock()
			se, why = d.resolveLocal("", a.Ref)
			d.mu.Unlock()
		}
		if se == nil {
			_ = enc.Encode(errResp(orStr(why, "no_such_session"), "watch: no session "+req.Session+" on this device"))
			return
		}
		ids = d.ring.idsFor(se.SessionID)
	}
	r := d.ring
	sub := &watchSub{ids: ids, thread: req.Thread, cap: r.buf, wake: make(chan struct{}, 1)}
	backfill := req.Backfill == nil || *req.Backfill
	r.mu.Lock()
	after := req.AfterSeq
	if req.BootID != "" && req.BootID != r.bootID {
		after = 0
	}
	var back []sockapi.WatchEvent
	gap := false
	if backfill {
		if after > 0 && len(r.events) > 0 && r.events[0].Seq > after+1 {
			gap = true
		}
		for _, ev := range r.events {
			if ev.Seq > after && sub.match(ev) {
				back = append(back, ev)
			}
		}
	}
	hello := sockapi.WatchEvent{Kind: "watch.hello", BootID: r.bootID, Seq: r.seq}
	r.subs[sub] = struct{}{}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.subs, sub)
		r.mu.Unlock()
	}()

	if enc.Encode(hello) != nil {
		return
	}
	if gap && enc.Encode(sockapi.WatchEvent{Kind: "watch.gap"}) != nil {
		return
	}
	for _, ev := range back {
		if enc.Encode(ev) != nil {
			return
		}
	}
	// Detect the client going away even while nothing is emitted.
	closed := make(chan struct{})
	go func() {
		var b [1]byte
		for {
			if _, err := conn.Read(b[:]); err != nil {
				close(closed)
				return
			}
		}
	}()
	for {
		select {
		case <-closed:
			return
		case <-sub.wake:
		}
		q, dropped := sub.take()
		if dropped > 0 {
			if enc.Encode(sockapi.WatchEvent{Kind: "watch.dropped", Detail: itoa(dropped)}) != nil {
				return
			}
		}
		for _, ev := range q {
			if enc.Encode(ev) != nil {
				return
			}
		}
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// ---------------------------------------------------------------- emitters

// emitFor emits an event for a local session (nil = the cli pseudo-session).
func (d *Daemon) emitFor(se *Session, ev sockapi.WatchEvent) {
	if se == nil {
		ev.Session, ev.Agent, ev.SessionID = CLISessionID, "cli", ""
	} else {
		ev.Session, ev.Agent, ev.SessionID = se.Name, se.Agent, se.SessionID
	}
	d.ring.emit(ev)
}

// emitParty emits for the local party of a message row (session id or cli).
func (d *Daemon) emitParty(party string, ev sockapi.WatchEvent) {
	if party == "" || party == CLISessionID {
		d.emitFor(nil, ev)
		return
	}
	se := d.sessions[party]
	if se == nil {
		ev.SessionID, ev.Session = party, shortID(party)
		d.ring.emit(ev)
		return
	}
	d.emitFor(se, ev)
}

// ---------------------------------------------------------------- normalizers

// normalizer turns one headless run's output lines into run events (§7.12).
// One instance per run; it may keep state (tool call id -> name).
type normalizer struct {
	agent   string
	tools   map[string]string
	text    strings.Builder // agy: the answer so far, which arrives in small pieces
	dropped int
}

func newNormalizer(agent string) *normalizer {
	return &normalizer{agent: agent, tools: map[string]string{}}
}

func (n *normalizer) line(b []byte) []sockapi.WatchEvent {
	var out []sockapi.WatchEvent
	ok := false
	switch n.agent {
	case "claude":
		out, ok = n.claude(b)
	case "codex":
		out, ok = n.codex(b)
	case "agy":
		out, ok = n.agy(b)
	}
	if !ok {
		n.dropped++
	}
	return out
}

func compactJSON(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// claude reads `--output-format stream-json --verbose` lines.
func (n *normalizer) claude(b []byte) ([]sockapi.WatchEvent, bool) {
	var ev struct {
		Type    string `json:"type"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(b, &ev) != nil {
		return nil, false
	}
	switch ev.Type {
	case "system", "result", "rate_limit_event":
		return nil, true
	case "assistant", "user":
	default:
		return nil, false
	}
	var parts []struct {
		Type      string          `json:"type"`
		Text      string          `json:"text"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
	}
	if json.Unmarshal(ev.Message.Content, &parts) != nil {
		var s string
		if json.Unmarshal(ev.Message.Content, &s) == nil {
			return nil, true // a plain user prompt
		}
		return nil, false
	}
	var out []sockapi.WatchEvent
	for _, p := range parts {
		switch p.Type {
		case "text":
			if ev.Type == "assistant" && strings.TrimSpace(p.Text) != "" {
				out = append(out, sockapi.WatchEvent{Kind: "run.text", Text: p.Text})
			}
		case "tool_use":
			n.tools[p.ID] = p.Name
			out = append(out, sockapi.WatchEvent{Kind: "run.tool", Tool: p.Name, Text: compactJSON(p.Input)})
		case "tool_result":
			out = append(out, sockapi.WatchEvent{Kind: "run.tool_result", Tool: n.tools[p.ToolUseID], Text: toolResultText(p.Content)})
		}
	}
	return out, true
}

func toolResultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(p.Text)
		}
		return b.String()
	}
	return string(raw)
}

// codex reads `codex exec --json` lines.
func (n *normalizer) codex(b []byte) ([]sockapi.WatchEvent, bool) {
	var ev struct {
		Type string `json:"type"`
		Item struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Command string `json:"command"`
			Output  string `json:"aggregated_output"`
		} `json:"item"`
	}
	if json.Unmarshal(b, &ev) != nil {
		return nil, false
	}
	switch ev.Type {
	case "thread.started", "turn.started", "turn.completed", "turn.failed", "error":
		return nil, true
	case "item.started":
		if ev.Item.Type == "command_execution" {
			return []sockapi.WatchEvent{{Kind: "run.tool", Tool: "shell", Text: ev.Item.Command}}, true
		}
		return nil, true
	case "item.updated":
		return nil, true
	case "item.completed":
		switch ev.Item.Type {
		case "agent_message":
			return []sockapi.WatchEvent{{Kind: "run.text", Text: ev.Item.Text}}, true
		case "command_execution":
			return []sockapi.WatchEvent{{Kind: "run.tool_result", Tool: "shell", Text: ev.Item.Output}}, true
		case "reasoning":
			return nil, true
		}
		return nil, false
	}
	return nil, false
}
