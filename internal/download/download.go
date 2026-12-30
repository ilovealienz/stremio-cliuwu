package download

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Downloads run one at a time. Debrid providers cap concurrent connections
// per account, so parallel downloads mostly just make each other slower.

// downloadClient has no overall timeout — the shared stremio.HTTPClient caps requests
// at 15s, which is right for a JSON call and fatal for a 2GB file. Connection
// and header timeouts still apply, so a dead server won't hang forever.
// downloadUA matters: Go announces itself as "Go-http-client/1.1" by default,
// and plenty of CDNs reject anything that isn't a browser or media player.
// mpv plays these same links happily because ffmpeg sends its own agent — the
// 403 was the header, not the credentials.
const downloadUA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/124.0 Safari/537.36"

var downloadClient = &http.Client{
	CheckRedirect: stremio.Redirect,
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		ForceAttemptHTTP2:     true,
		IdleConnTimeout:       90 * time.Second,
		HTTP2:                 stremio.PingHTTP2,
	},
}

// errStopped marks a download the user stopped. It has to be distinct from
// both success and failure: returning nil let fetch promote the partial file
// to its final name, which looked like a finished download and destroyed the
// sidecar the resume depends on.
var errStopped = errors.New("stopped")

var errMismatch = errors.New("the partial file no longer matches the server — enter to start over")

var errDiskFull = errors.New("not enough disk space")

var errStalled = errors.New("the connection stalled — enter to resume")

// stallTimeout fails a download that has sent nothing for this long.
var stallTimeout = 60 * time.Second

type State int

const (
	Queued State = iota
	Active
	Done
	Failed
	Cancelled
)

func (s State) String() string {
	switch s {
	case Active:
		return "downloading"
	case Done:
		return "done"
	case Failed:
		return "failed"
	case Cancelled:
		return "cancelled"
	}
	return "queued"
}

// Source is what the addon said about a link.
type Source struct {
	Headers map[string]string `json:"headers,omitempty"` // the host wants these
	Size    int64             `json:"size,omitempty"`    // bytes, 0 if it didn't say
}

var errClip = errors.New("the addon sent an error clip, not the video — enter to try again")

// clipMax is above any addon's error clip. Without it, a short episode would
// be refused when the size given is the whole pack's.
var clipMax int64 = 20 << 20

// isClip reports whether a file of n bytes is an addon's error clip in place
// of the video.
func (s Source) isClip(n int64) bool { return n > 0 && n < clipMax && n < s.Size/10 }

type Download struct {
	Source

	ID    int
	Label string
	URL   string
	Path  string // final destination

	Total int64
	Done  int64
	Speed int64 // bytes/sec, rolling

	State  State
	Err    error
	Resume bool // picked up from a partial file

	Waiting bool // queued again after a lost connection
	after   time.Time
	tries   int   // since it last got further
	cuts    int   // those where the server answered
	best    int64 // the furthest it got
}

func (d Download) Frac() float64 {
	if d.Total <= 0 {
		return 0
	}
	return float64(d.Done) / float64(d.Total)
}

// ── Messages ──────────────────────────────────────────────────────────────────

type TickMsg struct{}

type DoneMsg struct {
	Label string
	Err   error
}

// ── Sidecar ───────────────────────────────────────────────────────────────────

// partInfo sits beside a .part file and records which URL produced it.
//
// Resuming against a different link would silently splice two different files
// together — debrid URLs expire and get reissued pointing at different
// releases, so matching on show and episode alone isn't enough.
type partInfo struct {
	Source
	URL   string `json:"url"`
	Total int64  `json:"total"`
	Label string `json:"label,omitempty"`

	// Set by aria2c downloads: the file's name on the server, for resuming
	// with a refetched link, and the bytes done, since its partial file has
	// gaps and its size says nothing.
	Name string `json:"name,omitempty"`
	Done int64  `json:"done,omitempty"`
}

// Some hosts answer an expired link with a 200 and an error page.
var errWebPage = errors.New("the server sent a web page, not a video — the link may have expired, press R on the stream list to refetch")

