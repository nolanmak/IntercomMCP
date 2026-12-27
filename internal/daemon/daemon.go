// Package daemon is the long-running intercom process (spec §6–§7): it owns
// the session registry, inboxes, delivery and replies, and serves the local
// socket API.
package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/config"
	"github.com/nolanmak/IntercomMCP/internal/policy"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// Session states (§6.3).
const (
	StateIdle            = "idle"
	StateBusy            = "busy"
	StateDormant         = "dormant"
	StateRunningHeadless = "running-headless"
	StateForgotten       = "forgotten"
	// StateStarting: a visible spawn launched in tmux that no hook has joined yet (§6.3).
	StateStarting = "starting"
)

// Session is one registered agent conversation (§6.3).
type Session struct {
	SessionID      string `json:"session_id"`
	Agent          string `json:"agent"`
	Name           string `json:"name"`
	Cwd            string `json:"cwd"`
	Origin         string `json:"origin"`
	State          string `json:"state"`
	AgentPID       int    `json:"agent_pid"`
	TmuxSocket     string `json:"tmux_socket,omitempty"`
	TmuxPane       string `json:"tmux_pane,omitempty"`
	TranscriptPath string `json:"transcript_path,omitempty"`
	AgentHome      string `json:"agent_home,omitempty"`   // CODEX_HOME for Codex sessions
	AgentURL       string `json:"agent_url,omitempty"`    // OpenCode server URL
	AgentSecret    string `json:"agent_secret,omitempty"` // OpenCode server password
	TranscriptOff  int64  `json:"transcript_off,omitempty"`
	InFlight       string `json:"in_flight,omitempty"`
	InFlightSince  int64  `json:"in_flight_since,omitempty"`
	TurnStarted    bool   `json:"in_flight_turn_started,omitempty"`
	BusySince      int64  `json:"busy_since,omitempty"`
	LastStartHook  int64  `json:"last_start_hook,omitempty"` // hook_time of the latest turn start applied
	LastEndHook    int64  `json:"last_end_hook,omitempty"`   // hook_time of the latest turn end applied
	HandlingHops   int    `json:"handling_hops"`
	HandlingThread string `json:"handling_thread,omitempty"`
	LastActivity   int64  `json:"last_activity"`
	Created        int64  `json:"created"`
	ForgottenAt    int64  `json:"forgotten_at,omitempty"`

	// Visible spawns (§7.9).
	Visible       bool   `json:"visible,omitempty"`
	TmuxName      string `json:"tmux_name,omitempty"`
	TmuxPanePID   int    `json:"tmux_pane_pid,omitempty"`
	SpawnToken    string `json:"spawn_token,omitempty"`
	SpawnDeadline int64  `json:"spawn_deadline,omitempty"`
	// Model backend the session runs on (spawn.model); resumes reuse it.
	Model string `json:"model,omitempty"`
	// SwitchTo: the ask target this session's typed messages go to (/switch, D32).
	SwitchTo string `json:"switch_to,omitempty"`
}

func (s *Session) live() bool { return s.State == StateIdle || s.State == StateBusy }

// Transport carries envelopes and status frames to the hub (Stage 2). Nil
// means this device is not signed in; only same-device routing works.
type Transport interface {
	SendEnvelope(env *protocol.Envelope) error
	SendStatus(to protocol.Party, id, status string, f *protocol.Failure, spawned string) error
	SyncSessions(full bool, upsert []protocol.SessionInfo, remove []string)
	QuerySessions(timeout time.Duration) ([]protocol.SessionInfo, error)
	State() string
	Devices() ([]sockapi.Device, error)
	Revoke(machine string) error
	Stop()
}

// Daemon is the running daemon.
type Daemon struct {
	mu              sync.Mutex
	cfg             *config.Config
	interfaceConfig *config.Config
	interfaceMtime  time.Time
	st              *store
	pol             *policy.Loader
	sessions        map[string]*Session
	subs            map[int]*subscriber // by agent pid
	waiters         map[string][]chan struct{}
	headless        map[string]*headlessRun // by session id
	paused          map[string]bool         // sessions whose model stopped while background work goes on
	ring            *watchRing              // watch events (§7.12)
	opencode        map[string]*ocInstance  // attached OpenCode servers by URL
	transport       Transport
	// TransportFactory builds the hub transport from the config (nil = not signed in).
	TransportFactory func(cfg *config.Config) Transport
	kick             chan struct{}
	log              *log.Logger
	now              func() time.Time

	// adapters (replaceable in tests)
	runCodexQueue    func(home, sessionID, text string) error
	runOpencodeQueue func(url, password, sessionID, text string) error
	runTmux          func(socket, pane, text string) error
	startHeadless    func(d *Daemon, se *Session, m *Msg, spawn *protocol.Spawn) error
	tmux             tmuxRunner
	lookPath         func(string) (string, error)
	ancestors        func(pid int) []int
}

