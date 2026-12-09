// Package update implements `intercom update`: replace this binary with the
// latest GitHub release when it is newer, after verifying its checksum.
package update

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Updater checks and applies releases.
type Updater struct {
	API     string // https://api.github.com
	Repo    string // owner/name
	Current string // running version ("0.3.0"; "dev" never updates)
	Exe     string // path of the binary to replace
	Client  *http.Client
}

// Result says what happened.
type Result struct {
	Latest    string
	Available bool // a newer release exists
	Updated   bool // the binary was replaced
}

// parse returns major, minor, patch of "v1.2.3" / "1.2.3".
func parse(v string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(v), "v"), ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(strings.SplitN(p, "-", 2)[0])
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// Newer reports whether latest is a newer release than current. A current
// version that isn't a release (e.g. "dev") is never replaced.
func Newer(current, latest string) bool {
	c, ok1 := parse(current)
	l, ok2 := parse(latest)
	if !ok1 || !ok2 {
		return false
	}
	for i := range c {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	return false
}

type release struct {
	Tag    string `json:"tag_name"`
	Assets []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

func (u *Updater) get(url string) ([]byte, error) {
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "intercom-updater")
	resp, err := u.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 200<<20))
}

// Run checks the latest release and, unless checkOnly, installs it.
func (u *Updater) Run(checkOnly bool) (*Result, error) {
	if u.Client == nil {
		u.Client = &http.Client{Timeout: 2 * time.Minute}
	}
	b, err := u.get(strings.TrimRight(u.API, "/") + "/repos/" + u.Repo + "/releases/latest")
	if err != nil {
		return nil, err
	}
	var rel release
	if err := json.Unmarshal(b, &rel); err != nil {
		return nil, fmt.Errorf("release: %w", err)
	}
	res := &Result{Latest: rel.Tag, Available: Newer(u.Current, rel.Tag)}
	if !res.Available || checkOnly {
		return res, nil
	}
	asset := fmt.Sprintf("intercom_%s_%s_%s.tar.gz", strings.TrimPrefix(rel.Tag, "v"), runtime.GOOS, runtime.GOARCH)
	var assetURL, sumsURL string
	for _, a := range rel.Assets {
		switch a.Name {
		case asset:
			assetURL = a.URL
		case "checksums.txt":
			sumsURL = a.URL
		}
	}
	if assetURL == "" || sumsURL == "" {
		return nil, fmt.Errorf("release %s has no %s or checksums.txt", rel.Tag, asset)
	}
	archive, err := u.get(assetURL)
	if err != nil {
		return nil, err
	}
	sums, err := u.get(sumsURL)
	if err != nil {
		return nil, err
	}
	if err := verify(archive, sums, asset); err != nil {
		return nil, err
	}
	bin, err := extract(archive)
	if err != nil {
		return nil, err
	}
	if err := replace(u.Exe, bin); err != nil {
		return nil, err
	}
	res.Updated = true
	return res, nil
}

func verify(archive, sums []byte, asset string) error {
	sc := bufio.NewScanner(strings.NewReader(string(sums)))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && f[1] == asset {
			sum := sha256.Sum256(archive)
			if hex.EncodeToString(sum[:]) != strings.ToLower(f[0]) {
				return errors.New("checksum mismatch for " + asset)
			}
			return nil
		}
	}
	return errors.New("checksum missing for " + asset)
}

func extract(archive []byte) ([]byte, error) {
	gz, err := gzip.NewReader(strings.NewReader(string(archive)))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err != nil {
			return nil, fmt.Errorf("archive has no intercom binary: %w", err)
		}
		if filepath.Base(h.Name) == "intercom" && h.Typeflag == tar.TypeReg {
			return io.ReadAll(io.LimitReader(tr, 200<<20))
		}
	}
}

// replace writes bin next to exe and renames it over exe (atomic on one filesystem).
func replace(exe string, bin []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(exe), ".intercom-update-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(bin); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), exe)
}