// linkErr drops the link from a request error, since it can carry a debrid
// key.
func linkErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if errors.Is(err, io.EOF) {
		return errors.New("the server closed the connection — enter to try again")
	}
	return err
}

func isPage(res *http.Response) bool {
	return strings.HasPrefix(strings.ToLower(res.Header.Get("Content-Type")), "text/html")
}

func partPath(final string) string { return final + ".part" }

func infoPath(final string) string { return final + ".part.json" }

// controlPath is aria2c's resume file beside its partial.
func controlPath(final string) string { return final + ".part.aria2" }

// partDone is how much of a partial is downloaded.
func partDone(final string, pi partInfo) int64 {
	if _, err := os.Stat(controlPath(final)); err == nil {
		return pi.Done
	}
	return fileSize(partPath(final))
}

func readPartInfo(final string) (partInfo, bool) {
	var pi partInfo
	b, err := store.ReadHeld(infoPath(final))
	if err != nil {
		return pi, false
	}
	if json.Unmarshal(b, &pi) != nil {
		return pi, false
	}
	return pi, true
}

// errHeld is a partial whose sidecar another program has open: starting over
// would throw away what's there.
var errHeld = errors.New("its partial file is in use, try again")

// partHeld reports whether final's sidecar is there but can't be read.
func partHeld(final string) bool {
	_, err := store.ReadHeld(infoPath(final))
	return err != nil && !errors.Is(err, os.ErrNotExist)
}

// Written atomically for the same reason as the index: a truncated sidecar
// fails to parse, and then both Load and Scan skip the file, leaving the
// .part invisible on disk with nothing to clean it up.
func writePartInfo(final string, pi partInfo) {
	if b, err := json.Marshal(pi); err == nil {
		store.WriteAtomic(infoPath(final), b, 0600) // the URL can carry a debrid key
	}
}

// extFromURL pulls a file extension off the URL, defaulting to .mkv.
func extFromURL(raw string) string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	ext := strings.ToLower(filepath.Ext(raw))
	switch ext {
	case ".mkv", ".mp4", ".avi", ".m4v", ".mov", ".ts", ".webm", ".wmv", ".flv":
		return ext
	}
	return ".mkv"
}

// sizeSuffix is the size DMM puts after a file's name, which hid the extension.
var sizeSuffix = regexp.MustCompile(`(?i)(\.(?:mkv|mp4|avi|m4v|mov|ts|webm|wmv|flv)) - [\d.]+ [KMGT]?B$`)

// LibraryPath is where a file from a debrid library entry lands.
//
// These have no meta behind them — no season, no episode, often no clean
// title — so the pack's own folder structure is the best thing to preserve.
// A season pack keeps its layout rather than being flattened into one folder
// of similarly-named files.
func LibraryPath(root, pack, rel string) string {
	rel = sizeSuffix.ReplaceAllString(rel, "$1")
	if !store.CfgNow().DownloadFolders {
		return filepath.Join(root, fitFile(store.SafeName(BaseName(rel))))
	}

	parts := []string{root}
	if pack != "" {
		parts = append(parts, store.FitName(store.SafeName(pack), store.MaxNameBytes))
	}
	segs := strings.Split(rel, "/")
	for i, seg := range segs {
		// "a//b", "./a" and "../a" have nothing to keep, and ".." mustn't
		// climb out of the download folder.
		if seg = strings.TrimSpace(seg); seg == "" || seg == "." || seg == ".." {
			continue
		}
		if i == len(segs)-1 {
			parts = append(parts, fitFile(store.SafeName(seg)))
		} else {
			parts = append(parts, store.FitName(store.SafeName(seg), store.MaxNameBytes))
		}
	}
	if len(parts) == 1 {
		parts = append(parts, "untitled") // never the download folder itself
	}
	return filepath.Join(parts...)
}

// FlatNames gives a pack's files names for one folder. Two in different folders
// with the same name get theirs in front.
func FlatNames(rels []string) []string {
	base := func(rel string) string { return strings.ToLower(BaseName(sizeSuffix.ReplaceAllString(rel, "$1"))) }
	n := map[string]int{}
	for _, rel := range rels {
		n[base(rel)]++
	}
	out := make([]string, len(rels))
	for i, rel := range rels {
		if out[i] = rel; n[base(rel)] > 1 {
			out[i] = strings.ReplaceAll(strings.Trim(rel, "/"), "/", " - ")
		}
	}
	return out
}

