package setup

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/nolanmak/IntercomMCP/internal/config"
)

const updateLabel = "ai.intercom.update"

// updatePlist is the LaunchAgent that runs `intercom update` every 10 minutes.
func updatePlist(bin string) string {
	logf := filepath.Join(config.LogDir(), "update.log")
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key><array><string>%s</string><string>update</string><string>--quiet</string></array>
  <key>RunAtLoad</key><true/>
  <key>StartInterval</key><integer>600</integer>
  <key>EnvironmentVariables</key><dict>
    <key>PATH</key><string>%s</string>
    <key>INTERCOM_HOME</key><string>%s</string>
  </dict>
  <key>StandardOutPath</key><string>%s</string>
  <key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, updateLabel, bin, pathEnv(), config.Home(), logf, logf)
}

// updateSystemdUnits returns the service and timer for Linux.
func updateSystemdUnits(bin string) (string, string) {
	svc := fmt.Sprintf(`[Unit]
Description=intercom auto-update

[Service]
Type=oneshot
ExecStart=%s update --quiet
Environment=PATH=%s
Environment=INTERCOM_HOME=%s
`, bin, pathEnv(), config.Home())
	timer := `[Unit]
Description=intercom auto-update every 10 minutes

[Timer]
OnBootSec=2min
OnUnitActiveSec=10min

[Install]
WantedBy=timers.target
`
	return svc, timer
}

func installUpdateLaunchd(bin string) error {
	dir := filepath.Join(home(), "Library", "LaunchAgents")
	_ = os.MkdirAll(dir, 0o755)
	plist := filepath.Join(dir, updateLabel+".plist")
	if err := os.WriteFile(plist, []byte(updatePlist(bin)), 0o644); err != nil {
		return err
	}
	if !reloadUpdateJob() {
		return nil // the running job keeps going; launchd reads the new file next load
	}
	uid := fmt.Sprint(os.Getuid())
	_ = exec.Command("launchctl", "bootout", "gui/"+uid+"/"+updateLabel).Run()
	if out, err := exec.Command("launchctl", "bootstrap", "gui/"+uid, plist).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootstrap: %v: %s", err, out)
	}
	return nil
}

func installUpdateSystemd(bin string) error {
	dir := filepath.Join(home(), ".config", "systemd", "user")
	_ = os.MkdirAll(dir, 0o755)
	svc, timer := updateSystemdUnits(bin)
	if err := os.WriteFile(filepath.Join(dir, "intercom-update.service"), []byte(svc), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "intercom-update.timer"), []byte(timer), 0o644); err != nil {
		return err
	}
	for _, args := range [][]string{{"--user", "daemon-reload"}, {"--user", "enable", "--now", "intercom-update.timer"}} {
		if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl: %v: %s", err, out)
		}
	}
	return nil
}

// reloadUpdateJob is false when setup runs inside the update job itself
// (launchd sets XPC_SERVICE_NAME to the job's label): unloading it there would
// kill the running update and leave the job unloaded.
func reloadUpdateJob() bool { return os.Getenv("XPC_SERVICE_NAME") != updateLabel }
