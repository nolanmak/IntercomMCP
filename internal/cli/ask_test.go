package cli

import "testing"

func TestCleanReply(t *testing.T) {
	if got := cleanReply("[auto-reply: final message of the turn]\nThe bug is on line 2."); got != "The bug is on line 2." {
		t.Fatalf("%q", got)
	}
	if got := cleanReply("explicit answer"); got != "explicit answer" {
		t.Fatalf("%q", got)
	}
}

func TestSplitSwitchArgs(t *testing.T) {
	// The slash command passes "$ARGUMENTS" as one quoted string (no shell globbing).
	got := splitSwitchArgs([]string{"google In one sentence, what is the bug in calc.py?"})
	if len(got) != 2 || got[0] != "google" || got[1] != "In one sentence, what is the bug in calc.py?" {
		t.Fatalf("%q", got)
	}
	if got := splitSwitchArgs([]string{"codex"}); len(got) != 1 || got[0] != "codex" {
		t.Fatalf("%q", got)
	}
	if got := splitSwitchArgs([]string{""}); len(got) != 0 {
		t.Fatalf("%q", got)
	}
	if got := splitSwitchArgs([]string{"glm", "two", "words"}); len(got) != 3 {
		t.Fatalf("already split: %q", got)
	}
}

func TestCodexThreadIdentifiesCaller(t *testing.T) {
	t.Setenv("INTERCOM_SESSION_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "01a25dd7-codex")
	if c := callerFromEnv(); c.SessionID != "01a25dd7-codex" {
		t.Fatalf("%+v", c)
	}
}