// partRoom is what a download's name must leave for its partial files.
// aria2c saves its resume file through a temporary name, the longest of them.
const partRoom = len(".part.aria2__temp")

// fitFile shortens a file name to fit beside its partial files, keeping the
// extension.
func fitFile(name string) string {
	ext := filepath.Ext(name)
	if len(ext) > 10 { // not an extension, just a dot in the name
		ext = ""
	}
	return store.FitName(strings.TrimSuffix(name, ext), store.MaxNameBytes-len(ext)-partRoom) + ext
}

// Path works out where a stream should land.
func Path(root string, t store.StreamTarget, url string) string {
	ext := extFromURL(url)
	cfg := store.CfgNow()
	movie, episode := cfg.MoviePattern, cfg.EpisodePattern
	if !cfg.DownloadFolders {
		movie, episode = store.FlatPattern(movie), store.FlatPattern(episode)
	}

	var segs []string
	if t.Queue == nil {
		name := t.Meta.Name
		if name == "" {
			name = t.Label
		}
		segs = store.ExpandPattern(movie, map[string]string{
			"title": name,
			"year":  t.Meta.Year,
		})
	} else {
		q := t.Queue
		v := q.Episodes[q.Index]
		segs = store.ExpandPattern(episode, map[string]string{
			"show":    q.Show.Name,
			"season":  fmt.Sprintf("%02d", q.Season),
			"episode": fmt.Sprintf("%02d", v.Episode),
			"title":   v.Title,
			"year":    q.Show.Year,
		})
	}

	if len(segs) == 0 {
		segs = []string{"untitled"}
	}
	for i := range segs {
		max := store.MaxNameBytes
		if i == len(segs)-1 {
			max -= len(ext) + partRoom
		}
		segs[i] = store.FitName(segs[i], max)
	}
	segs[len(segs)-1] += ext

	return filepath.Join(append([]string{root}, segs...)...)
}

// ── Index ─────────────────────────────────────────────────────────────────────

// downloads.json records what's been downloaded and what hasn't.
//
// The sidecars beside the files are still the authority for resuming — they
// carry the URL, so a link that's been reissued can't be spliced onto old
// bytes. This is a cache of that, so startup reads one small file instead of
// walking a media folder that might be enormous or on a network mount.
// Rescanning stays available when the two disagree.

// downloadRecord is deliberately thin. Anything derivable from disk isn't
// stored, because two copies of the same fact can disagree and then something
// has to win. Path is the reason the index exists; Label is the one thing
// disk can't supply, since a finished download has no sidecar left.
type downloadRecord struct {
	Path  string `json:"path"`
	Label string `json:"label"`
	At    int64  `json:"at,omitempty"`

	// Only while unfinished: one still waiting its turn has no sidecar yet.
	URL string `json:"url,omitempty"`
	Source
}

type downloadIndex struct {
	Version int              `json:"version"`
	Items   []downloadRecord `json:"items"`
}

