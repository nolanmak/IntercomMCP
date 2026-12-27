// Package sockapi is the daemon's local socket protocol (spec §6.2):
// newline-delimited JSON over ~/.intercom/daemon.sock. Request/response
// connections carry one request and one response; subscription connections
// stay open and stream deliver events.
package sockapi

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"syscall"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/config"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
)

// Ops.
const (
	OpSessionEvent = "session_event"
	OpPrinted      = "printed"
	OpSend         = "send"
	OpAwait        = "await"
	OpStatus       = "status"
	OpReply        = "reply"
	OpPeekInbox    = "peek_inbox"
	OpSetName      = "set_name"
	OpWhoami       = "whoami"
	OpSessions     = "sessions"
	OpForget       = "forget"
	OpDevices      = "devices"
	OpRevoke       = "revoke"
	OpSubscribe    = "subscribe"
	OpDelivered    = "delivered"
	OpPing         = "ping"
	OpReload       = "reload"
	OpAttach       = "attach" // an agent server to follow (OpenCode)
	OpWatch        = "watch"  // long-lived watch connection (§6.2, §7.12)
	OpAsk          = "ask"    // ask another agent (§8.5)
	OpSwitch       = "switch" // set/show/clear a session's switch target (§8.5)
)

// Caller identifies who is asking: a session id, an agent pid, or neither
// (the device's cli pseudo-session).
type Caller struct {
	SessionID string `json:"session_id,omitempty"`
	AgentPID  int    `json:"agent_pid,omitempty"`
	Run       string `json:"run,omitempty"` // INTERCOM_RUN of a daemon-started run
	// SpawnToken is INTERCOM_SPAWN: set inside a visible spawn's agent (§6.5 step 0).
	SpawnToken string `json:"spawn_token,omitempty"`
	Strict     bool   `json:"strict,omitempty"` // agent CLI requires a registered caller
}

// Request is any socket request.
type Request struct {
	Op     string `json:"op"`
	Caller Caller `json:"caller"`

	// session_event
	Agent     string          `json:"agent,omitempty"`
	Event     string          `json:"event,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Tmux      string          `json:"tmux,omitempty"`       // $TMUX
	TmuxPan   string          `json:"tmux_pane,omitempty"`  // $TMUX_PANE
	HookTime  int64           `json:"hook_time,omitempty"`  // unix nanos when the hook process started
	AgentHome string          `json:"agent_home,omitempty"` // $CODEX_HOME of the agent

	// send
	To        string          `json:"to,omitempty"`
	Prompt    string          `json:"prompt,omitempty"`
	WantReply *bool           `json:"want_reply,omitempty"`
	Wait      bool            `json:"wait,omitempty"`
	WaitS     int             `json:"wait_s,omitempty"`
	Spawn     *protocol.Spawn `json:"spawn,omitempty"`
	TTLS      int             `json:"ttl_s,omitempty"`

	// await/status/reply/printed/delivered
	ID   string `json:"id,omitempty"`
	Text string `json:"text,omitempty"`

	// set_name/forget/revoke/sessions
	Name    string `json:"name,omitempty"`
	Machine string `json:"machine,omitempty"`

	// attach: server URL (password in Text)
	URL string `json:"url,omitempty"`

	// subscribe
	Channel bool `json:"channel,omitempty"`

	// ask (§8.5): Target is claude|codex|google|glm; Cwd is the cli caller's folder;
	// Name carries the cli caller's tty; New drops the thread first.
	Target string `json:"target,omitempty"`
	Cwd    string `json:"cwd,omitempty"`
	New    bool   `json:"new,omitempty"`
	// switch hand-off (§8.6): the session's transcript and permission mode.
	Handoff        bool   `json:"handoff,omitempty"`
	Transcript     string `json:"transcript,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`

	// watch (§7.12): Session is a §5 ref; Backfill nil means true.
	Session  string `json:"session,omitempty"`
	Thread   string `json:"thread,omitempty"`
	Backfill *bool  `json:"backfill,omitempty"`
	AfterSeq int64  `json:"after_seq,omitempty"`
	BootID   string `json:"boot_id,omitempty"`
}

// WatchEvent is one watch event or control frame (§7.12). Control frames
// (watch.hello, watch.dropped, watch.gap) are never stored in the ring.
type WatchEvent struct {
	Seq       int64  `json:"seq,omitempty"`
	TS        string `json:"ts,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Session   string `json:"session,omitempty"`
	Agent     string `json:"agent,omitempty"`
	Kind      string `json:"kind"`
	MsgID     string `json:"msg_id,omitempty"`
	Thread    string `json:"thread,omitempty"`
	Peer      string `json:"peer,omitempty"`
	Text      string `json:"text,omitempty"`
	Tool      string `json:"tool,omitempty"`
	Detail    string `json:"detail,omitempty"`
	BootID    string `json:"boot_id,omitempty"` // watch.hello only
}

// Control reports whether the frame is a watch control frame, not an event.
func (e *WatchEvent) Control() bool { return len(e.Kind) > 6 && e.Kind[:6] == "watch." }

// MessageView is a message's status as returned to senders.
type MessageView struct {
	ID             string            `json:"id"`
	Status         string            `json:"status"`
	Done           bool              `json:"done"`
	Reply          string            `json:"reply,omitempty"`
	Failure        *protocol.Failure `json:"failure,omitempty"`
	SpawnedAddress string            `json:"spawned_address,omitempty"`
	To             string            `json:"to,omitempty"`
	// Attach is `intercom attach <name>` for a visible spawn (§8.1).
	Attach string `json:"attach,omitempty"`
}

// LocalSession is one session's local detail (sessions op with a name), used
// by `intercom attach` (§6.2, §8.3).
type LocalSession struct {
	SessionID    string `json:"session_id"`
	Name         string `json:"name"`
	State        string `json:"state"`
	Visible      bool   `json:"visible,omitempty"`
	TmuxSocket   string `json:"tmux_socket,omitempty"`
	TmuxPane     string `json:"tmux_pane,omitempty"`
	InFlight     string `json:"in_flight,omitempty"`
	InFlightFrom string `json:"in_flight_from,omitempty"`
}

// InboxItem is a waiting message shown by peek_inbox.
type InboxItem struct {
	ID        string `json:"id"`
	From      string `json:"from"`
	Kind      string `json:"kind"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
}

