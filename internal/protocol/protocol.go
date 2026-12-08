// Package protocol defines the message envelope (spec §7.1), hub frames
// (§9.2), address parsing (§5) and the text an agent sees (§7.8).
package protocol

import (
	"crypto/rand"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
)

const Version = 1

const (
	KindPrompt = "prompt"
	KindReply  = "reply"
)

// MaxBody is the body limit in bytes (D15).
const MaxBody = 32 * 1024

// TTL bounds (§7.1).
const (
	DefaultTTL = 86400
	MinTTL     = 60
	MaxTTL     = 604800
)

// Party is one end of a message.
type Party struct {
	UserID    int64  `json:"user_id,omitempty"`
	Login     string `json:"login,omitempty"`
	Machine   string `json:"machine,omitempty"`
	Session   string `json:"session,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// Spawn asks the target device to start a new headless session (§7.9).
type Spawn struct {
	Agent string `json:"agent"`
	Cwd   string `json:"cwd"`
	// Visible starts the agent interactively in tmux (spec §7.9); same-device only (D24).
	Visible bool `json:"visible,omitempty"`
	// Model runs a codex or claude spawn on another backend, e.g. "glm" (spec §7.9).
	Model string `json:"model,omitempty"`
}

// SpawnAgents are the agents a spawn may name (protocol/schema.json Spawn.agent).
var SpawnAgents = []string{"claude", "codex", "gemini", "opencode"}

// Envelope is one message (§7.1).
type Envelope struct {
	V         int    `json:"v"`
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	From      Party  `json:"from"`
	To        Party  `json:"to"`
	InReplyTo string `json:"in_reply_to,omitempty"`
	Thread    string `json:"thread"`
	Hops      int    `json:"hops"`
	WantReply bool   `json:"want_reply"`
	TTLS      int    `json:"ttl_s"`
	ExpiresAt string `json:"expires_at,omitempty"`
	CreatedAt string `json:"created_at"`
	Spawn     *Spawn `json:"spawn,omitempty"`
	Body      string `json:"body"`
}

// NewID returns "msg_" + ULID.
func NewID() string {
	return "msg_" + ulid.MustNew(ulid.Timestamp(time.Now()), rand.Reader).String()
}

// Now formats the current time as RFC 3339 UTC.
func Now() string { return time.Now().UTC().Format(time.RFC3339) }

// ParseTime parses an RFC 3339 timestamp; the zero time on error.
func ParseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

// Expiry is the envelope's expiry instant: ExpiresAt if set, else CreatedAt+TTL.
func (e *Envelope) Expiry() time.Time {
	if e.ExpiresAt != "" {
		return ParseTime(e.ExpiresAt)
	}
	return ParseTime(e.CreatedAt).Add(time.Duration(e.TTLS) * time.Second)
}

// Validate checks structural rules shared by every hop.
func (e *Envelope) Validate() error {
	if e.V != Version {
		return fmt.Errorf("unsupported protocol version %d", e.V)
	}
	if !strings.HasPrefix(e.ID, "msg_") {
		return fmt.Errorf("bad message id %q", e.ID)
	}
	if e.Kind != KindPrompt && e.Kind != KindReply {
		return fmt.Errorf("bad kind %q", e.Kind)
	}
	if len(e.Body) > MaxBody {
		return fmt.Errorf("too_large")
	}
	if e.TTLS < MinTTL || e.TTLS > MaxTTL {
		return fmt.Errorf("ttl_s out of range")
	}
	if e.Kind == KindReply && e.InReplyTo == "" {
		return fmt.Errorf("reply without in_reply_to")
	}
	if e.Spawn != nil && !slices.Contains(SpawnAgents, e.Spawn.Agent) {
		return fmt.Errorf("bad spawn agent %q", e.Spawn.Agent)
	}
	return nil
}

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
var refRe = regexp.MustCompile(`^@[0-9a-f]{8,}$`)

// ValidName reports whether s is a valid machine or session name.
func ValidName(s string) bool { return nameRe.MatchString(s) }

// Address is a parsed address; empty Login/Machine mean "relative to sender".
type Address struct {
	Login   string
	Machine string
	Ref     string // session name or "@hex"
}

// ParseAddress parses ref | machine/ref | login/machine/ref (§5).
func ParseAddress(s string) (Address, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	parts := strings.Split(s, "/")
	var a Address
	switch len(parts) {
	case 1:
		a.Ref = parts[0]
	case 2:
		a.Machine, a.Ref = parts[0], parts[1]
	case 3:
		a.Login, a.Machine, a.Ref = parts[0], parts[1], parts[2]
	default:
		return a, fmt.Errorf("bad address %q", s)
	}
	if a.Login != "" && !ValidName(a.Login) {
		return a, fmt.Errorf("bad login in %q", s)
	}
	if a.Machine != "" && !ValidName(a.Machine) {
		return a, fmt.Errorf("bad machine in %q", s)
	}
	if !ValidName(a.Ref) && !refRe.MatchString(a.Ref) {
		return a, fmt.Errorf("bad session in %q", s)
	}
	return a, nil
}

// ParseDevice parses a spawn target: "" | machine | login/machine (§7.9).
func ParseDevice(s string) (login, machine string, err error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "", "", nil
	}
	parts := strings.Split(strings.TrimSuffix(s, "/"), "/")
	switch len(parts) {
	case 1:
		machine = parts[0]
	case 2:
		login, machine = parts[0], parts[1]
	default:
		return "", "", fmt.Errorf("bad device address %q", s)
	}
	if (login != "" && !ValidName(login)) || !ValidName(machine) {
		return "", "", fmt.Errorf("bad device address %q", s)
	}
	return login, machine, nil
}

// RefMatchesID reports whether an "@hex" ref matches a session id (§5).
func RefMatchesID(ref, sessionID string) bool {
	if !strings.HasPrefix(ref, "@") {
		return false
	}
	id := strings.ToLower(strings.ReplaceAll(sessionID, "-", ""))
	return strings.HasPrefix(id, ref[1:])
}

// FullAddress renders login/machine/session.
func (p Party) FullAddress() string {
	return p.Login + "/" + p.Machine + "/" + p.Session
}

// Wrap renders the text a receiving agent sees (§7.8).
func Wrap(e *Envelope) string {
	var b strings.Builder
	from := e.From.FullAddress()
	if e.Kind == KindReply {
		fmt.Fprintf(&b, "<intercom-message id=%q from=%q kind=\"reply\" in-reply-to=%q>\n", e.ID, from, e.InReplyTo)
		b.WriteString(e.Body)
		fmt.Fprintf(&b, "\n</intercom-message>\nThis answers your message %s; no reply is expected.", e.InReplyTo)
		return b.String()
	}
	reply := "none"
	if e.WantReply {
		reply = "requested"
	}
	fmt.Fprintf(&b, "<intercom-message id=%q from=%q kind=\"prompt\" reply=%q>\n", e.ID, from, reply)
	b.WriteString(e.Body)
	b.WriteString("\n</intercom-message>\n")
	if e.WantReply {
		b.WriteString("Reply with the intercom `reply` tool, or end your turn and your final message is sent back automatically.")
	} else {
		b.WriteString("No reply is expected.")
	}
	return b.String()
}

// Frame is one hub WebSocket frame (§9.2). Fields are populated per type.
type Frame struct {
	T              string        `json:"t"`
	ProtocolV      int           `json:"protocol_v,omitempty"`
	ClientVersion  string        `json:"client_version,omitempty"`
	DeviceID       string        `json:"device_id,omitempty"`
	UserID         int64         `json:"user_id,omitempty"`
	Login          string        `json:"login,omitempty"`
	Machine        string        `json:"machine,omitempty"`
	Envelope       *Envelope     `json:"envelope,omitempty"`
	ID             string        `json:"id,omitempty"`
	Status         string        `json:"status,omitempty"`
	Failure        *Failure      `json:"failure,omitempty"`
	SpawnedAddress string        `json:"spawned_address,omitempty"`
	Code           string        `json:"code,omitempty"`
	Message        string        `json:"message,omitempty"`
	Full           bool          `json:"full,omitempty"`
	Upsert         []SessionInfo `json:"upsert,omitempty"`
	Remove         []string      `json:"remove,omitempty"`
	Sessions       []SessionInfo `json:"sessions,omitempty"`
}

// Failure is a terminal failure reason (§8.2).
type Failure struct {
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

// SessionInfo is a session as shown in listings and synced to the hub.
type SessionInfo struct {
	Login        string   `json:"login,omitempty"`
	Machine      string   `json:"machine"`
	Name         string   `json:"name"`
	SessionID    string   `json:"session_id"`
	Agent        string   `json:"agent"`
	State        string   `json:"state"`
	Cwd          string   `json:"cwd,omitempty"`
	Adapters     []string `json:"adapters,omitempty"`
	LastActivity string   `json:"last_activity,omitempty"`
	DeviceOnline bool     `json:"device_online"`
}

// Failure reasons (§8.2).
const (
	NoSuchSession         = "no_such_session"
	AmbiguousSession      = "ambiguous_session"
	SessionGone           = "session_gone"
	RejectedByPolicy      = "rejected_by_policy"
	RejectedCrossUser     = "rejected_cross_user"
	RateLimited           = "rate_limited"
	TooLarge              = "too_large"
	HopLimit              = "hop_limit"
	WouldDeadlock         = "would_deadlock"
	AdapterError          = "adapter_error"
	SpawnFailed           = "spawn_failed"
	Preempted             = "preempted"
	TurnTimeout           = "turn_timeout"
	TurnEndedWithoutReply = "turn_ended_without_reply"
	DeviceRevoked         = "device_revoked"
)

// Message statuses (§8.2).
const (
	StCreated     = "created"
	StSent        = "sent"
	StStoredAtHub = "stored_at_hub"
	StAtDevice    = "at_device"
	StDelivered   = "delivered"
	StReplied     = "replied"
	StFailed      = "failed"
	StExpired     = "expired"
)

var statusRank = map[string]int{StCreated: 0, StSent: 1, StStoredAtHub: 2, StAtDevice: 3, StDelivered: 4, StReplied: 5, StFailed: 5, StExpired: 5}

// Advances reports whether moving from cur to next is allowed (forward only;
// a reply may move expired to replied).
func Advances(cur, next string) bool {
	if cur == next {
		return false
	}
	if cur == StExpired && next == StReplied {
		return true
	}
	if Terminal(cur, true) {
		return false
	}
	return statusRank[next] > statusRank[cur]
}

// Terminal reports whether status is terminal for a message with wantReply.
func Terminal(status string, wantReply bool) bool {
	switch status {
	case StReplied, StFailed, StExpired:
		return true
	case StDelivered:
		return !wantReply
	}
	return false
}
