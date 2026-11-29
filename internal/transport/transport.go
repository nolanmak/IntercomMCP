// Package transport is the daemon's connection to the hub (spec §9.2): one
// outbound WebSocket that carries envelopes, acks, status frames and session
// sync, reconnecting with backoff.
package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/nolanmak/IntercomMCP/internal/config"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// Daemon is what the transport needs from the daemon.
type Daemon interface {
	AcceptFromHub(env *protocol.Envelope)
	ApplyStatus(id, status string, f *protocol.Failure, spawned string)
	HubAcked(id string)
	FlushOutbox()
	SnapshotSessions() []protocol.SessionInfo
	Config() *config.Config
}

// Hub is a live hub connection manager.
type Hub struct {
	d       Daemon
	url     string
	token   string
	version string
	log     *log.Logger

	mu      sync.Mutex
	conn    *websocket.Conn
	state   string
	queries []chan []protocol.SessionInfo
	pending []protocol.Frame // status/sync frames produced while disconnected
	stop    bool
}

// Start connects in the background and keeps reconnecting.
func Start(d Daemon, hubURL, token, version string, logger *log.Logger) *Hub {
	h := &Hub{d: d, url: hubURL, token: token, version: version, log: logger, state: "connecting"}
	go h.run()
	return h
}

func (h *Hub) logf(f string, a ...any) {
	if h.log != nil {
		h.log.Printf("hub: "+f, a...)
	}
}

// State reports connected | connecting | signed_out | outdated.
func (h *Hub) State() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.state
}

func wsURL(hub string) string {
	u := strings.TrimRight(hub, "/")
	u = strings.Replace(u, "https://", "wss://", 1)
	u = strings.Replace(u, "http://", "ws://", 1)
	return u + "/v1/connect"
}

func (h *Hub) run() {
	backoff := time.Second
	for {
		h.mu.Lock()
		stop := h.stop
		h.mu.Unlock()
		if stop {
			return
		}
		err := h.session()
		h.mu.Lock()
		h.conn = nil
		if h.state == "connected" {
			h.state = "connecting"
		}
		stop = h.stop
		h.mu.Unlock()
		if stop {
			return
		}
		if err != nil {
			h.logf("disconnected: %v (retry in %s)", err, backoff)
		}
		time.Sleep(backoff)
		if backoff < time.Minute {
			backoff *= 2
		}
	}
}

// session runs one connection until it fails.
func (h *Hub) session() error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	c, resp, err := websocket.Dial(ctx, wsURL(h.url), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + h.token}},
	})
	cancel()
	if err != nil {
		if resp != nil && (resp.StatusCode == 401 || resp.StatusCode == 403) {
			h.signOut("the hub refused this device's token")
		}
		return err
	}
	c.SetReadLimit(1 << 20)
	defer c.CloseNow()
	if err := h.write(c, protocol.Frame{T: "hello", ProtocolV: protocol.Version, ClientVersion: h.version, DeviceID: h.d.Config().DeviceID}); err != nil {
		return err
	}
	rctx := context.Background()
	_, data, err := c.Read(rctx)
	if err != nil {
		return err
	}
	var f protocol.Frame
	if err := json.Unmarshal(data, &f); err != nil {
		return err
	}
	if f.T == "error" {
		if f.Code == "outdated" {
			h.mu.Lock()
			h.state, h.stop = "outdated", true
			h.mu.Unlock()
			h.logf("hub says this client is outdated: %s", f.Message)
		}
		return fmt.Errorf("hub error %s: %s", f.Code, f.Message)
	}
	if f.T != "welcome" {
		return fmt.Errorf("expected welcome, got %q", f.T)
	}
	h.mu.Lock()
	h.conn, h.state = c, "connected"
	pending := h.pending
	h.pending = nil
	h.mu.Unlock()
	h.logf("connected as %s/%s", f.Login, f.Machine)

	_ = h.write(c, protocol.Frame{T: "sessions_sync", Full: true, Upsert: h.d.SnapshotSessions()})
	for _, p := range pending {
		_ = h.write(c, p)
	}
	h.d.FlushOutbox()

	go h.pinger(c)
	for {
		_, data, err := c.Read(rctx)
		if err != nil {
			return err
		}
		var f protocol.Frame
		if json.Unmarshal(data, &f) != nil {
			continue
		}
		switch f.T {
		case "envelope":
			if f.Envelope != nil {
				h.d.AcceptFromHub(f.Envelope) // commits before we ack (D14)
				_ = h.write(c, protocol.Frame{T: "ack", ID: f.Envelope.ID})
			}
		case "ack":
			h.d.HubAcked(f.ID)
		case "status":
			h.d.ApplyStatus(f.ID, f.Status, f.Failure, f.SpawnedAddress)
		case "sessions_view":
			h.mu.Lock()
			qs := h.queries
			h.queries = nil
			h.mu.Unlock()
			for _, q := range qs {
				q <- f.Sessions
			}
		case "revoked":
			h.signOut("this device was revoked")
			return errors.New("revoked")
		case "error":
			h.logf("hub error %s: %s", f.Code, f.Message)
		}
	}
}