type subscriber struct {
	pid     int
	channel bool
	enc     *json.Encoder
	conn    net.Conn
	pending map[string]bool
	seq     int
}

// New opens the state store and prepares a daemon.
func New(cfg *config.Config, logger *log.Logger) (*Daemon, error) {
	if err := config.EnsureHome(); err != nil {
		return nil, err
	}
	st, err := openStore(config.StatePath())
	if err != nil {
		return nil, fmt.Errorf("open state: %w", err)
	}
	sessions, err := st.loadSessions()
	if err != nil {
		return nil, err
	}
	d := &Daemon{
		cfg:      cfg,
		st:       st,
		pol:      &policy.Loader{Path: config.PolicyPath()},
		sessions: sessions,
		subs:     map[int]*subscriber{},
		waiters:  map[string][]chan struct{}{},
		headless: map[string]*headlessRun{}, paused: map[string]bool{},
		ring: newWatchRing(ringSize, watchBufSize),
		kick: make(chan struct{}, 1),
		log:  logger,
		now:  time.Now,
	}
	d.runCodexQueue = runCodexQueue
	d.runOpencodeQueue = runOpencodeQueue
	d.runTmux = runTmux
	d.startHeadless = startHeadlessRun
	d.tmux = &realTmux{}
	d.lookPath = exec.LookPath
	d.ancestors = processAncestors
	return d, nil
}

// SetTransport attaches the hub transport.
func (d *Daemon) SetTransport(t Transport) {
	d.mu.Lock()
	d.transport = t
	d.mu.Unlock()
}

// RestartTransport (re)connects to the hub per the current config.
func (d *Daemon) RestartTransport() {
	d.mu.Lock()
	old := d.transport
	d.transport = nil
	cfg := d.cfg
	f := d.TransportFactory
	d.mu.Unlock()
	if old != nil {
		old.Stop()
	}
	if f == nil {
		return
	}
	if t := f(cfg); t != nil {
		d.mu.Lock()
		d.transport = t
		d.mu.Unlock()
	}
}

// Config returns the daemon's config.
func (d *Daemon) Config() *config.Config {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cfg
}

func (d *Daemon) logf(format string, a ...any) {
	if d.log != nil {
		d.log.Printf(format, a...)
	}
}

// Run serves the socket until the listener fails.
func (d *Daemon) Run() error {
	sock := config.SocketPath()
	if c, err := net.DialTimeout("unix", sock, time.Second); err == nil {
		c.Close()
		return errors.New("another intercom daemon is already running")
	}
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	_ = os.Chmod(sock, 0o600)
	defer ln.Close()

	d.mu.Lock()
	d.reconcileOnStart()
	d.mu.Unlock()

	go d.attachOpencodeService()
	go d.loop()
	d.logf("intercom daemon listening on %s (machine %s)", sock, d.cfg.Machine)
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		go d.serve(conn)
	}
}

func (d *Daemon) poke() {
	select {
	case d.kick <- struct{}{}:
	default:
	}
}

// loop runs delivery and maintenance.
func (d *Daemon) loop() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var n int
	lastSvc := time.Now()
	for {
		select {
		case <-d.kick:
		case <-tick.C:
			n++
		}
		d.mu.Lock()
		d.deliverAll()
		if n%5 == 0 {
			d.tailTranscripts()
		}
		if n%5 == 0 {
			d.checkLiveness()
		}
		d.maintain()
		if n%3600 == 0 {
			d.st.purge(d.now().Add(-14 * 24 * time.Hour).Unix())
		}
		d.mu.Unlock()
		if time.Since(lastSvc) > 30*time.Second {
			lastSvc = time.Now()
			go d.attachOpencodeService()
		}
	}
}

func (d *Daemon) serve(conn net.Conn) {
	r := bufio.NewReader(conn)
	line, err := r.ReadBytes('\n')
	if err != nil {
		conn.Close()
		return
	}
	var req sockapi.Request
	if err := json.Unmarshal(line, &req); err != nil {
		writeResp(conn, &sockapi.Response{Error: "bad request"})
		conn.Close()
		return
	}
	if req.Op == sockapi.OpSubscribe {
		d.serveSubscription(conn, r, req)
		return
	}
	if req.Op == sockapi.OpWatch {
		d.serveWatch(conn, req)
		return
	}
	defer conn.Close()
	resp := d.handle(req)
	writeResp(conn, resp)
}

func writeResp(conn net.Conn, resp *sockapi.Response) {
	_ = json.NewEncoder(conn).Encode(resp)
}

func errResp(code, msg string) *sockapi.Response {
	return &sockapi.Response{Error: msg, Code: code}
}

// handle dispatches one request/response op.
func unresolvedAgent() *sockapi.Response {
	return errResp("no_session", "could not resolve the calling agent session")
}

