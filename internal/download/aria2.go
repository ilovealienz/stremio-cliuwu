package download

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// aria2Conns is the connections per file. TorBox asks for 4 or less.
const aria2Conns = 4

var errNoAria2 = errors.New("aria2c not found — install it or turn it off under downloads in settings")

func aria2Path() (string, error) {
	p, err := exec.LookPath("aria2c")
	if err != nil {
		return "", errNoAria2
	}
	return p, nil
}

// Aria2Found reports whether aria2c is installed.
func Aria2Found() bool {
	_, err := aria2Path()
	return err == nil
}

// probe follows the link's redirects and reads its size and file name, and
// whether the server takes ranges, which resuming needs. aria2c asks the
// original link again for every connection, which for an addon's resolve link
// means asking the addon each time.
//
// It drops from headers what mustn't follow a redirect to another host.
func probe(ctx context.Context, link string, headers map[string]string) (final, name string, size int64, ranges bool, err error) {
	client := *downloadClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for hops := 0; hops < 10; hops++ {
		req, err := http.NewRequestWithContext(ctx, "GET", link, nil)
		if err != nil {
			return "", "", 0, false, linkErr(err)
		}
		req.Header.Set("User-Agent", downloadUA)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		req.Header.Set("Range", "bytes=0-0")
		res, err := client.Do(req)
		if err != nil {
			return "", "", 0, false, lost(err)
		}
		res.Body.Close()

		switch {
		case res.StatusCode >= 300 && res.StatusCode < 400:
			loc, err := res.Location()
			if err != nil {
				return "", "", 0, false, fmt.Errorf("server said %s", res.Status)
			}
			if !strings.HasSuffix("."+loc.Hostname(), "."+req.URL.Hostname()) {
				delete(headers, "Authorization")
				delete(headers, "Cookie")
			}
			link = loc.String()
			continue
		case res.StatusCode == http.StatusForbidden, res.StatusCode == http.StatusUnauthorized:
			return "", "", 0, false, fmt.Errorf("%s — the link may have expired, press R on the stream list to refetch", res.Status)
		case res.StatusCode >= 400:
			return "", "", 0, false, fmt.Errorf("server said %s", res.Status)
		case isPage(res):
			return "", "", 0, false, errWebPage
		}

		size = res.ContentLength
		if cr := res.Header.Get("Content-Range"); cr != "" {
			if i := strings.LastIndexByte(cr, '/'); i >= 0 {
				size, _ = strconv.ParseInt(cr[i+1:], 10, 64)
			}
		}
		if size < 0 {
			size = 0
		}
		name, _ = url.PathUnescape(path.Base(res.Request.URL.Path))
		return link, name, size, res.StatusCode == http.StatusPartialContent, nil
	}
	return "", "", 0, false, errors.New("too many redirects")
}

// aria2MaxPath is the longest path aria2c can write: MAX_PATH on Windows,
// no limit elsewhere. Go handles longer ones, so past it the built-in
// download is used.
var aria2MaxPath = func() int {
	if runtime.GOOS == "windows" {
		return 259
	}
	return 0
}()

// aria2Room is the space left at which a download that won't fit stops. On a
// full disk aria2c can't save its resume file, and the whole partial is lost.
var aria2Room uint64 = 64 << 20

// lowSpace reports a disk about to fill up before st is done.
func lowSpace(dir string, st aria2Status) bool {
	avail, ok := freeSpace(dir)
	need := uint64(max(st.Total-st.Completed, 0))
	return ok && (st.Total <= 0 || avail < need) && avail < max(aria2Room, 3*uint64(max(st.Speed, 0)))
}