// Load restores the queue from the index, checking each entry against disk.
func (d *Downloader) Load() {
	b, err := store.ReadFile(store.DownloadsFile())
	if err != nil {
		return
	}
	var idx downloadIndex
	if json.Unmarshal(b, &idx) != nil {
		store.Quarantine(store.DownloadsFile())
		return
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	for _, r := range idx.Items {
		dl := &Download{Label: r.Label, Path: r.Path}

		// Disk decides the state. An index that says "active" just means the
		// last run was killed mid-download.
		if size := fileSize(r.Path); size > 0 {
			dl.State, dl.Total, dl.Done = Done, size, size
		} else if fileSize(partPath(r.Path)) == 0 {
			if r.URL == "" {
				continue // finished, and the file is gone
			}
			dl.State, dl.URL, dl.Source = Cancelled, r.URL, r.Source
		} else {
			// The sidecar is the authority for resuming: without its URL
			// there's nothing safe to continue from.
			pi, ok := readPartInfo(r.Path)
			if !ok && r.URL != "" && partHeld(r.Path) {
				// Kept, to carry on once it can be read.
				pi, ok = partInfo{URL: r.URL, Source: r.Source}, true
			}
			if !ok || pi.URL == "" {
				continue
			}
			dl.State, dl.Resume, dl.Source = Cancelled, true, pi.Source
			dl.URL, dl.Total, dl.Done = pi.URL, pi.Total, partDone(r.Path, pi)
			if dl.Label == "" {
				dl.Label = pi.Label
			}
		}

		d.seq++
		dl.ID = d.seq
		d.items = append(d.items, dl)
	}
}

func fileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// save writes the index. Takes a snapshot under the lock, writes outside it.
func (d *Downloader) save() {
	d.saveMu.Lock() // or an older list could be written last
	defer d.saveMu.Unlock()
	d.mu.Lock()
	now := time.Now().Unix()
	idx := downloadIndex{Version: 1, Items: make([]downloadRecord, 0, len(d.items))}
	for _, it := range d.items {
		r := downloadRecord{Path: it.Path, Label: it.Label, At: now}
		if it.State != Done {
			r.URL, r.Source = it.URL, it.Source
		}
		idx.Items = append(idx.Items, r)
	}
	d.mu.Unlock()

	if b, err := json.Marshal(idx); err == nil {
		store.WriteAtomic(store.DownloadsFile(), b, 0600)
	}
}

// ── Manager ───────────────────────────────────────────────────────────────────

type Downloader struct {
	saveMu  sync.Mutex // held over a write of the index, taken before mu
	mu      sync.Mutex
	items   []*Download
	seq     int
	running bool
	cancel  map[int]bool

	// Aborts the in-flight request. Polling a flag between reads only notices
	// a stop once more bytes arrive, so a stalled connection ignored it.
	abort map[int]context.CancelFunc

	// Removed while active: the worker deletes the files once it has stopped.
	purge map[int]string

	prog *tea.Program
}

func New() *Downloader {
	return &Downloader{cancel: map[int]bool{}, abort: map[int]context.CancelFunc{}, purge: map[int]string{}}
}

// deleteFiles removes a download's partial file, sidecar and aria2c's
// resume file.
func deleteFiles(path string) {
	os.Remove(infoPath(path))
	os.Remove(partPath(path))
	os.Remove(controlPath(path))
}

func (d *Downloader) Attach(p *tea.Program) { d.prog = p }

func (d *Downloader) emit(msg tea.Msg) {
	if d.prog != nil {
		d.prog.Send(msg)
	}
}

// Add queues a download. Returns false if that file is already queued, running
// or fully downloaded.
func (d *Downloader) Add(label, url, path string, src Source) (string, bool) {
	if fi, err := os.Stat(path); err == nil && fi.Size() > 0 {
		return "already downloaded", false
	}

	d.mu.Lock()

	// One entry per path, whatever state it's in. Matching only queued and
	// active meant re-queueing a stopped or failed episode appended a second
	// row pointing at the same part file, and whichever ran second decided
	// what the bytes were — the other row's progress was a fiction.
	for _, it := range d.items {
		if it.Path != path {
			continue
		}
		if it.State == Queued || it.State == Active {
			d.mu.Unlock()
			return "already in the queue", false
		}

		// Stopped, failed, or finished with the file since deleted. Take the
		// fresh url: the old one may well have expired, and fetch compares it
		// against the sidecar before trusting the partial bytes.
		//
		// Safe to write these without racing fetch, which reads URL and Label
		// unlocked: the branch above returns early for a queued or active
		// entry, so nothing here is touching one a worker holds.
		it.URL, it.Source = url, src
		if label != "" {
			it.Label = label
		}
		it.State, it.Err, it.Speed = Queued, nil, 0
		it.fresh()

		// Read anything the return value needs while the lock is still held.
		queued := it.Label
		start := !d.running
		if start {
			d.running = true
		}
		d.mu.Unlock()

		if start {
			go d.worker()
		}
		d.save()
		return "queued " + queued, true
	}

	d.seq++
	dl := &Download{ID: d.seq, Label: label, URL: url, Path: path, State: Queued, Source: src}
	d.items = append(d.items, dl)

	start := !d.running
	if start {
		d.running = true
	}
	d.mu.Unlock()

	if start {
		go d.worker()
	}
	d.save()
	return "queued " + label, true
}

// Scan picks up unfinished downloads left on disk.
//
// The queue lives in memory, so without this a restart loses track of what was
// part-downloaded — the bytes are still there, but you'd have to remember
// which episode it was and navigate back to it to resume. The sidecar already
// records the URL and size for resumption; carrying the label too makes the
// files self-describing, and the disk stays the single source of truth rather
// than a queue file that can drift from it.
func (d *Downloader) Scan(root string) int {
	if root == "" {
		return 0
	}

	found := 0
	filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".part.json") {
			return nil
		}

		final := strings.TrimSuffix(path, ".part.json")

		d.mu.Lock()
		known := false
		for _, it := range d.items {
			if it.Path == final {
				known = true
				break
			}
		}
		d.mu.Unlock()
		if known {
			return nil // a running one writes its sidecar before its data
		}

		if _, err := os.Stat(partPath(final)); err != nil {
			os.Remove(path) // sidecar with no data beside it
			return nil
		}
		pi, ok := readPartInfo(final)
		if !ok || pi.URL == "" {
			return nil
		}

		label := pi.Label
		if label == "" {
			label = BaseName(final)
		}
		d.mu.Lock()
		d.seq++
		d.items = append(d.items, &Download{
			ID: d.seq, Label: label, URL: pi.URL, Path: final,
			Total: pi.Total, Done: partDone(final, pi),
			State: Cancelled, Resume: true, Source: pi.Source,
		})
		d.mu.Unlock()
		found++
		return nil
	})

	if found > 0 {
		d.save()
	}
	return found
}

