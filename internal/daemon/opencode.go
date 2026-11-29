package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// OpenCode (1.18+) is integrated through its own HTTP server (spec §6.7): the
// `intercom launch opencode` wrapper starts OpenCode with a known port and a
// random server password and attaches it here. The daemon follows the server's
// event stream for session lifecycle and turns, and delivers messages with the
// server's native prompt queue. No OpenCode plugin is involved.

var ocHTTP = &http.Client{Timeout: 15 * time.Second}

func ocRequest(ctx context.Context, method, url, password string, body any) (*http.Request, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth("opencode", password)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// runOpencodeQueue queues a prompt in a live OpenCode session.
func runOpencodeQueue(url, password, sessionID, text string) error {
	if url == "" {
		return fmt.Errorf("opencode session has no attached server (start OpenCode with `ic-opencode`)")
	}
	req, err := ocRequest(context.Background(), "POST", url+"/api/session/"+sessionID+"/prompt", password,
		map[string]any{"text": text, "delivery": "queue"})
	if err != nil {
		return err
	}
	resp, err := ocHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("opencode prompt: %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return nil
}

// opencodeLastAssistant returns the text of the session's latest assistant message.
func opencodeLastAssistant(url, password, sessionID string) string {
	req, err := ocRequest(context.Background(), "GET", url+"/api/session/"+sessionID+"/message?limit=10&order=desc", password, nil)
	if err != nil {
		return ""
	}
	resp, err := ocHTTP.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var r struct {
		Data []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"data"`
	}
	if json.NewDecoder(resp.Body).Decode(&r) != nil {
		return ""
	}
	for _, m := range r.Data {
		if m.Type != "assistant" {
			continue
		}
		var b strings.Builder
		for _, c := range m.Content {
			if c.Type == "text" {
				b.WriteString(c.Text)
			}
		}
		return strings.TrimSpace(b.String())
	}
	return ""
}

// opencodeServicePath is OpenCode 2.x's background-service discovery file.
func opencodeServicePath() string {
	if v := os.Getenv("INTERCOM_OPENCODE_SERVICE"); v != "" {
		return v
	}
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		home, _ := os.UserHomeDir()
		state = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(state, "opencode", "service.json")
}

// attachOpencodeService follows OpenCode 2.x's shared background service,
// which hosts every OpenCode TUI's sessions, when it is running. Caller must
// not hold mu.
func (d *Daemon) attachOpencodeService() {
	b, err := os.ReadFile(opencodeServicePath())
	if err != nil {
		return
	}
	var svc struct {
		URL      string `json:"url"`
		PID      int    `json:"pid"`
		Password string `json:"password"`
	}
	if json.Unmarshal(b, &svc) != nil || svc.URL == "" || !pidAlive(svc.PID) {
		return
	}
	d.handleAttach(sockapi.Request{Agent: "opencode", URL: svc.URL, Text: svc.Password, Caller: sockapi.Caller{AgentPID: svc.PID}})
}

type ocInstance struct {
	url, password string
	pid           int
}

// handleAttach registers a running OpenCode server and starts following it.
func (d *Daemon) handleAttach(req sockapi.Request) *sockapi.Response {
	if req.Agent != "opencode" || req.URL == "" || req.Caller.AgentPID <= 0 {
		return errResp("bad_request", "attach needs agent=opencode, url and agent pid")
	}
	d.mu.Lock()
	if d.opencode == nil {
		d.opencode = map[string]*ocInstance{}
	}
	_, running := d.opencode[req.URL]
	inst := &ocInstance{url: req.URL, password: req.Text, pid: req.Caller.AgentPID}
	d.opencode[req.URL] = inst
	d.mu.Unlock()
	if !running {
		go d.followOpencode(inst)
	}
	return &sockapi.Response{OK: true}
}

// followOpencode reads the server's event stream until the OpenCode process exits.
func (d *Daemon) followOpencode(inst *ocInstance) {
	defer func() {
		d.mu.Lock()
		if d.opencode[inst.url] == inst {
			delete(d.opencode, inst.url)
		}
		d.mu.Unlock()
	}()
	seen := map[string]bool{}
	for pidAlive(inst.pid) {
		if err := d.readOpencodeEvents(inst, seen); err != nil {
			d.logf("opencode %s: %v", inst.url, err)
		}
		time.Sleep(2 * time.Second)
	}
}

type ocEvent struct {
	Type     string `json:"type"`
	Location struct {
		Directory string `json:"directory"`
	} `json:"location"`
	Data struct {
		SessionID string `json:"sessionID"`
		Info      struct {
			ID string `json:"id"`
		} `json:"info"`
	} `json:"data"`
}

func (d *Daemon) readOpencodeEvents(inst *ocInstance, seen map[string]bool) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { // stop reading when the process goes away
		for pidAlive(inst.pid) {
			time.Sleep(5 * time.Second)
		}
		cancel()
	}()
	req, err := ocRequest(ctx, "GET", inst.url+"/api/event", inst.password, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{}).Do(req) // no timeout: long-lived stream
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("event stream: %s", resp.Status)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if !bytes.HasPrefix(line, []byte("data: ")) {
			continue
		}
		var ev ocEvent
		if json.Unmarshal(line[6:], &ev) != nil {
			continue
		}
		sid := ev.Data.SessionID
		if sid == "" && strings.HasPrefix(ev.Type, "session.") {
			sid = ev.Data.Info.ID
		}
		if sid == "" {
			continue
		}
		d.opencodeEvent(inst, sid, ev, seen)
	}
	return sc.Err()
}

// opencodeEvent maps an OpenCode server event onto the daemon's session events.
func (d *Daemon) opencodeEvent(inst *ocInstance, sid string, ev ocEvent, seen map[string]bool) {
	hook := func(event string, payload map[string]any) {
		payload["session_id"] = sid
		if ev.Location.Directory != "" {
			payload["cwd"] = ev.Location.Directory
		}
		b, _ := json.Marshal(payload)
		d.handleSessionEvent(sockapi.Request{Op: sockapi.OpSessionEvent, Agent: "opencode", Event: event, Payload: b,
			Caller: sockapi.Caller{AgentPID: inst.pid}, HookTime: time.Now().UnixNano()})
		d.mu.Lock()
		if se := d.sessions[sid]; se != nil {
			se.AgentURL, se.AgentSecret = inst.url, inst.password
			_ = d.st.saveSession(se)
		}
		d.mu.Unlock()
	}
	if ev.Type == "session.deleted" {
		delete(seen, sid)
		hook("SessionEnd", map[string]any{})
		return
	}
	if !seen[sid] {
		seen[sid] = true
		hook("SessionStart", map[string]any{"source": "startup"})
	}
	switch ev.Type {
	case "session.execution.started":
		hook("UserPromptSubmit", map[string]any{})
	case "session.execution.succeeded":
		hook("Stop", map[string]any{"last_assistant_message": opencodeLastAssistant(inst.url, inst.password, sid)})
	case "session.execution.failed", "session.execution.cancelled", "session.execution.interrupted":
		hook("StopFailure", map[string]any{})
	}
}