// aria2Fits reports whether aria2c can write a download's files.
func aria2Fits(path string) bool {
	if aria2MaxPath == 0 {
		return true
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return len(utf16.Encode([]rune(path)))+partRoom <= aria2MaxPath
}

// aria2Proc is one running aria2c, its RPC endpoint and its one download.
type aria2Proc struct {
	cmd    *exec.Cmd
	port   int
	secret string
	gid    string
	exited chan struct{}
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// startAria2 runs aria2c and hands it the link over RPC rather than on the
// command line, where other users could read it.
func startAria2(bin, dir, out, link string, headers map[string]string) (*aria2Proc, error) {
	opts := map[string]any{"dir": dir, "out": out}
	if len(headers) > 0 {
		var hs []string
		for k, v := range headers {
			hs = append(hs, k+": "+v)
		}
		opts["header"] = hs
	}
	var lastErr error
	for try := 0; try < 3; try++ { // the port can be taken before aria2c binds it
		port, err := freePort()
		if err != nil {
			return nil, err
		}
		b := make([]byte, 16)
		rand.Read(b)
		p := &aria2Proc{port: port, secret: hex.EncodeToString(b), exited: make(chan struct{})}
		// not on argv, which other users can read
		conf, err := secretConf(p.secret)
		if err != nil {
			return nil, err
		}
		p.cmd = exec.Command(bin,
			"--conf-path="+conf, "--enable-rpc", "--rpc-listen-port="+strconv.Itoa(port),
			"--stop-with-process="+strconv.Itoa(os.Getpid()), "--quiet=true",
			"--file-allocation=none", "--continue=true", "--auto-file-renaming=false", "--allow-overwrite=false",
			"--follow-torrent=false", "--follow-metalink=false", // or a link to either starts what it names
			"--max-connection-per-server="+strconv.Itoa(aria2Conns), "--split="+strconv.Itoa(aria2Conns), "--min-split-size=8M",
			"--max-tries=5", "--retry-wait=2", "--connect-timeout=15", "--timeout=60", "--auto-save-interval=10",
			"--user-agent="+downloadUA)
		if err := p.cmd.Start(); err != nil {
			os.Remove(conf)
			return nil, fmt.Errorf("couldn't start aria2c: %w", err)
		}
		go func() { p.cmd.Wait(); close(p.exited) }()

		// Up once the RPC answers; gone at once if the port was taken.
		for i := 0; i < 50; i++ {
			if _, err := p.call("aria2.getVersion"); err == nil {
				os.Remove(conf)
				raw, err := p.call("aria2.addUri", []string{link}, opts)
				if err != nil || json.Unmarshal(raw, &p.gid) != nil {
					p.kill()
					return nil, fmt.Errorf("aria2c refused the download: %v", err)
				}
				return p, nil
			}
			select {
			case <-p.exited:
				i = 50
			case <-time.After(100 * time.Millisecond):
			}
		}
		p.kill()
		os.Remove(conf)
		lastErr = errors.New("aria2c didn't start")
	}
	return nil, lastErr
}

// secretConf writes the RPC secret to a private file. As --conf-path it also
// keeps aria2c off the user's own config.
func secretConf(secret string) (string, error) {
	f, err := os.CreateTemp("", "stremio-cliuwu-aria2-*.conf")
	if err != nil {
		return "", err
	}
	_, err = f.WriteString("rpc-secret=" + secret + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func (p *aria2Proc) call(method string, params ...any) (json.RawMessage, error) {
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": "1", "method": method,
		"params": append([]any{"token:" + p.secret}, params...),
	})
	c := http.Client{Timeout: 3 * time.Second}
	res, err := c.Post("http://127.0.0.1:"+strconv.Itoa(p.port)+"/jsonrpc", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var r struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(res.Body).Decode(&r); err != nil {
		return nil, err
	}
	if r.Error != nil {
		return nil, errors.New(r.Error.Message)
	}
	return r.Result, nil
}

type aria2Status struct {
	Status    string `json:"status"`
	Completed int64  `json:"completedLength,string"`
	Total     int64  `json:"totalLength,string"`
	Speed     int64  `json:"downloadSpeed,string"`
	ErrorCode string `json:"errorCode"`
	ErrorMsg  string `json:"errorMessage"`
}

var statusKeys = []string{"status", "completedLength", "totalLength", "downloadSpeed", "errorCode", "errorMessage"}

func (p *aria2Proc) status() (aria2Status, error) {
	var st aria2Status
	raw, err := p.call("aria2.tellStatus", p.gid, statusKeys)
	if err == nil {
		err = json.Unmarshal(raw, &st)
	}
	return st, err
}

// stop ends aria2c, which saves its resume file on the way out.
func (p *aria2Proc) stop() {
	select {
	case <-p.exited:
		return
	default:
	}
	if !terminate(p.cmd.Process) {
		p.call("aria2.forceShutdown")
	}
	select {
	case <-p.exited:
	case <-time.After(10 * time.Second):
		p.kill()
	}
}

func (p *aria2Proc) kill() {
	p.cmd.Process.Kill()
	<-p.exited
}

// aria2Error turns aria2c's error into what to do about it.
func aria2Error(st aria2Status) error {
	msg := strings.TrimSpace(st.ErrorMsg)
	switch {
	case strings.Contains(msg, "status=404"), st.ErrorCode == "3":
		return errors.New("the file isn't on the server any more")
	case st.ErrorCode == "22", st.ErrorCode == "24":
		// The server refused the link. With several connections open aria2c
		// often says only "No URI available".
		return errors.New("the link may have expired — press R on the stream list to refetch")
	case st.ErrorCode == "9":
		return errDiskFull
	case st.ErrorCode == "2", st.ErrorCode == "6", st.ErrorCode == "19", st.ErrorCode == "1" && !strings.Contains(msg, "aborted"):
		// A lost connection is often "1", for unknown, too. The next try's
		// probe says if it's the link.
		return lostErr{errors.New("aria2c: " + cmp.Or(msg, "the connection was lost")), false}
	}
	if msg == "" {
		msg = "error " + st.ErrorCode
	}
	return errors.New("aria2c: " + msg)
}

func (d *Downloader) fetchAria2(dl *Download, bin string) error {
	ctx, abort := context.WithCancel(context.Background())
	defer abort()
	d.mu.Lock()
	d.abort[dl.ID] = abort
	stopped := d.cancel[dl.ID]
	d.mu.Unlock()
	if stopped {
		return errStopped
	}

	headers := maps.Clone(dl.Headers)
	final, name, total, ranges, err := probe(ctx, dl.URL, headers)
	if err != nil {
		if ctx.Err() != nil {
			return errStopped
		}
		return err
	}

	if dl.isClip(total) {
		return errClip
	}

	// Carry on only from the same file at the same size, on a server that
	// takes ranges: this link, or a refetched one naming the same file.
	// aria2c can't tell two files of one size apart.
	pi, ok := readPartInfo(dl.Path)
	if !ok && partHeld(dl.Path) {
		return errHeld
	}
	same := ok && ranges && pi.Total == total && (pi.URL == dl.URL || pi.Name != "" && pi.Name == name && total > 0)
	if fi, err := os.Stat(controlPath(dl.Path)); err == nil && fi.Size() == 0 {
		same = false // cut short on a full disk
	}
	if !same {
		deleteFiles(dl.Path)
		pi = partInfo{}
	}
	done := partDone(dl.Path, pi)

	if need := total - done; total > 0 && need > 0 {
		dir := filepath.Dir(dl.Path)
		if avail, ok := freeSpace(dir); ok && avail < uint64(need) {
			return fmt.Errorf("not enough space in %s — %s free, needs %s",
				dir, FmtBytes(int64(avail)), FmtBytes(need))
		}
	}

	d.mu.Lock()
	dl.Done, dl.Total, dl.Resume = done, total, done > 0
	d.mu.Unlock()
	writePartInfo(dl.Path, partInfo{URL: dl.URL, Total: total, Label: dl.Label, Source: dl.Source, Name: name, Done: done})

	p, err := startAria2(bin, filepath.Dir(dl.Path), filepath.Base(partPath(dl.Path)), final, headers)
	if err != nil {
		return err
	}
	defer p.stop()

	// The stop key aborts the context, which the loop below waits on.
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	ticks := 0
	save := func(n int64) {
		writePartInfo(dl.Path, partInfo{URL: dl.URL, Total: total, Label: dl.Label, Source: dl.Source, Name: name, Done: n})
	}
	for {
		select {
		case <-ctx.Done():
			d.mu.Lock()
			n := dl.Done
			d.mu.Unlock()
			if st, err := p.status(); err == nil {
				n = st.Completed // exact, rather than the last tick's
			}
			p.stop()
			save(n)
			return errStopped
		case <-p.exited:
			return errors.New("aria2c stopped unexpectedly")
		case <-tick.C:
		}

		st, err := p.status()
		if err != nil {
			continue // a slow answer; the next tick asks again
		}
		st.Total = cmp.Or(st.Total, total)
		d.mu.Lock()
		if st.Total > 0 {
			dl.Total = st.Total
		}
		dl.Done, dl.Speed = st.Completed, st.Speed
		d.mu.Unlock()
		d.emit(TickMsg{})
		if ticks++; ticks%10 == 0 && st.Status == "active" {
			save(st.Completed) // in step with aria2c's own resume file
		}

		if st.Status == "active" && lowSpace(filepath.Dir(dl.Path), st) {
			p.stop()
			save(st.Completed)
			return errDiskFull
		}

		switch st.Status {
		case "complete":
			p.stop()
			got := fileSize(partPath(dl.Path))
			if dl.isClip(got) {
				deleteFiles(dl.Path)
				return errClip
			}
			if total > 0 && got != total {
				deleteFiles(dl.Path) // no resume file is left to carry on from
				return fmt.Errorf("aria2c finished at %s of %s — enter to start again", FmtBytes(got), FmtBytes(total))
			}
			if err := d.rename(dl); err != nil {
				return err
			}
			os.Remove(infoPath(dl.Path))
			os.Remove(controlPath(dl.Path))
			return nil
		case "error", "removed":
			p.stop()
			save(st.Completed)
			if st.ErrorCode == "1" && strings.Contains(st.ErrorMsg, "aborted") {
				deleteFiles(dl.Path) // the partial doesn't fit this file; start over next time
			}
			return aria2Error(st)
		}
	}
}
