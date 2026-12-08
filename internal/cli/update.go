package cli

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/nolanmak/IntercomMCP/internal/update"
)

// cmdUpdate runs `intercom update [--check] [--quiet]`: install the latest
// GitHub release if it is newer, then restart the daemon.
func cmdUpdate(args []string) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	check := fs.Bool("check", false, "only report whether an update is available")
	quiet := fs.Bool("quiet", false, "print only when something changes")
	if fs.Parse(args) != nil {
		return 2
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "update:", err)
		return 1
	}
	u := &update.Updater{API: "https://api.github.com", Repo: "nolanmak/IntercomMCP", Current: Version, Exe: exe}
	res, err := u.Run(*check)
	if err != nil {
		fmt.Fprintln(os.Stderr, "update:", err)
		return 1
	}
	switch {
	case res.Updated:
		fmt.Printf("updated intercom %s -> %s (%s)\n", Version, res.Latest, exe)
		restartDaemon()
	case res.Available:
		fmt.Printf("update available: %s -> %s\n", Version, res.Latest)
	case !*quiet:
		fmt.Printf("intercom %s is up to date (latest %s)\n", Version, res.Latest)
	}
	return 0
}

func restartDaemon() {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("launchctl", "kickstart", "-k", fmt.Sprintf("gui/%d/ai.intercom.daemon", os.Getuid()))
	case "linux":
		cmd = exec.Command("systemctl", "--user", "restart", "intercom.service")
	default:
		return
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "update: restart daemon: %v: %s\n", err, out)
	}
}
