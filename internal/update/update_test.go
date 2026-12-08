package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNewer(t *testing.T) {
	cases := []struct {
		cur, latest string
		want        bool
	}{
		{"0.2.0", "v0.3.0", true},
		{"0.3.0", "v0.3.0", false},
		{"0.3.1", "v0.3.0", false},
		{"0.3.9", "v0.3.10", true},
		{"0.9.0", "v1.0.0", true},
		{"dev", "v0.3.0", false}, // never replace a development build
		{"0.3.0", "garbage", false},
	}
	for _, c := range cases {
		if got := Newer(c.cur, c.latest); got != c.want {
			t.Errorf("Newer(%q,%q)=%v", c.cur, c.latest, got)
		}
	}
}

func tgz(t *testing.T, body []byte) []byte {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "README.md", Mode: 0o644, Size: 2})
	_, _ = tw.Write([]byte("hi"))
	_ = tw.WriteHeader(&tar.Header{Name: "intercom", Mode: 0o755, Size: int64(len(body))})
	_, _ = tw.Write(body)
	tw.Close()
	gz.Close()
	return b.Bytes()
}

// fakeGitHub serves releases/latest, the archive and checksums.
func fakeGitHub(t *testing.T, tag string, archive []byte, badSum bool) *httptest.Server {
	asset := fmt.Sprintf("intercom_%s_%s_%s.tar.gz", strings.TrimPrefix(tag, "v"), runtime.GOOS, runtime.GOARCH)
	sum := sha256.Sum256(archive)
	hexsum := hex.EncodeToString(sum[:])
	if badSum {
		hexsum = strings.Repeat("0", 64)
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			fmt.Fprintf(w, `{"tag_name":%q,"assets":[{"name":%q,"browser_download_url":"%s/dl/%s"},{"name":"checksums.txt","browser_download_url":"%s/dl/checksums.txt"}]}`,
				tag, asset, srv.URL, asset, srv.URL)
		case strings.HasSuffix(r.URL.Path, "/dl/checksums.txt"):
			fmt.Fprintf(w, "%s  %s\n%s  intercom_other.tar.gz\n", hexsum, asset, strings.Repeat("1", 64))
		case strings.HasSuffix(r.URL.Path, "/dl/"+asset):
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestApplyReplacesBinary(t *testing.T) {
	srv := fakeGitHub(t, "v0.4.0", tgz(t, []byte("NEW BINARY")), false)
	exe := filepath.Join(t.TempDir(), "intercom")
	_ = os.WriteFile(exe, []byte("OLD"), 0o755)
	u := &Updater{API: srv.URL, Repo: "o/r", Current: "0.3.0", Exe: exe, Client: srv.Client()}
	res, err := u.Run(false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Updated || res.Latest != "v0.4.0" {
		t.Fatalf("%+v", res)
	}
	b, _ := os.ReadFile(exe)
	fi, _ := os.Stat(exe)
	if string(b) != "NEW BINARY" || fi.Mode().Perm()&0o100 == 0 {
		t.Fatalf("binary=%q mode=%v", b, fi.Mode())
	}
}

func TestCheckOnlyAndUpToDate(t *testing.T) {
	srv := fakeGitHub(t, "v0.4.0", tgz(t, []byte("NEW")), false)
	exe := filepath.Join(t.TempDir(), "intercom")
	_ = os.WriteFile(exe, []byte("OLD"), 0o755)
	u := &Updater{API: srv.URL, Repo: "o/r", Current: "0.3.0", Exe: exe, Client: srv.Client()}
	if res, err := u.Run(true); err != nil || res.Updated || !res.Available {
		t.Fatalf("check: %+v %v", res, err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "OLD" {
		t.Fatal("check-only must not replace")
	}
	u.Current = "0.4.0"
	if res, _ := u.Run(false); res.Updated || res.Available {
		t.Fatalf("up to date: %+v", res)
	}
}

func TestChecksumMismatchKeepsBinary(t *testing.T) {
	srv := fakeGitHub(t, "v0.4.0", tgz(t, []byte("EVIL")), true)
	exe := filepath.Join(t.TempDir(), "intercom")
	_ = os.WriteFile(exe, []byte("OLD"), 0o755)
	u := &Updater{API: srv.URL, Repo: "o/r", Current: "0.3.0", Exe: exe, Client: srv.Client()}
	if _, err := u.Run(false); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("want checksum error, got %v", err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "OLD" {
		t.Fatal("binary replaced despite bad checksum")
	}
}
