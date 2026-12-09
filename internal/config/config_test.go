package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Auto-update is on unless the user turned it off (config.toml auto_update).
func TestAutoUpdateToggle(t *testing.T) {
	t.Setenv("INTERCOM_HOME", t.TempDir())
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.AutoUpdateEnabled() {
		t.Fatal("auto-update must default to on")
	}
	c.SetAutoUpdate(false)
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(Home(), "config.toml"))
	if !strings.Contains(string(b), "auto_update = false") {
		t.Fatalf("config.toml:\n%s", b)
	}
	c2, _ := Load()
	if c2.AutoUpdateEnabled() {
		t.Fatal("off must persist")
	}
	c2.SetAutoUpdate(true)
	_ = c2.Save()
	c3, _ := Load()
	if !c3.AutoUpdateEnabled() {
		t.Fatal("on must persist")
	}
}