// Resume re-queues a stopped or failed download, or tries a waiting one now.
func (d *Downloader) Resume(id int) bool {
	d.mu.Lock()
	var start, found bool
	for _, it := range d.items {
		if it.ID != id {
			continue
		}
		if it.State != Cancelled && it.State != Failed && !(it.State == Queued && it.Waiting) {
			d.mu.Unlock()
			return false
		}
		found = true
		it.State, it.Err = Queued, nil
		it.fresh()
		start = !d.running
		if start {
			d.running = true
		}
		break
	}
	d.mu.Unlock()
	if !found {
		return false
	}

	if start {
		go d.worker()
	}
	d.save()
	return true
}

func (d *Downloader) Snapshot() []Download {
	d.mu.Lock()
	defer d.mu.Unlock()

	out := make([]Download, len(d.items))
	for i, it := range d.items {
		out[i] = *it
	}
	return out
}

// Active returns the download in progress, if any.
func (d *Downloader) Active() (Download, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	for _, it := range d.items {
		if it.State == Active {
			return *it, true
		}
	}
	return Download{}, false
}

func (d *Downloader) Pending() int {
	d.mu.Lock()
	defer d.mu.Unlock()

	n := 0
	for _, it := range d.items {
		if it.State == Queued || it.State == Active {
			n++
		}
	}
	return n
}

// Cancel stops an active download or drops a queued one. The partial file is
// left in place so it can be resumed later; Remove is the one that deletes.
//
// Reports whether there was anything to stop, so the caller doesn't claim to
// have cancelled a download that already finished.
func (d *Downloader) Cancel(id int) bool {
	defer d.save()

	d.mu.Lock()
	defer d.mu.Unlock()

	for _, it := range d.items {
		if it.ID != id {
			continue
		}
		switch it.State {
		case Queued:
			it.State = Cancelled
		case Active:
			d.cancel[id] = true
			if abort := d.abort[id]; abort != nil {
				abort()
			}
		default:
			return false // already finished, failed or stopped
		}
		// A rate from the moment it stopped isn't current any more.
		it.Speed = 0
		return true
	}
	return false
}

