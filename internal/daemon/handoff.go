package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// Switch hand-off (spec §8.6, D33–D35).

const handoffCap = 60000

// renderTranscript renders a Claude transcript from byte offset off as plain
// conversation text (D33), capped at max characters keeping the most recent
// part. It returns the new offset (the file size read up to).
func renderTranscript(path string, off int64, max int) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", off, err
	}
	defer f.Close()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return "", off, err
	}
	var lines []string
	r := bufio.NewReaderSize(f, 1<<20)
	pos := off
	for {
		raw, err := r.ReadBytes('\n')
		if len(raw) > 0 && raw[len(raw)-1] == '\n' {
			pos += int64(len(raw))
			lines = append(lines, renderEntry(raw)...)
		}
		if err != nil {
			break
		}
	}
	text := strings.Join(lines, "\n")
	if len(text) > max {
		cut := text[len(text)-max:]
		if i := strings.Index(cut, "\n"); i >= 0 {
			cut = cut[i+1:]
		}
		text = "(earlier conversation omitted)\n" + cut
	}
	return text, pos, nil
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}

func renderEntry(raw []byte) []string {
	if out, ok := renderCodexEntry(raw); ok {
		return out
	}
	var e struct {
		Type    string `json:"type"`
		IsMeta  bool   `json:"isMeta"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &e) != nil || e.IsMeta || (e.Type != "user" && e.Type != "assistant") {
		return nil
	}
	var s string
	if json.Unmarshal(e.Message.Content, &s) == nil {
		if e.Type == "user" && userVisible(s) {
			return []string{"User: " + strings.TrimSpace(s)}
		}
		return nil
	}
	var blocks []struct {
		Type    string          `json:"type"`
		Text    string          `json:"text"`
		Name    string          `json:"name"`
		Input   json.RawMessage `json:"input"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(e.Message.Content, &blocks) != nil {
		return nil
	}
	var out []string
	for _, b := range blocks {
		switch {
		case b.Type == "text" && e.Type == "assistant" && strings.TrimSpace(b.Text) != "":
			out = append(out, "Claude: "+strings.TrimSpace(b.Text))
		case b.Type == "text" && e.Type == "user" && userVisible(b.Text):
			out = append(out, "User: "+strings.TrimSpace(b.Text))
		case b.Type == "tool_use":
			out = append(out, fmt.Sprintf("Claude ran %s: %s", b.Name, toolSummary(b.Input)))
		case b.Type == "tool_result":
			out = append(out, "→ "+oneLine(toolResultText(b.Content), 400))
		}
	}
	return out
}

// userVisible: text the user typed, not slash-command plumbing or deliveries.
func userVisible(s string) bool {
	t := strings.TrimSpace(s)
	return t != "" && !strings.HasPrefix(t, "<command-") && !strings.HasPrefix(t, "<local-command") &&
		!strings.HasPrefix(t, "<intercom-message") && !strings.HasPrefix(t, "[Request interrupted")
}

func toolSummary(input json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(input, &m) == nil {
		for _, k := range []string{"command", "file_path", "path", "pattern", "url", "query", "prompt"} {
			if v, ok := m[k].(string); ok {
				return oneLine(v, 200)
			}
		}
	}
	return oneLine(string(input), 200)
}

// sessionPermArgs maps a Claude session's permission mode to the target
// agent's flags for a switched run (D34). ok=false → use the policy default.
func sessionPermArgs(agent, mode string) ([]string, bool) {
	level := map[string]string{"default": "default", "plan": "default", "dontAsk": "default",
		"acceptEdits": "edits", "auto": "edits", "bypassPermissions": "bypass"}[mode]
	if level == "" {
		return nil, false
	}
	args, err := permissionArgs(agent, level)
	return args, err == nil
}

// handoffPrompt builds the forwarded message (§8.6).
func handoffPrompt(target, history string, first bool, typed string) string {
	if strings.TrimSpace(history) == "" {
		return typed
	}
	since := "so far"
	if !first {
		since = "since your last turn"
	}
	return fmt.Sprintf("This is a Claude Code session the user just handed to you (%s). Here is the conversation %s:\n\n%s\n\nThe user's new message:\n%s", target, since, history, typed)
}

const askFooter = "Answer the user directly; your final message is shown to them."

// wrapMsg wraps a message for its target: asks and switches never mention the
// reply tool (it fails inside headless runs, seen live).
func (d *Daemon) wrapMsg(se *Session, m *Msg) string {
	w := d.wrapFor(se.Agent, &m.Env)
	if d.st.isAsk(m.ID) {
		if i := strings.LastIndex(w, "</intercom-message>\n"); i >= 0 {
			w = w[:i+len("</intercom-message>\n")] + askFooter
		}
	}
	return w
}

// viewWithActivity returns a message view plus the commands its run executed (D35).
func (d *Daemon) viewWithActivity(id string) *sockapi.Response {
	r := d.viewResp(id)
	for _, ev := range d.ring.snapshot() {
		if ev.MsgID != id || ev.Kind != "run.tool" || len(r.Activity) >= 40 {
			continue
		}
		if ev.Tool == "shell" || ev.Tool == "Bash" {
			r.Activity = append(r.Activity, "$ "+oneLine(ev.Text, 200))
		} else {
			r.Activity = append(r.Activity, ev.Tool+": "+oneLine(ev.Text, 200))
		}
	}
	return r
}

// renderCodexEntry renders one Codex rollout line (response_item payloads);
// ok=false means the line isn't Codex-shaped.
func renderCodexEntry(raw []byte) ([]string, bool) {
	var e struct {
		Type    string `json:"type"`
		Payload struct {
			Type      string `json:"type"`
			Role      string `json:"role"`
			Name      string `json:"name"`
			Input     string `json:"input"`
			Arguments string `json:"arguments"`
			Output    string `json:"output"`
			Content   []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &e) != nil || e.Type == "user" || e.Type == "assistant" {
		return nil, false
	}
	if e.Type != "response_item" {
		return nil, true
	}
	p := e.Payload
	switch p.Type {
	case "message":
		var out []string
		for _, c := range p.Content {
			t := strings.TrimSpace(c.Text)
			switch {
			case p.Role == "user" && userVisible(t) && !strings.HasPrefix(t, "<"):
				out = append(out, "User: "+t)
			case p.Role == "assistant" && t != "":
				out = append(out, "Codex: "+t)
			}
		}
		return out, true
	case "custom_tool_call":
		return []string{fmt.Sprintf("Codex ran %s: %s", p.Name, oneLine(p.Input, 200))}, true
	case "function_call":
		return []string{fmt.Sprintf("Codex ran %s: %s", p.Name, oneLine(p.Arguments, 200))}, true
	case "custom_tool_call_output", "function_call_output":
		return []string{"→ " + oneLine(p.Output, 400)}, true
	}
	return nil, true
}
