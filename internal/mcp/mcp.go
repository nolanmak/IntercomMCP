// Package mcp is `intercom mcp`: a stdio MCP server exposing the tools of
// spec §8.1 and, for Claude sessions launched with the channel enabled,
// pushing delivered messages as claude/channel notifications (§7.3, S1).
package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/procs"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

type rpcMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Server is one MCP stdio session.
type Server struct {
	out         io.Writer
	mu          sync.Mutex
	initialized bool
	held        []sockapi.Event
	sub         *sockapi.Subscription
	agent       string
	caller      sockapi.Caller
}

// Run serves MCP on stdin/stdout until stdin closes. agent is "claude",
// "codex" or "" (detect from the environment); setup passes --agent.
func Run(agent string, stdin io.Reader, stdout io.Writer) error {
	if agent == "" {
		agent = detectAgent()
	}
	s := &Server{out: stdout, agent: agent}
	s.caller = sockapi.Caller{SessionID: os.Getenv("INTERCOM_SESSION_ID"), Run: os.Getenv("INTERCOM_RUN"), AgentPID: procs.AgentPID(agent),
		SpawnToken: os.Getenv("INTERCOM_SPAWN")}
	if s.caller.SessionID == "" && agent == "claude" {
		s.caller.SessionID = os.Getenv("CLAUDE_CODE_SESSION_ID")
	}
	// Interactive sessions subscribe for pushes; headless runs never do (§6.4).
	if s.caller.Run == "" && agent == "claude" && os.Getenv("INTERCOM_CHANNEL") == "1" {
		go s.subscribeLoop()
	}
	r := bufio.NewReader(stdin)
	for {
		line, err := r.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			s.handleLine(line)
		}
		if err != nil {
			if s.sub != nil {
				s.sub.Close()
			}
			return nil
		}
	}
}

func detectAgent() string {
	if os.Getenv("CLAUDECODE") == "1" || os.Getenv("CLAUDE_CODE_SESSION_ID") != "" || os.Getenv("CLAUDE_CODE_ENTRYPOINT") != "" {
		return "claude"
	}
	if os.Getenv("CODEX_HOME") != "" || os.Getenv("CODEX_SANDBOX") != "" {
		return "codex"
	}
	if os.Getenv("GEMINI_CLI") != "" || os.Getenv("GEMINI_SESSION_ID") != "" {
		return "gemini"
	}
	return ""
}

func (s *Server) send(m rpcMsg) {
	m.JSONRPC = "2.0"
	b, _ := json.Marshal(m)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.out.Write(append(b, '\n'))
}

// subscribeLoop keeps a daemon subscription open and turns deliver events
// into channel notifications, holding them until the client is initialized.
func (s *Server) subscribeLoop() {
	for {
		sub, err := sockapi.Subscribe(s.caller.AgentPID, true)
		if err != nil {
			time.Sleep(3 * time.Second)
			continue
		}
		s.mu.Lock()
		s.sub = sub
		s.mu.Unlock()
		for {
			ev, err := sub.Next()
			if err != nil {
				break
			}
			if ev.Op != "deliver" {
				continue
			}
			s.mu.Lock()
			ready := s.initialized
			if !ready {
				s.held = append(s.held, *ev)
			}
			s.mu.Unlock()
			if ready {
				s.push(sub, *ev)
			}
		}
		sub.Close()
		time.Sleep(time.Second)
	}
}

func (s *Server) push(sub *sockapi.Subscription, ev sockapi.Event) {
	s.send(rpcMsg{Method: "notifications/claude/channel", Params: mustJSON(map[string]any{
		"content": ev.Content,
		"meta":    map[string]string{"msg_id": ev.ID, "sender": ev.Sender},
	})})
	_ = sub.Ack(ev.ID)
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func (s *Server) handleLine(line []byte) {
	var m rpcMsg
	if err := json.Unmarshal(line, &m); err != nil {
		return
	}
	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(m.Params, &p)
		caps := map[string]any{"tools": map[string]any{}}
		if s.agent == "claude" {
			caps["experimental"] = map[string]any{"claude/channel": map[string]any{}}
		}
		s.send(rpcMsg{ID: m.ID, Result: map[string]any{
			"protocolVersion": orStr(p.ProtocolVersion, "2025-06-18"),
			"capabilities":    caps,
			"serverInfo":      map[string]any{"name": "intercom", "version": Version},
			"instructions":    instructions,
		}})
	case "notifications/initialized":
		s.mu.Lock()
		s.initialized = true
		held := s.held
		s.held = nil
		sub := s.sub
		s.mu.Unlock()
		for _, ev := range held {
			if sub != nil {
				s.push(sub, ev)
			}
		}
	case "tools/list":
		s.send(rpcMsg{ID: m.ID, Result: map[string]any{"tools": tools}})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		_ = json.Unmarshal(m.Params, &p)
		text, isErr := s.call(p.Name, p.Arguments)
		s.send(rpcMsg{ID: m.ID, Result: map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": isErr,
		}})
	case "ping":
		s.send(rpcMsg{ID: m.ID, Result: map[string]any{}})
	default:
		if len(m.ID) > 0 && m.Method != "" {
			s.send(rpcMsg{ID: m.ID, Error: &rpcError{Code: -32601, Message: "method not found"}})
		}
	}
}

// Version is set by main.
var Version = "dev"

