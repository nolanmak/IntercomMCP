package policy

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGlob(t *testing.T) {
	cases := []struct {
		g, s string
		ok   bool
	}{
		{"/a/**", "/a/b/c", true}, {"/a/**", "/a", true}, {"/a/*", "/a/b/c", false},
		{"mercury-*", "mercury-1", true}, {"mercury-*", "other", false},
	}
	for _, c := range cases {
		if globMatch(c.g, c.s) != c.ok {
			t.Errorf("%s ~ %s", c.g, c.s)
		}
	}
}

func TestLoaderReloadAndFailClosed(t *testing.T) {
	p := filepath.Join(t.TempDir(), "policy.toml")
	l := &Loader{Path: p}
	if !l.Get().Receive {
		t.Fatal("defaults receive")
	}
	_ = os.WriteFile(p, []byte("receive = false\n"), 0o600)
	if l.Get().Receive {
		t.Fatal("reload")
	}
	_ = os.WriteFile(p, []byte("receive = [\n"), 0o600)
	os.Chtimes(p, timeNowPlus(), timeNowPlus())
	pol := l.Get()
	if pol.Receive || pol.ParseError == "" {
		t.Fatal("fail closed")
	}
}

func TestSpawnRoots(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "proj")
	_ = os.Mkdir(sub, 0o700)
	p := Defaults()
	if _, err := p.CheckSpawn(sub); err == nil {
		t.Fatal("spawn disabled by default")
	}
	p.SpawnRoots = []string{root}
	if _, err := p.CheckSpawn(sub); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CheckSpawn("/"); err == nil {
		t.Fatal("outside roots")
	}
}

func timeNowPlus() (t time.Time) { return time.Now().Add(2 * time.Second) }
