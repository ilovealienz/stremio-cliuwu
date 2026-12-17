package update

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"stremio-cliuwu/internal/stremio"
)

// fakeReleases serves a release API answer, checksums.txt and the asset by URL.
type fakeReleases struct {
	files map[string]string
	calls *atomic.Int32
}

func (f fakeReleases) RoundTrip(r *http.Request) (*http.Response, error) {
	f.calls.Add(1)
	rec := httptest.NewRecorder()
	if body, ok := f.files[r.URL.String()]; ok {
		rec.WriteString(body)
	} else {
		rec.WriteHeader(http.StatusNotFound)
	}
	return rec.Result(), nil
}

type fixture struct {
	exe   string
	files map[string]string
	calls *atomic.Int32
}

const newBinary = "new binary"

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// setup puts an old binary in a temp dir as the running exe and a v0.7.0
// release with a matching checksum on the fake GitHub.
func setup(t *testing.T) *fixture {
	dir := t.TempDir()
	f := &fixture{exe: filepath.Join(dir, "stremio-cliuwu"), calls: new(atomic.Int32)}
	if err := os.WriteFile(f.exe, []byte("old binary"), 0750); err != nil {
		t.Fatal(err)
	}
	asset := AssetName()
	f.files = map[string]string{
		releasesURL:                           fmt.Sprintf(`{"tag_name":"v0.7.0","assets":[{"name":"checksums.txt"},{"name":%q,"digest":"sha256:%s"}]}`, asset, sum(newBinary)),
		downloadBase + "v0.7.0/checksums.txt": sum("other") + "  stremio-cliuwu-plan9-amd64\n" + sum(newBinary) + "  " + asset + "\n",
		downloadBase + "v0.7.0/" + asset:      newBinary,
	}

	saved, savedVer, savedExe, savedWin, savedRename, savedMax := stremio.HTTPClient.Transport, Version, executable, onWindows, rename, maxBinary
	stremio.HTTPClient.Transport = fakeReleases{f.files, f.calls}
	Version = "0.6.9.4"
	executable = func() (string, error) { return f.exe, nil }
	t.Cleanup(func() {
		stremio.HTTPClient.Transport, Version, executable, onWindows, rename, maxBinary = saved, savedVer, savedExe, savedWin, savedRename, savedMax
		updateMu.Lock()
		updateLoaded = false
		updateMu.Unlock()
	})
	return f
}