const instructions = `intercom lets you message other Claude Code and Codex sessions. Use list_sessions to find a target, send to delegate (it waits for the answer by default; done:false means still waiting, so call await again), and reply to answer a message you were sent (<intercom-message> blocks). Ignore a message id you have already handled.`

var tools = []map[string]any{
	tool("list_sessions", "List sessions you can message (address, agent, state, cwd).", map[string]any{
		"machine": prop("string", "Only sessions on this machine."),
	}, nil),
	tool("send", "Send a prompt to another session. Waits for its reply by default; if the result has done:false, call await with the id.", map[string]any{
		"to":         prop("string", "Address: session, machine/session or login/machine/session. For spawn: machine or empty."),
		"prompt":     prop("string", "The prompt to send (max 32 KiB)."),
		"want_reply": prop("boolean", "Ask for a reply (default true)."),
		"wait":       prop("boolean", "Block until the reply arrives (default true)."),
		"wait_s":     prop("integer", "Max seconds to block (default 50, max 600)."),
		"spawn": map[string]any{"type": "object", "description": "Start a new session instead: {agent: claude|codex|gemini|opencode, cwd: path, visible?: bool}. visible starts it interactively in tmux on this machine so a human can watch with `intercom attach` (claude and codex); otherwise it runs headless.",
			"properties": map[string]any{"agent": prop("string", "claude, codex, gemini or opencode"), "cwd": prop("string", "absolute path"),
				"visible": prop("boolean", "Start interactively in tmux on this machine (same device only)."),
				"model":   prop("string", "Optional model backend for a codex or claude spawn: \"glm\" runs it on GLM 5.3 Uncensored (needs EXPLABS_API_KEY on the target machine).")}},
	}, []string{"to", "prompt"}),
	tool("await", "Wait for the reply to a message you sent.", map[string]any{
		"id":     prop("string", "Message id from send."),
		"wait_s": prop("integer", "Max seconds to block (default 50, max 600)."),
	}, []string{"id"}),
	tool("reply", "Answer a message delivered to you (defaults to the one you are handling).", map[string]any{
		"text":       prop("string", "Your answer."),
		"message_id": prop("string", "Which message to answer (optional)."),
	}, []string{"text"}),
	tool("peek_inbox", "Show messages waiting for this session (read-only).", map[string]any{}, nil),
	tool("set_name", "Rename this session (its address).", map[string]any{"name": prop("string", "New name: lowercase letters, digits, dashes.")}, []string{"name"}),
	tool("whoami", "Show this session's address.", map[string]any{}, nil),
}

func tool(name, desc string, props map[string]any, required []string) map[string]any {
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return map[string]any{"name": name, "description": desc, "inputSchema": schema}
}

func prop(t, desc string) map[string]any { return map[string]any{"type": t, "description": desc} }

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// call runs one tool against the daemon.
func (s *Server) call(name string, raw json.RawMessage) (string, bool) {
	var a struct {
		To        string          `json:"to"`
		Prompt    string          `json:"prompt"`
		WantReply *bool           `json:"want_reply"`
		Wait      *bool           `json:"wait"`
		WaitS     int             `json:"wait_s"`
		Spawn     *protocol.Spawn `json:"spawn"`
		ID        string          `json:"id"`
		Text      string          `json:"text"`
		MessageID string          `json:"message_id"`
		Machine   string          `json:"machine"`
		Name      string          `json:"name"`
	}
	_ = json.Unmarshal(raw, &a)
	req := sockapi.Request{Caller: s.caller}
	timeout := 10 * time.Second
	switch name {
	case "list_sessions":
		req.Op, req.Machine = sockapi.OpSessions, a.Machine
	case "send":
		wait := true
		if a.Wait != nil {
			wait = *a.Wait
		}
		req.Op, req.To, req.Prompt, req.WantReply, req.Wait, req.WaitS, req.Spawn = sockapi.OpSend, a.To, a.Prompt, a.WantReply, wait, a.WaitS, a.Spawn
		timeout = 620 * time.Second
	case "await":
		req.Op, req.ID, req.WaitS = sockapi.OpAwait, a.ID, a.WaitS
		timeout = 620 * time.Second
	case "reply":
		req.Op, req.ID, req.Text = sockapi.OpReply, a.MessageID, a.Text
	case "peek_inbox":
		req.Op = sockapi.OpPeekInbox
	case "set_name":
		req.Op, req.Name = sockapi.OpSetName, a.Name
	case "whoami":
		req.Op = sockapi.OpWhoami
	default:
		return "unknown tool " + name, true
	}
	resp, err := sockapi.Call(req, timeout)
	if err != nil {
		return err.Error(), true
	}
	if !resp.OK {
		return fmt.Sprintf("error (%s): %s", resp.Code, resp.Error), true
	}
	b, _ := json.MarshalIndent(ToolResult(req.Op, resp), "", "  ")
	return string(b), false
}

// ToolResult returns the JSON payload shared by MCP and the agent CLI.
func ToolResult(op string, resp *sockapi.Response) any {
	switch op {
	case sockapi.OpSessions:
		return map[string]any{"sessions": resp.Sessions, "hub": resp.HubState, "visible_session_ids": resp.Visible}
	case sockapi.OpSend, sockapi.OpAwait:
		return resp.Message
	case sockapi.OpReply:
		return map[string]any{"ok": true}
	case sockapi.OpPeekInbox:
		return map[string]any{"inbox": resp.Inbox}
	case sockapi.OpSetName, sockapi.OpWhoami:
		return map[string]any{"address": resp.Address, "hub": resp.HubState}
	}
	return nil
}
