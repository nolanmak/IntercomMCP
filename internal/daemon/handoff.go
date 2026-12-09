package daemon

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

const switchHistoryLimit = 60000

// renderSwitchHistory returns text from complete transcript records and the
// byte offset after the last complete record.
func renderSwitchHistory(path string, offset int64) (string, int64) {
	f, err := os.Open(path)
	if err != nil {
		return "", offset
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", offset
	}
	if offset > info.Size() {
		offset = 0
	}
	if _, err := f.Seek(offset, 0); err != nil {
		return "", offset
	}
	reader := bufio.NewReader(io.LimitReader(f, info.Size()-offset))
	var history []rune
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			break
		}
		offset += int64(len(line))
		role, text := transcriptText(line)
		if text == "" {
			continue
		}
		if len(history) > 0 {
			history = append(history, '\n')
		}
		history = append(history, []rune(role+": "+text)...)
		if excess := len(history) - switchHistoryLimit; excess > 0 {
			history = history[excess:]
		}
	}
	return string(history), offset
}

func transcriptText(line []byte) (string, string) {
	var record struct {
		Type    string `json:"type"`
		IsMeta  bool   `json:"isMeta"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &record) != nil || record.IsMeta {
		return "", ""
	}
	var role string
	switch record.Type {
	case "user":
		role = "User"
	case "assistant":
		role = "Assistant"
	default:
		return "", ""
	}
	var text string
	if json.Unmarshal(record.Message.Content, &text) != nil {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(record.Message.Content, &blocks) != nil {
			return "", ""
		}
		var parts []string
		for _, block := range blocks {
			if block.Type == "text" {
				parts = append(parts, block.Text)
			}
		}
		text = strings.Join(parts, "\n")
	}
	return role, strings.TrimSpace(text)
}

func switchPermissionMode(mode string) string {
	switch mode {
	case "default", "plan", "dontAsk":
		return "default"
	case "acceptEdits":
		return "edits"
	case "bypassPermissions":
		return "bypass"
	default:
		return ""
	}
}

func renderActivity(events []sockapi.WatchEvent, id string) string {
	const maxEntries = 20
	var lines []string
	for _, ev := range events {
		if ev.MsgID != id || ev.Kind != "run.tool" {
			continue
		}
		text := strings.Join(strings.Fields(ev.Text), " ")
		if utf8.RuneCountInString(text) > 300 {
			text = string([]rune(text)[:300]) + "…"
		}
		if ev.Tool == "shell" {
			lines = append(lines, "$ "+text)
		} else {
			lines = append(lines, strings.TrimSpace(ev.Tool+" "+text))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "Activity:\n" + strings.Join(lines[max(0, len(lines)-maxEntries):], "\n")
}