func (f *fixture) installed(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(f.exe)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// noLeftovers fails if the download's temp file or a .old was left behind.
func (f *fixture) noLeftovers(t *testing.T) {
	t.Helper()
	ents, _ := os.ReadDir(filepath.Dir(f.exe))
	if len(ents) != 1 {
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Fatalf("left behind: %v", names)
	}
}

func TestInstall(t *testing.T) {
	f := setup(t)
	tag, err := Install(nil)
	if err != nil || tag != "v0.7.0" {
		t.Fatalf("got %q, %v", tag, err)
	}
	if got := f.installed(t); got != newBinary {
		t.Fatalf("binary is %q", got)
	}
	if fi, _ := os.Stat(f.exe); runtime.GOOS != "windows" && fi.Mode().Perm() != 0750 {
		t.Fatalf("mode %v, want the old file's 0750", fi.Mode().Perm())
	}
	RemoveOld() // the .old a real Windows run leaves
	f.noLeftovers(t)
	if got := check(); got.State != Installed || got.Latest != "v0.7.0" {
		t.Fatalf("settings would show %+v", got)
	}
}

func TestInstallWindowsMovesRunningExeAside(t *testing.T) {
	f := setup(t)
	onWindows = true
	var moves []string
	rename = func(from, to string) error {
		moves = append(moves, filepath.Base(from)+" > "+filepath.Base(to))
		return os.Rename(from, to)
	}
	if _, err := Install(nil); err != nil {
		t.Fatal(err)
	}
	if len(moves) != 2 || moves[0] != "stremio-cliuwu > stremio-cliuwu.old" {
		t.Fatalf("moves %q", moves)
	}
	if got := f.installed(t); got != newBinary {
		t.Fatalf("binary is %q", got)
	}
	// Deleted on the next start.
	RemoveOld()
	f.noLeftovers(t)
}

func TestInstallWindowsPutsExeBackOnFailure(t *testing.T) {
	f := setup(t)
	onWindows = true
	rename = func(from, to string) error {
		if strings.Contains(from, ".new-") {
			return errors.New("access denied")
		}
		return os.Rename(from, to)
	}
	if _, err := Install(nil); err == nil {
		t.Fatal("no error")
	}
	if got := f.installed(t); got != "old binary" {
		t.Fatalf("binary is %q", got)
	}
	f.noLeftovers(t)
}

func TestInstallRefuses(t *testing.T) {
	for _, c := range []struct {
		name, want string
		change     func(f *fixture)
	}{
		{"bad checksum", "checksum mismatch", func(f *fixture) {
			f.files[downloadBase+"v0.7.0/"+AssetName()] = "tampered"
		}},
		{"digest disagrees", "disagree", func(f *fixture) {
			f.files[releasesURL] = strings.Replace(f.files[releasesURL], sum(newBinary), sum("x"), 1)
		}},
		{"no checksums entry", "no entry", func(f *fixture) {
			f.files[downloadBase+"v0.7.0/checksums.txt"] = sum(newBinary) + "  stremio-cliuwu-plan9-amd64\n"
		}},
		{"no checksums.txt", "checksums.txt", func(f *fixture) {
			delete(f.files, downloadBase+"v0.7.0/checksums.txt")
		}},
		{"no asset", "has no", func(f *fixture) {
			f.files[releasesURL] = `{"tag_name":"v0.7.0","assets":[{"name":"stremio-cliuwu-plan9-amd64"}]}`
		}},
		{"too big", "bigger", func(f *fixture) {
			maxBinary = int64(len(newBinary)) - 1
		}},
		{"ahead", "newer than", func(f *fixture) { Version = "0.7.0-dev-abc1234" }},
		{"dev build", "dev build", func(f *fixture) { Version = "dev" }},
		{"draft", "didn't name", func(f *fixture) {
			f.files[releasesURL] = `{"tag_name":"v0.7.0","draft":true}`
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := setup(t)
			c.change(f)
			_, err := Install(nil)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if got := f.installed(t); got != "old binary" {
				t.Fatalf("binary is %q", got)
			}
			f.noLeftovers(t)
		})
	}
}

func TestInstallUpToDate(t *testing.T) {
	f := setup(t)
	Version = "0.7.0"
	if _, err := Install(nil); !IsUpToDate(err) {
		t.Fatalf("got %v", err)
	}
	if f.calls.Load() != 1 {
		t.Fatalf("%d requests, want only the release check", f.calls.Load())
	}
}

func TestInstallManaged(t *testing.T) {
	f := setup(t)
	executable = func() (string, error) { return "/nix/store/abc-stremio-cliuwu/bin/stremio-cliuwu", nil }
	if _, err := Install(nil); err == nil || !strings.Contains(err.Error(), "Nix") {
		t.Fatalf("got %v", err)
	}
	if f.calls.Load() != 0 {
		t.Fatal("asked GitHub anyway")
	}
}

func TestInstallUnwritable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs unix permissions without root")
	}
	f := setup(t)
	dir := filepath.Dir(f.exe)
	os.Chmod(dir, 0555)
	t.Cleanup(func() { os.Chmod(dir, 0755) })
	if _, err := Install(nil); err == nil || !strings.Contains(err.Error(), "can't write") {
		t.Fatalf("got %v", err)
	}
	if got := f.installed(t); got != "old binary" {
		t.Fatalf("binary is %q", got)
	}
}

// The symlink is followed, so the real file is replaced and the link kept.
func TestInstallThroughSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges")
	}
	f := setup(t)
	link := filepath.Join(t.TempDir(), "stremio-cliuwu")
	if err := os.Symlink(f.exe, link); err != nil {
		t.Fatal(err)
	}
	executable = func() (string, error) { return link, nil }
	if _, err := Install(nil); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("link replaced")
	}
	if got := f.installed(t); got != newBinary {
		t.Fatalf("binary is %q", got)
	}
}

func TestManaged(t *testing.T) {
	for path, want := range map[string]string{
		"/nix/store/abc-stremio-cliuwu-0.7/bin/stremio-cliuwu":                 "Nix",
		"/opt/homebrew/bin/stremio-cliuwu":                                     "Homebrew",
		"/usr/local/Cellar/stremio-cliuwu/0.7/bin/stremio-cliuwu":              "Homebrew",
		"/usr/bin/stremio-cliuwu":                                              "your package manager",
		"/home/pc/.local/bin/stremio-cliuwu":                                   "",
		"/usr/local/bin/stremio-cliuwu":                                        "",
		"/home/pc/stremio-cliuwu/stremio-cliuwu":                               "",
		`C:\Users\pc\scoop\apps\stremio-cliuwu\current\stremio-cliuwu.exe`:     "Scoop",
		`C:\Users\pc\AppData\Local\Programs\stremio-cliuwu\stremio-cliuwu.exe`: "",
	} {
		if runtime.GOOS != "windows" && strings.Contains(path, `\`) {
			path = strings.ReplaceAll(path, `\`, "/") // ToSlash only converts on Windows
		}
		if got := Managed(path); got != want {
			t.Errorf("Managed(%q) = %q, want %q", path, got, want)
		}
	}
}