// Remove drops an entry and deletes its partial file and sidecar.
//
// Clearing the list alone wasn't enough: Scan rebuilds an entry from any
// sidecar it finds, so a row removed while its files were still on disk came
// straight back on the next scan.
func (d *Downloader) Remove(id int) bool {
	d.mu.Lock()

	var path string
	found, active := false, false
	kept := d.items[:0]
	for _, it := range d.items {
		if it.ID != id {
			kept = append(kept, it)
			continue
		}
		found, path = true, it.Path
		if it.State == Active {
			active = true
			d.cancel[id] = true
			d.purge[id] = path
			if abort := d.abort[id]; abort != nil {
				abort()
			}
		}
	}
	if found {
		clear(d.items[len(kept):])
		d.items = kept
	}
	d.mu.Unlock()

	if !found {
		return false
	}

	// An active download can still write its files until it stops, so its
	// worker deletes them.
	if !active {
		deleteFiles(path)
	}
	d.save()
	// Deliberately no emit here. A confirm screen runs its onYes inline from
	// Update, on the ui goroutine, and Send blocks until the event loop reads
	// the channel — which it can't while it's inside Update. The caller
	// returns a TickMsg as a command instead.
	return true
}

// Clear removes completed entries from the list.
//
// Only Done: a stopped or failed download still has a part file and sidecar
// beside it, and dropping the row without deleting those just means Scan
// rebuilds it. Use Remove for those, which deletes both.
func (d *Downloader) Clear() int {
	defer d.save()

	d.mu.Lock()
	defer d.mu.Unlock()

	kept := d.items[:0]
	for _, it := range d.items {
		if it.State != Done {
			kept = append(kept, it)
		}
	}
	gone := len(d.items) - len(kept)
	// Filtering in place leaves the dropped pointers in the tail of the
	// backing array, where the collector can still see them.
	clear(d.items[len(kept):])
	d.items = kept
	return gone
}

// next is the download to start now. With none yet, more tells whether one
// waits to try again.
func (d *Downloader) next() (dl *Download, more bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	for _, it := range d.items {
		if it.State != Queued {
			continue
		}
		if more = true; time.Now().Before(it.after) {
			if it.tries <= holds {
				return nil, true
			}
			continue
		}
		it.State, it.Waiting = Active, false
		return it, true
	}
	d.running = more
	return nil, more
}

func (d *Downloader) worker() {
	for {
		dl, more := d.next()
		if dl == nil && !more {
			return
		}
		if dl == nil {
			time.Sleep(retryPoll)
			continue
		}

		err := d.fetch(dl)
		if errors.Is(err, syscall.ENOSPC) {
			err = errDiskFull // its own text starts with the long path
		}
		got := err      // CleanText drops what kind it is
		if err != nil { // can quote what the server said
			if s := stremio.CleanText(err.Error()); s != err.Error() {
				err = errors.New(s)
			}
		}

		d.mu.Lock()
		cancelled := d.cancel[dl.ID] || errors.Is(err, errStopped)
		purge, removed := d.purge[dl.ID]
		delete(d.cancel, dl.ID)
		delete(d.abort, dl.ID)
		delete(d.purge, dl.ID)
		if err == nil && !removed {
			cancelled = false // stopped too late, it's all there
		}
		switch {
		case cancelled:
			dl.State = Cancelled
		case !removed && d.again(dl, got):
		case err != nil:
			dl.State, dl.Err = Failed, err
		default:
			dl.State = Done
		}
		label, state := dl.Label, dl.State
		d.mu.Unlock()

		if removed {
			deleteFiles(purge)
		}
		d.save()
		if state != Cancelled && state != Queued {
			d.emit(DoneMsg{Label: label, Err: err})
		}
		d.emit(TickMsg{})
	}
}

