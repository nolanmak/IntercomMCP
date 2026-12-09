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