func (d *Daemon) handle(req sockapi.Request) *sockapi.Response {
	// These operations don't otherwise look up their caller.
	if req.Caller.Strict && (req.Op == sockapi.OpSessions || req.Op == sockapi.OpAwait) {
		d.mu.Lock()
		resolved := d.caller(req.Caller) != nil
		d.mu.Unlock()
		if !resolved {
			return unresolvedAgent()
		}
	}
	switch req.Op {
	case sockapi.OpPing:
		return &sockapi.Response{OK: true}
	case sockapi.OpSessionEvent:
		return d.handleSessionEvent(req)
	case sockapi.OpPrinted:
		return d.handlePrinted(req)
	case sockapi.OpSend:
		return d.handleSend(req)
	case sockapi.OpAwait:
		return d.handleAwait(req)
	case sockapi.OpStatus:
		return d.handleStatus(req)
	case sockapi.OpReply:
		return d.handleReply(req)
	case sockapi.OpPeekInbox:
		return d.handlePeek(req)
	case sockapi.OpSetName:
		return d.handleSetName(req)
	case sockapi.OpWhoami:
		return d.handleWhoami(req)
	case sockapi.OpSessions:
		return d.handleSessions(req)
	case sockapi.OpForget:
		return d.handleForget(req)
	case sockapi.OpDevices:
		return d.handleDevices()
	case sockapi.OpRevoke:
		return d.handleRevoke(req)
	case sockapi.OpReload:
		return d.handleReload()
	case sockapi.OpAttach:
		return d.handleAttach(req)
	case sockapi.OpAsk:
		return d.handleAsk(req)
	case sockapi.OpSwitch:
		return d.handleSwitch(req)
	}
	return errResp("bad_op", "unknown op "+req.Op)
}

// serveSubscription keeps a subscription open (§6.2).
func (d *Daemon) serveSubscription(conn net.Conn, r *bufio.Reader, req sockapi.Request) {
	pid := req.Caller.AgentPID
	sub := &subscriber{pid: pid, channel: req.Channel, enc: json.NewEncoder(conn), conn: conn, pending: map[string]bool{}}
	d.mu.Lock()
	if old := d.subs[pid]; old != nil {
		old.conn.Close()
	}
	d.subs[pid] = sub
	d.mu.Unlock()
	d.poke()
	defer func() {
		d.mu.Lock()
		if d.subs[pid] == sub {
			delete(d.subs, pid)
			// Messages pushed but never acked go back to the inbox.
			for id := range sub.pending {
				if m := d.st.getMsg(id, "in"); m != nil && m.Status == protocol.StAtDevice {
					m.ReservedUntil = 0
					_ = d.st.putMsg(m)
				}
			}
		}
		d.mu.Unlock()
		conn.Close()
	}()
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var ack sockapi.Request
		if json.Unmarshal(line, &ack) != nil || ack.Op != sockapi.OpDelivered {
			continue
		}
		d.mu.Lock()
		if sub.pending[ack.ID] {
			delete(sub.pending, ack.ID)
			if se := d.liveByPID(pid); se != nil {
				if m := d.st.getMsg(ack.ID, "in"); m != nil && m.Status == protocol.StAtDevice {
					d.handOver(se, m, false)
				}
			}
		}
		d.mu.Unlock()
	}
}

// waitFor blocks until message id changes status or timeout. Caller must not hold mu.
func (d *Daemon) waitFor(id string, timeout time.Duration) {
	ch := make(chan struct{}, 1)
	d.mu.Lock()
	d.waiters[id] = append(d.waiters[id], ch)
	d.mu.Unlock()
	select {
	case <-ch:
	case <-time.After(timeout):
	}
	d.mu.Lock()
	ws := d.waiters[id]
	for i, c := range ws {
		if c == ch {
			d.waiters[id] = append(ws[:i], ws[i+1:]...)
			break
		}
	}
	if len(d.waiters[id]) == 0 {
		delete(d.waiters, id)
	}
	d.mu.Unlock()
}

// notify wakes waiters on message id. Caller holds mu.
func (d *Daemon) notify(id string) {
	for _, c := range d.waiters[id] {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// runQueue delivers through the agent's native session queue.
func (d *Daemon) runQueue(se *Session, text string) error {
	switch se.Agent {
	case "codex":
		return d.runCodexQueue(se.AgentHome, se.SessionID, text)
	case "opencode":
		return d.runOpencodeQueue(se.AgentURL, se.AgentSecret, se.SessionID, text)
	}
	return fmt.Errorf("%s has no session queue", se.Agent)
}

// blockedOn reports whether someone is blocked waiting on message id. Caller holds mu.
func (d *Daemon) blockedOn(id string) bool { return len(d.waiters[id]) > 0 }