func (d *Downloader) fetch(dl *Download) error {
	if err := os.MkdirAll(filepath.Dir(dl.Path), 0755); err != nil {
		return err
	}
	if store.CfgNow().Aria2 && aria2Fits(dl.Path) {
		bin, err := aria2Path()
		if err != nil {
			return err
		}
		return d.fetchAria2(dl, bin)
	}

	part := partPath(dl.Path)
	var offset int64

	// aria2c's partial has gaps, so only it can carry on from one.
	if _, err := os.Stat(controlPath(dl.Path)); err == nil {
		deleteFiles(dl.Path)
	}

	// Resume only when the sidecar agrees the partial came from this URL.
	partial, ok := readPartInfo(dl.Path)
	if !ok && partHeld(dl.Path) {
		return errHeld
	}
	if ok && partial.URL == dl.URL {
		if fi, err := os.Stat(part); err == nil {
			offset = fi.Size()
		}
		// Stopped between the last byte and the rename.
		if partial.Total > 0 && offset == partial.Total {
			return d.finishPart(dl, offset)
		}
	} else {
		os.Remove(part)
		os.Remove(infoPath(dl.Path))
	}

	// A cancel has to abort the request itself. Checking a flag between reads
	// only takes effect once the next read returns, so a stalled transfer sat
	// there ignoring it.
	rctx, abort := context.WithCancel(context.Background())
	defer abort()
	d.mu.Lock()
	d.abort[dl.ID] = abort
	stopped := d.cancel[dl.ID]
	d.mu.Unlock()
	if stopped {
		return errStopped
	}

	req, err := http.NewRequestWithContext(rctx, "GET", dl.URL, nil)
	if err != nil {
		return linkErr(err)
	}
	req.Header.Set("User-Agent", downloadUA)
	req.Header.Set("Accept", "*/*")
	for k, v := range dl.Headers {
		req.Header.Set(k, v)
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}

	res, err := downloadClient.Do(req)
	if err != nil {
		return lost(err)
	}
	defer res.Body.Close()

	switch res.StatusCode {
	case http.StatusOK:
		offset = 0 // server ignored the range, start over
	case http.StatusPartialContent:
		// The same link can lead to another file by now.
		var from, to, size int64
		n, _ := fmt.Sscanf(res.Header.Get("Content-Range"), "bytes %d-%d/%d", &from, &to, &size)
		if dl.isClip(size) {
			return errClip // the partial is still good
		}
		if n > 0 && from != offset || n == 3 && partial.Total > 0 && size != partial.Total {
			deleteFiles(dl.Path)
			return errMismatch
		}
	case http.StatusRequestedRangeNotSatisfiable:
		// Asked to resume at or past the end.
		var size int64
		if _, err := fmt.Sscanf(res.Header.Get("Content-Range"), "bytes */%d", &size); err == nil && size == offset {
			return d.finishPart(dl, offset)
		}
		if dl.isClip(size) {
			return errClip
		}
		os.Remove(part)
		os.Remove(infoPath(dl.Path))
		return errMismatch
	case http.StatusForbidden, http.StatusUnauthorized:
		// Debrid links are time-limited; a stale one looks exactly like this.
		return fmt.Errorf("%s — the link may have expired, press R on the stream list to refetch", res.Status)
	default:
		return fmt.Errorf("server said %s", res.Status)
	}

	if isPage(res) {
		return errWebPage
	}

	// ContentLength is -1 when the server doesn't say. Carrying that through
	// made Total negative on the next resume, which turned the progress bar
	// and the ETA into nonsense. Zero means unknown everywhere else.
	total := res.ContentLength
	switch {
	case total > 0:
		total += offset
	default:
		total = 0
	}

	if dl.isClip(total) {
		return errClip
	}

	d.mu.Lock()
	dl.Done, dl.Total, dl.Resume = offset, total, offset > 0
	d.mu.Unlock()

	// The size is known now, and nothing has been written yet — running out
	// midway surfaces as a short write that says nothing about the cause.
	// Ahead of the sidecar too, so a refusal doesn't leave one behind with no
	// part file beside it.
	if need := total - offset; need > 0 {
		dir := filepath.Dir(dl.Path)
		if avail, ok := freeSpace(dir); ok && avail < uint64(need) {
			return fmt.Errorf("not enough space in %s — %s free, needs %s",
				dir, FmtBytes(int64(avail)), FmtBytes(need))
		}
	}

	writePartInfo(dl.Path, partInfo{URL: dl.URL, Total: total, Label: dl.Label, Source: dl.Source})

	flag := os.O_CREATE | os.O_WRONLY
	if offset > 0 {
		flag |= os.O_APPEND
	} else {
		flag |= os.O_TRUNC
	}
	f, err := os.OpenFile(part, flag, 0644)
	if err != nil {
		return err
	}

	err = d.copy(dl, f, res.Body)
	f.Close()
	if err != nil {
		return err
	}

	// A clean EOF doesn't mean a complete file — a dropped connection ends the
	// same way. Without this the short file got renamed into place and then
	// looked finished to Add, to Load and on screen, with the sidecar deleted
	// so it couldn't be resumed either.
	d.mu.Lock()
	got, want := dl.Done, dl.Total
	if want == 0 {
		dl.Total = got // the server never said, so it showed as 0 B
	}
	d.mu.Unlock()
	if want > 0 && got < want {
		return lostErr{fmt.Errorf("connection ended early at %s of %s — enter to resume",
			FmtBytes(got), FmtBytes(want)), false}
	}

	if dl.isClip(got) {
		deleteFiles(dl.Path)
		return errClip
	}

	// Rename only once the bytes are all there, so a half file never looks
	// like a finished one.
	if err := d.rename(dl); err != nil {
		return err
	}
	os.Remove(infoPath(dl.Path))
	return nil
}