// Response is any socket response.
type Response struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	Code  string `json:"code,omitempty"`

	// session_event (Stop): a message for the hook to print as a block decision.
	Block string `json:"block,omitempty"`
	// Switch: UserPromptSubmit in a switched session; the hook forwards the prompt to this target.
	Switch    string `json:"switch,omitempty"`
	BlockID   string `json:"block_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`

	Message  *MessageView           `json:"message,omitempty"`
	Sessions []protocol.SessionInfo `json:"sessions,omitempty"`
	Inbox    []InboxItem            `json:"inbox,omitempty"`
	Address  string                 `json:"address,omitempty"`
	Login    string                 `json:"login,omitempty"`
	Hub      string                 `json:"hub,omitempty"`
	HubState string                 `json:"hub_state,omitempty"`
	Devices  []Device               `json:"devices,omitempty"`
	Info     map[string]any         `json:"info,omitempty"`
	Local    *LocalSession          `json:"local,omitempty"`
	// Activity: commands a switched target ran (§8.6, D35).
	Activity []string `json:"activity,omitempty"`
	// Visible lists this device's visible session ids (sessions op).
	Visible []string `json:"visible,omitempty"`
}

// Device is one of the user's devices (from the hub).
type Device struct {
	Machine  string `json:"machine"`
	DeviceID string `json:"device_id"`
	Online   bool   `json:"online"`
	Current  bool   `json:"current"`
}

// Event is pushed on a subscription connection.
type Event struct {
	Op        string `json:"op"` // "deliver"
	ID        string `json:"id"`
	Content   string `json:"content"`
	Sender    string `json:"sender"`
	SessionID string `json:"session_id,omitempty"` // target session (for agents hosting several)
}

// ErrNoDaemon means the socket could not be reached.
var ErrNoDaemon = errors.New("intercom daemon is not running (start it with `intercom daemon` or `intercom setup`)")

// ErrSocketBlocked means the daemon may well be running, but this process isn't allowed to reach it.
var ErrSocketBlocked = errors.New("this process is not allowed to connect to the intercom daemon socket: an agent sandbox is blocking it (use the intercom MCP tools instead)")

func dialError(err error) error {
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		return ErrSocketBlocked
	}
	return ErrNoDaemon
}

// Call performs one request/response round trip.
func Call(req Request, timeout time.Duration) (*Response, error) {
	conn, err := net.DialTimeout("unix", config.SocketPath(), 2*time.Second)
	if err != nil {
		return nil, dialError(err)
	}
	defer conn.Close()
	if timeout > 0 {
		_ = conn.SetDeadline(time.Now().Add(timeout))
	}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, err
	}
	r := bufio.NewReader(conn)
	line, err := r.ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("daemon: %w", err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Subscription is a long-lived subscription connection.
type Subscription struct {
	conn net.Conn
	r    *bufio.Reader
	enc  *json.Encoder
}

// Subscribe opens a subscription for the given agent pid.
func Subscribe(agentPID int, channel bool) (*Subscription, error) {
	conn, err := net.DialTimeout("unix", config.SocketPath(), 2*time.Second)
	if err != nil {
		return nil, dialError(err)
	}
	s := &Subscription{conn: conn, r: bufio.NewReader(conn), enc: json.NewEncoder(conn)}
	if err := s.enc.Encode(Request{Op: OpSubscribe, Caller: Caller{AgentPID: agentPID}, Channel: channel}); err != nil {
		conn.Close()
		return nil, err
	}
	return s, nil
}

// Next blocks for the next event.
func (s *Subscription) Next() (*Event, error) {
	line, err := s.r.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var ev Event
	if err := json.Unmarshal(line, &ev); err != nil {
		return nil, err
	}
	return &ev, nil
}

// Ack confirms a delivered event.
func (s *Subscription) Ack(id string) error {
	return s.enc.Encode(Request{Op: OpDelivered, ID: id})
}

// Close closes the subscription.
func (s *Subscription) Close() error { return s.conn.Close() }

// WatchConn is an open watch connection (§6.2).
type WatchConn struct {
	conn net.Conn
	r    *bufio.Reader
}

// Watch opens a watch connection. The first frame is watch.hello, or an error
// response (returned as an error).
func Watch(req Request) (*WatchConn, error) {
	conn, err := net.DialTimeout("unix", config.SocketPath(), 2*time.Second)
	if err != nil {
		return nil, dialError(err)
	}
	req.Op = OpWatch
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		conn.Close()
		return nil, err
	}
	return &WatchConn{conn: conn, r: bufio.NewReaderSize(conn, 64*1024)}, nil
}

// ErrWatchRefused is a watch the daemon answered with an error response.
type ErrWatchRefused struct{ Msg string }

func (e *ErrWatchRefused) Error() string { return e.Msg }

// Next blocks for the next frame.
func (w *WatchConn) Next() (*WatchEvent, error) {
	line, err := w.r.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var probe struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(line, &probe) == nil && probe.Error != "" {
		return nil, &ErrWatchRefused{Msg: probe.Error}
	}
	var ev WatchEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return nil, err
	}
	return &ev, nil
}

// Close closes the watch.
func (w *WatchConn) Close() error { return w.conn.Close() }
