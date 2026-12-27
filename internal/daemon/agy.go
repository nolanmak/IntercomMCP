package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"

	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// Antigravity CLI specifics: its hooks, transcript and stream-json output (spike S8).

// normalizeAgyEvent maps agy's hooks onto Claude-shaped events. An event returned as "" is ignored.
func normalizeAgyEvent(event string, payload []byte) (string, []byte) {
	var p struct {
		ID         string `json:"conversationId"`
		Root       string `json:"rootConversationId"`
		Cwd        string `json:"cwd"`
		Transcript string `json:"transcriptPath"`
		Invocation int    `json:"invocationNum"`
		Prompt     string `json:"lastUserInput"`
		FullyIdle  *bool  `json:"fullyIdle"`
	}
	if json.Unmarshal(payload, &p) != nil || p.ID == "" || (p.Root != "" && p.Root != p.ID) {
		return "", payload // unreadable, or a subagent, which is not a session
	}
	out := map[string]any{"session_id": p.ID, "cwd": p.Cwd, "transcript_path": p.Transcript}
	switch event {
	case "SessionStart":
	case "PreInvocation":
		// Fires for every model call. The first of a turn is the turn start; later ones follow a
		// tool call or a message delivered at turn end.
		if p.Invocation != 0 {
			return "", payload
		}
		event, out["prompt"] = "UserPromptSubmit", p.Prompt
	case "Stop":
		// Background commands still running: agy continues by itself and stops again after them.
		if p.FullyIdle != nil && !*p.FullyIdle {
			event = "Pause"
			break
		}
		out["last_assistant_message"] = agyTurnText(p.Transcript)
	default:
		return "", payload
	}
	b, _ := json.Marshal(out)
	return event, b
}

// maxAgyTail bounds how much of a transcript is read for one turn's final text.
const maxAgyTail = 1 << 20

// agyTurnText returns the last answer since the last user prompt in an agy transcript, or "". The
// Stop hook doesn't carry it, but the transcript is complete by then.
func agyTurnText(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() > maxAgyTail {
		if _, err := f.Seek(-maxAgyTail, io.SeekEnd); err != nil {
			return ""
		}
	}
	b, _ := io.ReadAll(io.LimitReader(f, maxAgyTail))
	text := ""
	for _, line := range bytes.Split(b, []byte("\n")) {
		var e struct {
			Type    string `json:"type"`
			Content string `json:"content"`
		}
		if json.Unmarshal(line, &e) != nil {
			continue // also the first line of a tail, cut in the middle
		}
		switch {
		case e.Type == "USER_INPUT":
			text = ""
		case e.Type == "PLANNER_RESPONSE" && strings.TrimSpace(e.Content) != "":
			text = strings.TrimSpace(e.Content)
		}
	}
	return text
}

// agy reads `--output-format stream-json` lines.
func (n *normalizer) agy(b []byte) ([]sockapi.WatchEvent, bool) {
	var ev struct {
		Event string `json:"event"`
		Step  struct {
			State string `json:"state"`
			Type  string `json:"step_type"`
			Text  string `json:"text_delta"`
			Tool  struct {
				Name   string          `json:"name"`
				Params json.RawMessage `json:"parameters"`
				Output string          `json:"output"`
				Error  struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"tool_info"`
		} `json:"step_update"`
	}
	if json.Unmarshal(b, &ev) != nil {
		return nil, false
	}
	switch ev.Event {
	case "init", "result":
		return nil, true
	case "step_update":
	default:
		return nil, false
	}
	s := ev.Step
	switch s.Type {
	case "agent_response":
		n.text.WriteString(s.Text)
		if s.State == "ACTIVE" {
			return nil, true
		}
		text := strings.TrimSpace(n.text.String())
		n.text.Reset()
		if text == "" {
			return nil, true
		}
		return []sockapi.WatchEvent{{Kind: "run.text", Text: text}}, true
	case "tool":
		if s.State == "ACTIVE" {
			return []sockapi.WatchEvent{{Kind: "run.tool", Tool: s.Tool.Name, Text: compactJSON(s.Tool.Params)}}, true
		}
		return []sockapi.WatchEvent{{Kind: "run.tool_result", Tool: s.Tool.Name, Text: orStr(s.Tool.Error.Message, s.Tool.Output)}}, true
	}
	return nil, true // user input and other steps have nothing to show
}
