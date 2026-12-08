package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// agentProfile describes how intercom works with one agent CLI (spec §6.7).
type agentProfile struct {
	// stopHook: the agent's turn-end hook accepts {"decision":"block","reason":…}
	// and continues with the reason as the next prompt.
	stopHook bool
	// stopHookRefiresStart: that continuation fires the turn-start hook again
	// (Gemini), so a stop-hook hand-over must wait for it.
	stopHookRefiresStart bool
	// queue: the agent has a native "queue a message for this session" command.
	queue bool
	// transcriptTail: interrupts are detected from the transcript file.
	transcriptTail bool
	// spawnIDKnown: a spawned session's id is chosen by us up front; otherwise it
	// is learned from the run's output (provisional "pending-…" id until then).
	spawnIDKnown bool
	// permissions maps headless_permission_mode to CLI flags.
	permissions map[string][]string
	// streams: headless runs use the agent's streaming output, so the watch
	// normalizer gets run events (D20; set from spike S6/S7 results).
	streams bool
	// visibleSpawn: the agent may be started interactively in tmux (§7.9; S6/S7).
	visibleSpawn bool
}

var agents = map[string]*agentProfile{
	"claude": {
		stopHook: true, transcriptTail: true, spawnIDKnown: true, streams: true, visibleSpawn: true,
		permissions: map[string][]string{
			"default": {"--permission-mode", "default"},
			"edits":   {"--permission-mode", "acceptEdits"},
			"bypass":  {"--permission-mode", "bypassPermissions"},
		},
	},
	"codex": {
		stopHook: true, queue: true, streams: true, visibleSpawn: true,
		permissions: map[string][]string{
			"default": {"-s", "read-only"},
			"edits":   {"-s", "workspace-write"},
			"bypass":  {"--dangerously-bypass-approvals-and-sandbox"},
		},
	},
	"gemini": {
		stopHook: true, stopHookRefiresStart: true, spawnIDKnown: true,
		permissions: map[string][]string{
			"default": {"--approval-mode", "default"},
			"edits":   {"--approval-mode", "auto_edit"},
			"bypass":  {"--approval-mode", "yolo"},
		},
	},
	"opencode": {
		queue: true,
		permissions: map[string][]string{
			"default": {},
			"edits":   {},
			"bypass":  {"--dangerously-skip-permissions"},
		},
	},
}

// AgentNames lists supported agents.
func AgentNames() []string { return []string{"claude", "codex", "gemini", "opencode"} }

func profile(agent string) *agentProfile {
	if p := agents[agent]; p != nil {
		return p
	}
	return &agentProfile{permissions: map[string][]string{}}
}

// permissionArgs maps headless_permission_mode to agent flags (§7.9).
func permissionArgs(agent, mode string) ([]string, error) {
	p, ok := agents[agent]
	if !ok {
		return nil, fmt.Errorf("unknown agent %q", agent)
	}
	args, ok := p.permissions[mode]
	if !ok {
		return nil, fmt.Errorf("unknown headless_permission_mode %q", mode)
	}
	return args, nil
}

// normalizeEvent maps agent-specific hook names and payloads onto the
// Claude-shaped events the daemon understands (§6.4).
func normalizeEvent(agent, event string, payload []byte) (string, []byte) {
	if agent != "gemini" {
		return event, payload
	}
	switch event {
	case "BeforeAgent":
		event = "UserPromptSubmit"
	case "AfterAgent":
		event = "Stop"
		var m map[string]any
		if json.Unmarshal(payload, &m) == nil {
			if r, ok := m["prompt_response"].(string); ok {
				m["last_assistant_message"] = r
			}
			if b, err := json.Marshal(m); err == nil {
				payload = b
			}
		}
	}
	return event, payload
}

// headlessSpec is a prepared headless run and how to read its result.
type headlessSpec struct {
	cmd *exec.Cmd
	// idFromLine extracts the real session id from an output line (spawns
	// whose id isn't known up front); "" if the line has none.
	idFromLine func(line []byte) string
	// result returns the run's final assistant text.
	result  func(stdout []byte) string
	cleanup func()
	env     []string // extra environment (model backend key), never argv
}

