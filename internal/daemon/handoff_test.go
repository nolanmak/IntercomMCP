package daemon

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func TestSwitchHistoryDelta(t *testing.T) {
	d, _ := newTestDaemon(t)
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	first := "{\"type\":\"user\",\"message\":{\"content\":\"first request\"}}\n" +
		"{\"type\":\"assistant\",\"message\":{\"content\":[{\"type\":\"thinking\",\"text\":\"private reasoning\"},{\"type\":\"text\",\"text\":\"working on it\"}]}}\n"
	if err := os.WriteFile(path, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	event(t, d, "claude", "SessionStart", "caller", 4321, map[string]any{"transcript_path": path})
	event(t, d, "claude", "UserPromptSubmit", "caller", 4321, map[string]any{"permission_mode": "acceptEdits"})
	caller := d.sessions["caller"]
	sendSwitch := func(prompt string) *Msg {
		t.Helper()
		id, fail := d.askSend(caller, caller.SessionID, "codex", "codex", "", caller.Cwd, sockapi.Request{Prompt: prompt, SwitchAsk: true})
		if fail != nil {
			t.Fatal(fail)
		}
		return d.st.getMsg(id, "in")
	}
	m := sendSwitch("continue")
	if body := m.Env.Body; !strings.Contains(body, "User: first request") || !strings.Contains(body, "Assistant: working on it") ||
		!strings.HasSuffix(body, "continue") || strings.Contains(body, "private reasoning") {
		t.Fatalf("first hand-off: %q", body)
	}
	if mode := d.st.askPermission(m.ID); mode != "edits" {
		t.Fatalf("queued permission = %q", mode)
	}
	delta := "{\"type\":\"user\",\"message\":{\"content\":[{\"type\":\"text\",\"text\":\"new context\"}]}}\n"
	if err := os.WriteFile(path, []byte(first+delta), 0600); err != nil {
		t.Fatal(err)
	}
	if body := sendSwitch("follow up").Env.Body; strings.Contains(body, "first request") || !strings.Contains(body, "User: new context") {
		t.Fatalf("second hand-off: %q", body)
	}
	if body := sendSwitch("again").Env.Body; body != "again" {
		t.Fatalf("empty delta: %q", body)
	}
}

func TestSwitchHistoryLeavesPartialRecordForNextRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	first := `{"type":"user","message":{"content":"first"}}` + "\n"
	partial := `{"type":"assistant","message":{"content":"second`
	if err := os.WriteFile(path, []byte(first+partial), 0600); err != nil {
		t.Fatal(err)
	}
	history, off := renderSwitchHistory(path, 0)
	if history != "User: first" || off != int64(len(first)) {
		t.Fatalf("first read: %q @ %d", history, off)
	}
	if err := os.WriteFile(path, []byte(first+partial+`"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if history, _ := renderSwitchHistory(path, off); history != "Assistant: second" {
		t.Fatalf("completed record: %q", history)
	}
}

func TestSwitchHistoryCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	line := `{"type":"assistant","message":{"content":"old ` + strings.Repeat("é", 61000) + ` newest"}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	history, off := renderSwitchHistory(path, 0)
	if utf8.RuneCountInString(history) != 60000 || !utf8.ValidString(history) ||
		!strings.HasSuffix(history, "newest") || off != int64(len(line)) {
		t.Fatalf("history size = %d, offset = %d", utf8.RuneCountInString(history), off)
	}
}

func TestSwitchPermissionMode(t *testing.T) {
	for input, want := range map[string]string{
		"default": "default", "plan": "default", "dontAsk": "default",
		"acceptEdits": "edits", "bypassPermissions": "bypass", "unknown": "", "": "",
	} {
		if got := switchPermissionMode(input); got != want {
			t.Errorf("%q: got %q, want %q", input, got, want)
		}
	}
	for _, tc := range []struct{ agent, mode, flags string }{
		{"codex", "acceptEdits", "-s workspace-write"},
		{"codex", "plan", "-s read-only"},
		{"agy", "acceptEdits", "--mode accept-edits"},
		{"agy", "bypassPermissions", "--dangerously-skip-permissions"},
	} {
		args, err := permissionArgs(tc.agent, switchPermissionMode(tc.mode))
		if err != nil || strings.Join(args, " ") != tc.flags {
			t.Errorf("%s %s: %v, %v", tc.agent, tc.mode, args, err)
		}
	}
}

func TestAskActivityAndFooter(t *testing.T) {
	d, _ := newTestDaemon(t)
	id, fail := d.askSend(nil, "cli", "codex", "codex", "", t.TempDir(), sockapi.Request{Prompt: "hello"})
	if fail != nil {
		t.Fatal(fail)
	}
	m := d.st.getMsg(id, "in")
	if wrapped := d.wrapMessage("codex", m); strings.Contains(wrapped, toolsFooter) ||
		!strings.HasSuffix(wrapped, "your final message is sent back automatically.") {
		t.Fatalf("ask wrapper: %s", wrapped)
	}
	env := &protocol.Envelope{Kind: protocol.KindPrompt, WantReply: true}
	if wrapped := d.wrapFor("codex", env); !strings.HasSuffix(wrapped, toolsFooter) {
		t.Fatalf("ordinary wrapper: %s", wrapped)
	}
	norm := newNormalizer("codex")
	for _, line := range []string{
		`{"type":"item.started","item":{"type":"command_execution","command":"ls"}}`,
		`{"type":"item.completed","item":{"type":"command_execution","aggregated_output":"raw output"}}`,
	} {
		for _, ev := range norm.line([]byte(line)) {
			ev.MsgID = id
			d.ring.emit(ev)
		}
	}
	for _, ev := range []sockapi.WatchEvent{
		{MsgID: "another", Kind: "run.tool", Tool: "shell", Text: "other command"},
		{MsgID: id, Kind: "run.text", Text: "final answer"},
	} {
		d.ring.emit(ev)
	}
	runAndAnswer(t, d, "final answer")
	if got := d.viewResp(id).Message.Activity; got != "Activity:\n$ ls" {
		t.Fatalf("activity: %q", got)
	}
}

func TestSwitchHistoryStoreMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE threads (
			caller TEXT NOT NULL, target TEXT NOT NULL, cwd TEXT NOT NULL,
			session_id TEXT NOT NULL, created INTEGER NOT NULL, last_used INTEGER NOT NULL,
			PRIMARY KEY (caller, target, cwd)
		);
		INSERT INTO threads VALUES ('source', 'codex', '/projects', 'destination', 1, 1);
		CREATE TABLE asks (id TEXT PRIMARY KEY, created INTEGER NOT NULL);
		INSERT INTO asks VALUES ('existing-ask', 1);
	`)
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}
	st, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.db.Close()
	if id, off := st.thread("source", "codex", "/projects"); id != "destination" || off != 0 {
		t.Fatalf("migrated thread: %q @ %d", id, off)
	}
	if !st.isAsk("existing-ask") || st.askPermission("existing-ask") != "" {
		t.Fatal("migrated ask must keep the default policy")
	}
}