func (h *Hub) pinger(c *websocket.Conn) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for range t.C {
		h.mu.Lock()
		cur := h.conn
		h.mu.Unlock()
		if cur != c {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := c.Write(ctx, websocket.MessageText, []byte(`{"t":"ping"}`))
		cancel()
		if err != nil {
			return
		}
	}
}

func (h *Hub) signOut(why string) {
	h.mu.Lock()
	h.state, h.stop = "signed_out", true
	h.mu.Unlock()
	_ = config.DeleteToken()
	h.logf("signed out: %s (run `intercom login`)", why)
}

func (h *Hub) write(c *websocket.Conn, f protocol.Frame) error {
	b, _ := json.Marshal(f)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return c.Write(ctx, websocket.MessageText, b)
}

func (h *Hub) current() *websocket.Conn {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conn
}

// SendEnvelope writes an envelope; an error leaves it in the daemon's outbox.
func (h *Hub) SendEnvelope(env *protocol.Envelope) error {
	c := h.current()
	if c == nil {
		return errors.New("not connected")
	}
	return h.write(c, protocol.Frame{T: "envelope", Envelope: env})
}

// queueOrSend writes a frame now or keeps it for the next connection.
func (h *Hub) queueOrSend(f protocol.Frame) {
	if c := h.current(); c != nil && h.write(c, f) == nil {
		return
	}
	h.mu.Lock()
	if len(h.pending) < 10000 {
		h.pending = append(h.pending, f)
	}
	h.mu.Unlock()
}

// SendStatus reports a receiver-side status for a message (§8.2).
func (h *Hub) SendStatus(to protocol.Party, id, status string, f *protocol.Failure, spawned string) error {
	go h.queueOrSend(protocol.Frame{T: "status", ID: id, Status: status, Failure: f, SpawnedAddress: spawned})
	return nil
}

// SyncSessions sends a session delta (a full snapshot is sent on connect).
func (h *Hub) SyncSessions(full bool, upsert []protocol.SessionInfo, remove []string) {
	if h.current() == nil {
		return // the next connect sends a full snapshot
	}
	go h.queueOrSend(protocol.Frame{T: "sessions_sync", Full: full, Upsert: upsert, Remove: remove})
}

// QuerySessions asks the hub for all of the user's sessions.
func (h *Hub) QuerySessions(timeout time.Duration) ([]protocol.SessionInfo, error) {
	c := h.current()
	if c == nil {
		return nil, errors.New("hub unreachable")
	}
	q := make(chan []protocol.SessionInfo, 1)
	h.mu.Lock()
	h.queries = append(h.queries, q)
	h.mu.Unlock()
	if err := h.write(c, protocol.Frame{T: "sessions_query"}); err != nil {
		return nil, err
	}
	select {
	case s := <-q:
		return s, nil
	case <-time.After(timeout):
		return nil, errors.New("hub did not answer")
	}
}

// Devices lists the user's devices.
func (h *Hub) Devices() ([]sockapi.Device, error) {
	var out struct {
		Devices []sockapi.Device `json:"devices"`
	}
	if err := h.http("GET", "/v1/devices", nil, &out); err != nil {
		return nil, err
	}
	return out.Devices, nil
}

// Revoke revokes one of the user's devices by machine name.
func (h *Hub) Revoke(machine string) error {
	return h.http("DELETE", "/v1/devices/"+machine, nil, nil)
}

func (h *Hub) http(method, path string, body any, out any) error {
	return HTTP(h.url, h.token, method, path, body, out)
}

// Stop ends the transport.
func (h *Hub) Stop() {
	h.mu.Lock()
	h.stop = true
	c := h.conn
	h.mu.Unlock()
	if c != nil {
		c.Close(websocket.StatusNormalClosure, "stopping")
	}
}