// headlessCommand builds the resume (spawn=false) or spawn command (§7.9).
func headlessCommand(se *Session, spawn bool, perm []string, text string) (*headlessSpec, error) {
	h := &headlessSpec{cleanup: func() {}}
	var modelArgs []string
	if se.Model != "" {
		m, err := resolveModel(se.Model)
		if err != nil {
			return nil, err
		}
		if !m.supports(se.Agent) {
			return nil, fmt.Errorf("model %s does not support %s", m.ID, se.Agent)
		}
		if h.env, err = m.env(se.Agent); err != nil {
			return nil, err
		}
		modelArgs = m.args(se.Agent)
	}
	switch se.Agent {
	case "claude":
		args := []string{"-p", "--output-format", "stream-json", "--verbose"}
		if spawn {
			args = append(args, "--session-id", se.SessionID)
		} else {
			args = append(args, "--resume", se.SessionID)
		}
		args = append(append(append(args, modelArgs...), perm...), text)
		h.cmd = exec.Command(agentBin("claude"), args...)
		h.result = claudeStreamResult
	case "codex":
		f, err := os.CreateTemp("", "intercom-codex-*.txt")
		if err != nil {
			return nil, err
		}
		last := f.Name()
		f.Close()
		// exec-level flags must come before the `resume` subcommand, which rejects -s.
		args := append(append([]string{"exec", "--json", "--skip-git-repo-check", "-o", last}, modelArgs...), perm...)
		if !spawn {
			args = append(args, "resume", se.SessionID)
		}
		h.cmd = exec.Command(agentBin("codex"), append(args, text)...)
		h.idFromLine = func(line []byte) string {
			var ev struct {
				Type     string `json:"type"`
				ThreadID string `json:"thread_id"`
			}
			if json.Unmarshal(line, &ev) == nil && ev.Type == "thread.started" {
				return ev.ThreadID
			}
			return ""
		}
		h.result = func([]byte) string {
			b, _ := os.ReadFile(last)
			return strings.TrimSpace(string(b))
		}
		h.cleanup = func() { os.Remove(last) }
	case "gemini":
		args := []string{"-p", text, "-o", "json"}
		if spawn {
			args = append(args, "--session-id", se.SessionID)
		} else {
			args = append(args, "--resume", se.SessionID)
		}
		h.cmd = exec.Command(agentBin("gemini"), append(args, perm...)...)
		h.result = func(out []byte) string {
			var res struct {
				Response string `json:"response"`
			}
			if i := bytes.IndexByte(out, '{'); i >= 0 && json.Unmarshal(out[i:], &res) == nil {
				return res.Response
			}
			return ""
		}
	case "opencode":
		args := []string{"run", "--format", "json"}
		if !spawn {
			args = append(args, "--session", se.SessionID)
		}
		h.cmd = exec.Command(agentBin("opencode"), append(append(args, perm...), text)...)
		h.idFromLine = func(line []byte) string {
			var ev struct {
				SessionID string `json:"sessionID"`
			}
			if json.Unmarshal(line, &ev) == nil {
				return ev.SessionID
			}
			return ""
		}
		h.result = opencodeResult
	default:
		return nil, fmt.Errorf("unknown agent %q", se.Agent)
	}
	return h, nil
}

// claudeStreamResult returns the reply of a `--output-format stream-json` run:
// the `result` of the last line with "type":"result", or "" when that line is
// missing or has is_error (§7.9, S7).
func claudeStreamResult(out []byte) string {
	text, ok := "", false
	for _, line := range bytes.Split(out, []byte("\n")) {
		var ev struct {
			Type    string `json:"type"`
			Result  string `json:"result"`
			IsError bool   `json:"is_error"`
		}
		if json.Unmarshal(line, &ev) != nil || ev.Type != "result" {
			continue
		}
		text, ok = ev.Result, !ev.IsError
	}
	if !ok {
		return ""
	}
	return text
}

// opencodeResult returns the text of the last assistant message in
// `opencode run --format json` output (one event per line).
func opencodeResult(out []byte) string {
	var lastMsg string
	texts := map[string]*strings.Builder{}
	for _, line := range bytes.Split(out, []byte("\n")) {
		var ev struct {
			Type string `json:"type"`
			Part struct {
				MessageID string `json:"messageID"`
				Text      string `json:"text"`
			} `json:"part"`
		}
		if json.Unmarshal(line, &ev) != nil || ev.Type != "text" {
			continue
		}
		b := texts[ev.Part.MessageID]
		if b == nil {
			b = &strings.Builder{}
			texts[ev.Part.MessageID] = b
		}
		b.WriteString(ev.Part.Text)
		lastMsg = ev.Part.MessageID
	}
	if b := texts[lastMsg]; b != nil {
		return strings.TrimSpace(b.String())
	}
	return ""
}

// AgentCapabilities reports, per agent, the spike-derived profile fields
// (streams, visibleSpawn) for `intercom doctor` (§12).
func AgentCapabilities() map[string][2]bool {
	out := map[string][2]bool{}
	for _, a := range AgentNames() {
		p := profile(a)
		out[a] = [2]bool{p.streams, p.visibleSpawn}
	}
	return out
}
