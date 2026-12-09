package cli

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// cmdSwitch runs `intercom switch [target|back] [prompt…]` (§8.5, D32).
func cmdSwitch(args []string) int {
	args = splitSwitchArgs(args)
	if len(args) >= 2 && args[0] != "back" {
		return askPrefixed(args) // one message, no switch
	}
	target := ""
	if len(args) == 1 {
		target = args[0]
	}
	resp, err := sockapi.Call(sockapi.Request{Op: sockapi.OpSwitch, Caller: askCaller(), Target: target}, 10*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !resp.OK {
		fmt.Fprintln(os.Stderr, "switch:", resp.Error)
		switch resp.Code {
		case "no_session":
			return 4
		case "bad_target", "unsupported":
			return 2
		}
		return 1
	}
	switch {
	case resp.Address != "":
		fmt.Printf("Now talking to %s. Type normally; replies show as \"%s: …\". /switch back to return.\n", resp.Address, resp.Address)
	case target == "":
		fmt.Println("Not switched: messages go to this session's own agent. /switch <" + strings.Join([]string{"claude", "codex", "google", "glm"}, "|") + "> to change.")
	default:
		fmt.Println("Back: messages go to this session's own agent again.")
	}
	return 0
}

// splitSwitchArgs splits a single quoted "$ARGUMENTS" string into the target and
// the message, so the slash command never passes text through shell globbing.
func splitSwitchArgs(args []string) []string {
	if len(args) != 1 {
		return args
	}
	a := strings.TrimSpace(args[0])
	if a == "" {
		return nil
	}
	target, rest, ok := strings.Cut(a, " ")
	if !ok {
		return []string{a}
	}
	return []string{target, strings.TrimSpace(rest)}
}
