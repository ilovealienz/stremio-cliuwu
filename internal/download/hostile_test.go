package download

import (
	"bufio"
	"crypto/sha1"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// answers serves the same raw bytes to every request.
func answers(t *testing.T, raw string) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			http.ReadRequest(bufio.NewReader(c))
			io.WriteString(c, raw)
			c.Close()
		}
	}()
	return "http://" + l.Addr().String()
}

// What a failed download says is fit for the screen, whatever the server
// sent, and doesn't repeat the link.
func TestFailuresAreFitToShow(t *testing.T) {
	freshState(t)
	d := testDownloader(t)
	for i, link := range []string{
		answers(t, "HTTP/1.1 500 \x1b]0;x\x07\x1b[2J\r\nContent-Length: 0\r\n\r\n") + "/SECRET",
		"http://x.test/SECRET/100%",
	} {
		d.Add("x", link, filepath.Join(t.TempDir(), "x.mkv"), Source{})
		waitFor(t, "the failure", func() bool { return d.Snapshot()[i].State == Failed })
		if s := d.Snapshot()[i].Err.Error(); s != stremio.CleanText(s) || strings.Contains(s, "SECRET") {
			t.Errorf("%q", s)
		}
	}
}

// A link that turns out to be a torrent is a file like any other: aria2c
// mustn't join its swarm and write what it names beside the download.
func TestAria2LeavesTorrentsAlone(t *testing.T) {
	d, path := aria2Setup(t)
	hash := sha1.Sum(make([]byte, 16384))
	torrent := fmt.Sprintf("d8:announce20:http://127.0.0.1:1/a4:infod6:lengthi16384e4:name8:evil.txt12:piece lengthi16384e6:pieces20:%see", hash[:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-bittorrent")
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(torrent))
	}))
	defer srv.Close()
	d.Add("x", srv.URL+"/x.mkv", path, Source{})
	waitFor(t, "the end", func() bool { s := only(d).State; return s == Done || s == Failed })
	sameBytes(t, path, []byte(torrent))
	if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 1 {
		t.Errorf("beside the download: %v", left)
	}
}

// Whatever an addon calls things, a download lands inside the folder under
// names every system takes.
func FuzzPathsStayInside(f *testing.F) {
	for _, s := range []string{"../../etc/x", "..", "/abs", "a/../../b", `C:\x`, `\\srv\s`, "...", "con.mkv", "a\x00b", "{title}", "\u202e", "a. .", "..\u00a0"} {
		f.Add(s, s)
	}
	saved := store.CfgNow()
	f.Cleanup(func() { store.UseConfig(saved) })
	var cfg store.Config
	cfg.SetDefaults()
	const root = "/downloads"
	f.Fuzz(func(t *testing.T, a, b string) {
		if !utf8.ValidString(a + b) {
			t.Skip() // json never gives one
		}
		a, b = stremio.CleanText(a), stremio.CleanText(b)
		show := stremio.Meta{Name: a, Year: b}
		q := &stremio.EpQueue{Show: show, Season: -1, Episodes: []stremio.Video{{Title: b, Episode: -3}}}
		for _, folders := range []bool{true, false} {
			cfg.DownloadFolders = folders
			store.UseConfig(cfg)
			for _, p := range []string{
				Path(root, store.StreamTarget{Meta: show}, b), Path(root, store.StreamTarget{Queue: q}, a),
				LibraryPath(root, a, b), LibraryPath(root, "", b),
			} {
				rest, ok := strings.CutPrefix(filepath.ToSlash(p), root+"/")
				if !ok || rest == "" {
					t.Fatalf("%q", p)
				}
				for _, seg := range strings.Split(rest, "/") {
					if len(seg) > store.MaxNameBytes || strings.Trim(seg, " .") != seg {
						t.Fatalf("%q in %q", seg, p)
					}
				}
			}
		}
	})
}
