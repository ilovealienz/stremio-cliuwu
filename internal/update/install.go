package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"stremio-cliuwu/internal/stremio"
)

const downloadBase = "https://github.com/ilovealienz/stremio-cliuwu/releases/download/"

// Swapped out by tests.
var (
	executable = os.Executable
	onWindows  = runtime.GOOS == "windows"
	rename     = os.Rename
)

// maxBinary caps the download; releases are around 9 MB.
var maxBinary int64 = 64 << 20

// AssetName is the release file built for this OS and CPU.
func AssetName() string {
	name := "stremio-cliuwu-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

// Managed names what installed the binary at path, when that's something
// other than a release download, which then owns its updates.
func Managed(path string) string {
	p := filepath.ToSlash(path)
	l := strings.ToLower(p)
	switch {
	case strings.HasPrefix(p, "/nix/store/"):
		return "Nix"
	case strings.Contains(p, "/Cellar/") || strings.Contains(p, "/homebrew/") || strings.Contains(p, "/linuxbrew/"):
		return "Homebrew"
	case strings.Contains(l, "/scoop/apps/"):
		return "Scoop"
	case strings.Contains(l, "/microsoft/winget/packages/"):
		return "winget"
	case strings.HasPrefix(p, "/usr/bin/") || strings.HasPrefix(p, "/usr/sbin/") || strings.HasPrefix(p, "/bin/"):
		return "your package manager"
	}
	return ""
}

type release struct {
	TagName string `json:"tag_name"`
	Draft   bool   `json:"draft"`
	Assets  []struct {
		Name   string `json:"name"`
		Digest string `json:"digest"` // "sha256:<hex>"; missing on releases before mid 2025
	} `json:"assets"`
}

// Install replaces the running binary with the latest release when it's
// newer, and returns that release's tag. The running program carries on as
// it was; the new one is used from the next start.
func Install(say func(string)) (string, error) {
	exe, err := executable()
	if err != nil {
		return "", err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	if by := Managed(exe); by != "" {
		return "", fmt.Errorf("installed by %s; update it there", by)
	}

	var rel release
	if err := stremio.GetJSONTimeout(releasesURL, &rel, 15*time.Second); err != nil {
		return "", fmt.Errorf("couldn't ask GitHub for the latest release: %w", err)
	}
	if rel.TagName == "" || rel.Draft {
		return "", errors.New("GitHub didn't name a latest release")
	}
	switch Compare(Version, rel.TagName) {
	case Current:
		return rel.TagName, errUpToDate
	case Ahead:
		return "", fmt.Errorf("this build (%s) is newer than the latest release (%s)", Version, rel.TagName)
	case Unknown:
		return "", errors.New("a dev build can't update itself; use the install script")
	}

	asset, digest := AssetName(), ""
	found := false
	for _, a := range rel.Assets {
		if a.Name == asset {
			found, digest = true, strings.TrimPrefix(a.Digest, "sha256:")
		}
	}
	if !found {
		return "", fmt.Errorf("%s has no %s", rel.TagName, asset)
	}

	base := downloadBase + rel.TagName + "/"
	sums, err := fetch(base+"checksums.txt", 1<<16)
	if err != nil {
		return "", fmt.Errorf("couldn't download checksums.txt: %w", err)
	}
	want := checksumFor(sums, asset)
	if want == "" {
		return "", fmt.Errorf("checksums.txt has no entry for %s", asset)
	}
	if digest != "" && digest != want {
		return "", fmt.Errorf("checksums.txt and GitHub disagree about %s", asset)
	}

	// Next to the binary, so the swap is a rename on one filesystem.
	dir := filepath.Dir(exe)
	tmp, err := os.CreateTemp(dir, ".stremio-cliuwu.new-*")
	if err != nil {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return "", fmt.Errorf("can't write to %s (%v)", dir, err)
	}
	defer os.Remove(tmp.Name()) // fails harmlessly once it's been renamed
	err = download(base+asset, tmp, want, say)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	mode := os.FileMode(0755)
	if fi, err := os.Stat(exe); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return "", err
	}
	if err := swap(tmp.Name(), exe); err != nil {
		return "", err
	}
	updateMu.Lock()
	updateCache, updateAt, updateLoaded = Info{State: Installed, Latest: rel.TagName}, time.Now(), true
	updateMu.Unlock()
	return rel.TagName, nil
}

var errUpToDate = errors.New("already up to date")

// IsUpToDate reports whether Install found nothing newer.
func IsUpToDate(err error) bool { return errors.Is(err, errUpToDate) }

// swap moves next over exe. Windows can't replace a running exe but can
// rename it, so it goes to exe.old first and is deleted on the next start.
func swap(next, exe string) error {
	if !onWindows {
		return rename(next, exe)
	}
	old := exe + ".old"
	os.Remove(old)
	if err := rename(exe, old); err != nil {
		return fmt.Errorf("couldn't move %s aside: %w", exe, err)
	}
	if err := rename(next, exe); err != nil {
		rename(old, exe)
		return err
	}
	return nil
}

// RemoveOld deletes what a Windows update left behind.
func RemoveOld() {
	if !onWindows {
		return
	}
	if exe, err := executable(); err == nil {
		os.Remove(exe + ".old")
	}
}

func checksumFor(sums []byte, asset string) string {
	for _, line := range strings.Split(string(sums), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && (f[1] == asset || f[1] == "*"+asset) && isSHA256(f[0]) {
			return f[0]
		}
	}
	return ""
}

func isSHA256(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size && s == strings.ToLower(s)
}

// get uses the app's transport without its 15s whole-request limit, which a
// 9 MB download on a slow line would hit.
func get(u string) (*http.Response, context.CancelFunc, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	r, err := (&http.Client{Transport: stremio.HTTPClient.Transport}).Do(req)
	if err != nil {
		cancel()
		return nil, nil, stremio.CleanErr(err)
	}
	if r.StatusCode != http.StatusOK {
		r.Body.Close()
		cancel()
		return nil, nil, &stremio.HTTPError{Code: r.StatusCode}
	}
	return r, cancel, nil
}

func fetch(u string, limit int64) ([]byte, error) {
	r, cancel, err := get(u)
	if err != nil {
		return nil, err
	}
	defer cancel()
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = errors.New("too big")
	}
	return b, err
}

// download writes u to w, hashing as it goes so nothing is held in memory.
func download(u string, w io.Writer, want string, say func(string)) error {
	r, cancel, err := get(u)
	if err != nil {
		return fmt.Errorf("couldn't download %s: %w", fileName(u), err)
	}
	defer cancel()
	defer r.Body.Close()
	if say != nil {
		say("Downloading " + fileName(u) + "...")
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(r.Body, maxBinary+1))
	if err != nil {
		return fmt.Errorf("download failed: %w", stremio.CleanErr(err))
	}
	if n > maxBinary {
		return errors.New("download is far bigger than a release should be")
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("checksum mismatch for %s (expected %s, got %s)", fileName(u), want, got)
	}
	if f, ok := w.(*os.File); ok {
		return f.Sync()
	}
	return nil
}

func fileName(u string) string { return u[strings.LastIndex(u, "/")+1:] }