// rename gives a finished download its real name. Windows refuses while
// another program, such as a virus scan, has the file open, so it waits for a
// few seconds there.
func (d *Downloader) rename(dl *Download) error {
	err := os.Rename(partPath(dl.Path), dl.Path)
	for i := 0; i < 50 && err != nil && runtime.GOOS == "windows"; i++ {
		d.mu.Lock()
		stop := d.cancel[dl.ID]
		d.mu.Unlock()
		if stop {
			return errStopped
		}
		time.Sleep(100 * time.Millisecond)
		err = os.Rename(partPath(dl.Path), dl.Path)
	}
	return err
}

// finishPart renames a partial that already holds the whole file.
func (d *Downloader) finishPart(dl *Download, size int64) error {
	if err := d.rename(dl); err != nil {
		return err
	}
	os.Remove(infoPath(dl.Path))
	d.mu.Lock()
	dl.Done, dl.Total = size, size
	d.mu.Unlock()
	return nil
}

func (d *Downloader) copy(dl *Download, dst io.Writer, src io.Reader) error {
	buf := make([]byte, 256*1024)

	lastEmit := time.Now()

	// Every other access to Done is under the lock, and the race detector
	// counts this one even though fetch set it before starting this goroutine.
	d.mu.Lock()
	lastBytes := dl.Done
	abort := d.abort[dl.ID]
	d.mu.Unlock()

	var stalled atomic.Bool
	stall := time.AfterFunc(stallTimeout, func() {
		stalled.Store(true)
		if abort != nil {
			abort()
		}
	})
	defer stall.Stop()

	for {
		d.mu.Lock()
		stop := d.cancel[dl.ID]
		d.mu.Unlock()
		if stop {
			return errStopped // partial file and sidecar stay put for a resume
		}

		n, rerr := src.Read(buf)
		if n > 0 {
			stall.Reset(stallTimeout)
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
			d.mu.Lock()
			dl.Done += int64(n)
			d.mu.Unlock()
		}

		if since := time.Since(lastEmit); since >= time.Second {
			d.mu.Lock()
			dl.Speed = int64(float64(dl.Done-lastBytes) / since.Seconds())
			lastBytes = dl.Done
			d.mu.Unlock()
			lastEmit = time.Now()
			d.emit(TickMsg{})
		}

		d.mu.Lock()
		sized := dl.Total > 0
		d.mu.Unlock()
		if rerr == io.EOF || sized && rerr == io.ErrUnexpectedEOF {
			return nil // fetch checks it's all there
		}
		if rerr != nil {
			// Our own abort surfaces here as a read error. It isn't a failure,
			// and reporting it as one would mark the download failed and show
			// the cancellation as the reason.
			d.mu.Lock()
			stopped := d.cancel[dl.ID]
			d.mu.Unlock()
			if stalled.Load() && !stopped {
				return lostErr{errStalled, false}
			}
			if stopped || errors.Is(rerr, context.Canceled) {
				return errStopped
			}
			if rerr == io.ErrUnexpectedEOF {
				rerr = errors.New("the connection was cut off — enter to try again")
			}
			return lostErr{rerr, false}
		}
	}
}
