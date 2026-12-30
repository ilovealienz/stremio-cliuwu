package player

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/download"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// The old client used `loadfile <url> append-play`, which meant mpv owned a
// playlist and we had to reverse-engineer "what's playing" by asking mpv for
// its current path and matching it against a URL→videoID map. That map is gone.
//
// With `replace` there is exactly one file loaded at any moment, so the
// currently playing item is just p.now. Everything downstream — position
// saving, watched marking, the status bar — reads one field instead of doing
// prefix matching against a map that could go stale.
//
// The one thing we lose is mpv's own playlist advance. Rather than silently
// picking a stream for the next episode, the player emits EpisodeEndedMsg and
// the TUI opens that episode's stream list — see EpisodeEndedMsg below.

// socketPath is per user: a shared one could be taken by another account,
// which would then be sent our stream links, debrid keys and all.
func socketPath() string {
	if runtime.GOOS == "windows" {
		// Keyed to the state folder so test packages don't share one pipe.
		h := fnv.New32a()
		h.Write([]byte(strings.ToLower(store.StateDir())))
		return fmt.Sprintf(`\\.\pipe\stremio-cliuwu-%s-%08x`, os.Getenv("USERNAME"), h.Sum32())
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(dir) {
		return filepath.Join(dir, "stremio-cliuwu.sock")
	}
	return filepath.Join(store.StateDir(), "mpv.sock") // macOS has no runtime dir
}

var errNoMpv = errors.New("mpv is not running")

// ── Messages into the Bubble Tea program ──────────────────────────────────────

type StateMsg struct{ State State }

type NoticeMsg struct{ Text string }

type ErrMsg struct{ Err error }

// EpisodeEndedMsg fires when a queued episode plays to its end. The player
// deliberately does not pick the next stream itself: it can't tell a cached
// debrid result from one that needs downloading, and a blind pick that fails
// leaves you with an error and no list to retry from. The TUI opens the next
// episode's stream picker instead.
type EpisodeEndedMsg struct{ Prev PlayRequest }

// PrefetchNextMsg fires once the current episode is far enough through that
// the next one is a safe bet. Waiting for EOF meant the stream list only
// started loading after playback had already stopped; this way the next
// episode's streams are resolved and on screen while you're still watching.
type PrefetchNextMsg struct{ Prev PlayRequest }

// ErrorClipMsg fires when a file too short to be the episode or film ends.
// Addons answer a stream that isn't cached or has gone with a short status
// clip; it isn't recorded and nothing moves on.
type ErrorClipMsg struct{ Prev PlayRequest }

// minFileLen is the shortest file taken to be what you picked. The longest
// addon status clips (AIOStreams) run 120 s.
const minFileLen = 180

// isErrorClip reports whether a file of dur seconds is an addon's status clip.
// Library files are the content itself, so they're never one.
func isErrorClip(req *PlayRequest, dur float64) bool {
	return req != nil && req.MediaType != "other" && dur > 0 && dur < minFileLen
}

// record saves progress for req, unless there's nothing to save or the file
// is a status clip. final is a stop or a switch to another file. History only
// gets a place that moved: while paused it can be changed by hand.
func record(req *PlayRequest, st State, moved, final bool) {
	if req == nil || st.Duration <= 0 || st.Pos <= 0 || isErrorClip(req, st.Duration) {
		return
	}
	if moved {
		store.UpdatePosition(req.VideoID, st.Pos, st.Duration)
	}
	account.Progress(req.track, st.Pos, st.Duration, final)
}

// record saves progress for req until its last one. mpv stays open after a
// file, and what was saved can be changed by hand or elsewhere meanwhile.
func (p *Player) record(req *PlayRequest, st State, final bool) {
	p.recMu.Lock()
	defer p.recMu.Unlock()
	p.mu.Lock()
	over := req != nil && p.over == req
	if final {
		p.over = req
	}
	moved := p.saved != req || p.savedPos != st.Pos
	p.saved, p.savedPos = req, st.Pos
	p.mu.Unlock()
	if !over {
		record(req, st, moved, final)
	}
}

// How far before the end to look ahead is worked out from the runtime — see
// store.PrefetchLead. A flat fraction fired 37 minutes early on a long film.

type State struct {
	Alive     bool
	Loading   bool
	Buffering bool
	Paused    bool
	Label     string // our label, e.g. "Frieren · S01E04"
	NextLabel string // queued to follow this one, empty if nothing is
	Title     string // mpv's media-title
	VideoID   string
	Pos       float64
	Duration  float64
	QueuePos  int
	QueueLen  int
	ErrorClip bool // the file is an addon's status clip, not the video
}

func (s State) Frac() float64 {
	if s.Duration <= 0 {
		return 0
	}
	return s.Pos / s.Duration
}

// ── Play request ──────────────────────────────────────────────────────────────

type PlayRequest struct {
	VideoID   string
	FetchID   string // the id stream addons were asked for
	MediaType string
	Label     string
	URL       string
	Headers   stremio.Headers // sent with every request for URL
	Resume    float64
	Entry     store.HistoryEntry // written to history when playback starts
	Queue     *stremio.EpQueue   // non-nil for series, drives autoplay
	Addons    []stremio.Addon    // needed to resolve the next episode

	// Carried from the chosen stream so the subtitle picker can ask for
	// this exact file rather than the title in general.
	VideoHash string
	VideoSize int64
	Filename  string
	Subs      []stremio.Subtitle // shipped with the stream itself

	Auto bool // queued by autoplay rather than by hand

	// Load the link once more if it fails or turns out to be a status clip.
	// A debrid link can fail once and work the second time.
	Retry bool

	// The next best streams, tried in turn when autoplay's pick doesn't load.
	Others []PlayRequest

	retried bool          // loaded in place of one that failed
	track   account.Track // set by play

	// How the stream was picked, so autoplay can pick the next one the same way.
	BingeGroup string
	Release    string   // file or release name
	Langs      []string // audio languages the addon flagged, besides English
	Addon      string   // the addon the stream came from
	Size       int64    // the stream's size in bytes, 0 if unknown
	Filter     string   // the stream list's filter text
	AddonTab   string   // the addon tab, "" for all
}

// ── Player ────────────────────────────────────────────────────────────────────

type Player struct {
	cfg  store.Config
	prog *tea.Program

	mu      sync.Mutex
	conn    net.Conn
	pending map[uint32]chan map[string]any
	now     *PlayRequest
	state   State
	seq     uint32
	exited  chan struct{} // closed once the mpv started last has gone

	wmu sync.Mutex // serialises writes to conn

	playMu sync.Mutex   // one play or stop at a time, so two can't each start an mpv
	plays  atomic.Int32 // plays under way, mpv perhaps still starting

	recMu sync.Mutex   // one save at a time, so a late one can't follow the last
	over  *PlayRequest // the request whose last position is saved

	saved    *PlayRequest // the request saved last, and where it was
	savedPos float64

	queued     *PlayRequest // plays automatically when the current file ends
	noAuto     bool         // up next was cleared by hand; autoplay leaves it empty
	ended      bool         // the current file played to the end with nothing queued
	again      *PlayRequest // the request that failed, until its retry starts
	replacing  bool         // suppress the end-file/stop that a replace generates
	prefetched bool         // next episode already surfaced for this request
	historied  bool         // written to history; waits until the file proves not to be a status clip
	clip       bool         // the file was found to be a status clip
	seekTo     float64      // pending resume seek, applied on file-loaded
	restarted  bool         // playback has started on the current file
	slang      string       // the subtitle languages this mpv was given
	kindSent   bool         // the kind's mpv command has gone to this mpv window
	lastSave   time.Time    // throttles history writes
	lastEmit   int          // last whole second pushed to the UI
	seekedAt   time.Time    // mpv's last seek

	start func(PlayRequest) // plays a request off the calling goroutine; tests swap it
	sink  func(tea.Msg)     // tests catch messages here instead of a program
}

func New(cfg store.Config) *Player {
	p := &Player{cfg: cfg, pending: map[uint32]chan map[string]any{}}
	p.start = func(req PlayRequest) {
		p.sendAsync(func() {
			if msg := p.play(req); msg != nil {
				p.emit(msg)
			}
		})
	}
	return p
}

func (p *Player) Attach(prog *tea.Program) { p.prog = prog }

func (p *Player) SetConfig(cfg store.Config) {
	p.mu.Lock()
	if cfg.Autoplay && !p.cfg.Autoplay && p.queued == nil {
		p.prefetched = false // look ahead again, now for autoplay
	}
	p.cfg = cfg
	p.mu.Unlock()
}

func hasNext(q *stremio.EpQueue, cfg store.Config) bool {
	_, ok := q.Next(cfg.NextSeason)
	return ok
}

func (p *Player) emit(msg tea.Msg) {
	if p.sink != nil {
		p.sink(msg)
		return
	}
	if p.prog != nil {
		p.prog.Send(msg)
	}
}

func (p *Player) State() State {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state
}

// Open reports whether mpv is open or on its way.
func (p *Player) Open() bool { return p.plays.Load() > 0 || p.State().Alive }

// Queue holds a stream to play when the current one ends. Queueing again
// replaces what was there — you're changing your mind about what's next, not
// building a list.
//
// Neither this nor Unqueue emits: they're called from a screen's Update, and
// Program.Send writes to an unbuffered channel drained by the very event loop
// that is running Update — so emitting from there blocks waiting for itself.
// Callers return playerStateCmd() instead, letting the runtime deliver it.
//
// If the current file has already ended there's nothing to queue behind, so
// it plays straight away and reports started.
func (p *Player) Queue(req PlayRequest) (started bool) {
	p.mu.Lock()
	req.Auto = false
	if p.ended && p.now != nil {
		p.ended = false
		p.mu.Unlock()
		p.start(req)
		return true
	}
	p.queued = &req
	p.state.NextLabel = req.Label
	p.mu.Unlock()
	return false
}

// QueueAuto is Queue for autoplay. It only fills an empty slot, only while
// the episode it was picked for is current, and not once you've cleared the
// slot yourself. If that episode has already ended it plays straight away,
// and started reports so.
func (p *Player) QueueAuto(req PlayRequest, after string) (ok, started bool) {
	p.mu.Lock()
	if p.now == nil || p.now.VideoID != after || p.queued != nil || p.noAuto || p.clip {
		p.mu.Unlock()
		return false, false
	}
	req.Auto = true
	if p.ended {
		p.ended = false
		p.mu.Unlock()
		p.start(req)
		return true, true
	}
	p.queued = &req
	p.state.NextLabel = req.Label
	p.mu.Unlock()
	return true, false
}

// ClearAuto empties up next if autoplay filled it.
func (p *Player) ClearAuto() {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.queued != nil && p.queued.Auto {
		p.queued = nil
		p.state.NextLabel = ""
	}
}

func (p *Player) Unqueue() {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.queued = nil
	p.noAuto = true
	p.state.NextLabel = ""
}

// AddSubtitle loads a subtitle track into the running file and selects it.
//
// mpv fetches the URL itself, so nothing is downloaded here — which also
// means a dead link fails inside mpv rather than anywhere we can report.
func (p *Player) AddSubtitle(url, title, lang string) tea.Cmd {
	return func() tea.Msg {
		if title == "" {
			title = "subtitle"
		}

		// Generous: mpv downloads the file before it answers, and some
		// subtitle hosts are slow enough that four seconds is a false
		// negative rather than a failure.
		//
		// "cached" goes back to a track already added, where "select" adds
		// it a second time.
		_, err := p.commandWait(30*time.Second, "sub-add", url, "cached", title, lang)
		return SubtitleAddedMsg{URL: url, Title: title, Err: err}
	}
}

// SubtitleAddedMsg reports whether mpv actually took the track, so the picker
// can mark the one that's really playing rather than the one you last pressed.
type SubtitleAddedMsg struct {
	URL   string
	Title string
	Err   error
}

// Queued returns what's lined up, if anything.
func (p *Player) Queued() *PlayRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.queued
}

func (p *Player) Now() *PlayRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.now
}

// ── Connection ────────────────────────────────────────────────────────────────

func (p *Player) connect() error {
	p.mu.Lock()
	live := p.conn != nil
	p.mu.Unlock()
	if live {
		return nil
	}

	p.waitClosed()
	c := dialRunning()
	if c == nil {
		died, err := p.spawn()
		if err != nil {
			return err
		}
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if c = ipcDial(); c != nil {
				break
			}
			select {
			case err := <-died:
				return fmt.Errorf("mpv closed right away (%w) — try running it in a terminal", err)
			case <-time.After(100 * time.Millisecond):
			}
		}
		if c == nil {
			return errors.New("mpv started but its IPC socket never appeared")
		}
	}

	p.mu.Lock()
	p.conn = c
	p.state.Alive = true
	p.kindSent = false
	p.mu.Unlock()

	go p.readLoop(c)
	go p.pollPos(c)
	p.observe()
	return nil
}

// dialRunning connects to an mpv left from before, if there is one. One that is
// closing still takes connections but no commands: it waits for that to finish.
func dialRunning() net.Conn {
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		c := ipcDial()
		if c == nil {
			return nil
		}
		ok := answers(c)
		c.Close()
		if ok || time.Now().After(end) {
			return ipcDial()
		}
	}
}

// answers reports whether the mpv on c replies to a command.
func answers(c net.Conn) bool {
	c.SetDeadline(time.Now().Add(time.Second))
	if _, err := c.Write([]byte(`{"command":["get_property","pid"],"request_id":1}` + "\n")); err != nil {
		return false
	}
	r := bufio.NewReader(c)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return false
		}
		var m struct {
			ID int `json:"request_id"`
		}
		if json.Unmarshal(line, &m) == nil && m.ID == 1 {
			return true
		}
	}
}

// pollPos reads the playback position once a second. Observing time-pos
// instead sends an event for every frame, 30 to 60 a second, each one a wakeup
// and a JSON decode for a value only shown to the second.
func (p *Player) pollPos(c net.Conn) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for range t.C {
		p.mu.Lock()
		cur, now, replacing := p.conn, p.now, p.replacing
		p.mu.Unlock()
		if cur != c {
			return
		}
		if now == nil || replacing {
			continue
		}
		if resp, err := p.command("get_property", "time-pos"); err == nil {
			p.property("time-pos", resp["data"], now)
		}
	}
}

// spawn starts mpv. The channel gets the error of one that failed.
func (p *Player) spawn() (<-chan error, error) {
	if runtime.GOOS != "windows" {
		os.MkdirAll(filepath.Dir(socketPath()), 0700)
		os.Remove(socketPath())
	}
	p.mu.Lock()
	cfg := p.cfg
	p.mu.Unlock()

	bin := cfg.MpvPath
	if bin == "" {
		bin = "mpv"
	}
	// The path is kept from the first start, and mpv can have moved since.
	if _, err := exec.LookPath(bin); errors.Is(err, fs.ErrNotExist) {
		bin = cmp.Or(store.DetectMpv(), bin)
	}

	args := []string{
		"--idle=yes",
		"--force-window=yes",
		"--keep-open=no",
		// --no-terminal is not optional here: we run inside the alt screen,
		// and anything mpv prints to our tty shreds the TUI.
		"--no-terminal",
		"--input-ipc-server=" + socketPath(),
	}
	slang := langList(cfg.SubtitleLang)
	if slang != "" {
		args = append(args, "--slang="+slang)
	}

	cmd := exec.Command(bin, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("couldn't start mpv (%s): %w", bin, err)
	}
	exited := make(chan struct{})
	p.mu.Lock()
	p.exited = exited
	p.slang = slang
	p.mu.Unlock()
	died := make(chan error, 1)
	go func() {
		if err := cmd.Wait(); err != nil {
			died <- err
		}
		close(exited)
	}()
	return died, nil
}

// waitClosed lets an mpv that's closing finish. It stops answering well before
// it lets go of its socket, so one started or reached until then is lost.
func (p *Player) waitClosed() {
	p.mu.Lock()
	exited := p.exited
	p.mu.Unlock()
	if exited == nil {
		return
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
	}
}

// langList joins the setting's languages the way mpv reads them; it doesn't
// trim spaces after the commas.
func langList(s string) string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return strings.Join(out, ",")
}

func (p *Player) readLoop(c net.Conn) {
	r := bufio.NewReader(c)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			var m map[string]any
			if json.Unmarshal(line, &m) == nil {
				if m["event"] == "shutdown" {
					p.gone(c)
				}
				p.dispatch(m)
			}
		}
		if err != nil {
			break
		}
	}
	p.gone(c)
}

// gone clears up after the mpv on c, unless a new one has taken its place.
func (p *Player) gone(c net.Conn) {
	p.mu.Lock()
	if p.conn != c {
		p.mu.Unlock()
		return
	}
	if c != nil {
		c.Close()
		p.conn = nil
	}
	for id, ch := range p.pending {
		close(ch)
		delete(p.pending, id)
	}
	now := p.now
	st := p.state
	p.now = nil
	p.state = State{}

	// Nothing left to follow. Left set, it would suppress the next-episode
	// picker for the rest of the session — Queued() being non-nil is what
	// tells the app a choice has already been made.
	p.queued = nil
	p.mu.Unlock()

	p.record(now, st, true)
	p.emit(StateMsg{})
}

// sendAsync runs IPC work off the read loop.
//
// dispatch is called synchronously from readLoop, and command() waits for a
// reply that only readLoop can deliver — so calling it from an event handler
// deadlocks until the timeout fires. The command still reaches mpv, which is
// why this looked like it worked; what it actually did was stall every
// property update for four seconds after each file load.
func (p *Player) sendAsync(fn func()) { go fn() }

// mpvTitle is what mpv should show as the media title.
//
// Empty leaves mpv to its own behaviour: the filename from the url path, or
// whatever the server says in Content-Disposition, falling back to the url
// itself. For a debrid link that is usually the release name.
func mpvTitle(req PlayRequest) string {
	e := req.Entry

	mode := store.CfgNow().MpvTitle
	if mode == "" || mode == "default" {
		return ""
	}

	// A library file has no metadata behind it. Its episode number is the
	// file's position in the pack, recorded so history can tell the files
	// apart, and its title is the filename — so there is nothing to format
	// or to pattern against, in either mode.
	if e.Type == "other" {
		if t := strings.TrimSpace(e.EpTitle); t != "" {
			return t
		}
		return e.Name
	}

	switch mode {
	case "formatted":
		if !e.IsFilm() {
			out := fmt.Sprintf("%s - %s", e.Name, stremio.FmtEp(e.Season, e.Episode, e.VideoID))
			// Only when the addon has a real one. Some fill the field with
			// "Episode #29.1", which says nothing the number has not.
			if t := strings.TrimSpace(e.EpTitle); t != "" && !strings.HasPrefix(t, "Episode #") {
				out += " - " + t
			}
			return out
		}
		if e.Year != "" {
			return fmt.Sprintf("%s (%s)", e.Name, e.Year)
		}
		return e.Name
	}

	// A pattern, using the same placeholders as the download filenames. The
	// segments are joined back with a space: a title is one line, and the
	// separators only mean folders when a path is being built.
	vals := map[string]string{
		"title": e.Name,
		"year":  e.Year,
		"show":  e.Name,
	}
	if !e.IsFilm() {
		vals["season"] = fmt.Sprintf("%02d", e.Season)
		vals["episode"] = fmt.Sprintf("%02d", e.Episode)
		if e.EpTitle != "" {
			vals["title"] = e.EpTitle
		}
	}
	return strings.Join(store.ExpandPattern(mode, vals), " ")
}

// command sends an mpv IPC command and waits for the matching response.
// command sends an mpv IPC command and waits the default time for a reply.
func (p *Player) command(args ...any) (map[string]any, error) {
	return p.commandWait(4*time.Second, args...)
}

// commandWait is command with its own deadline.
//
// Most commands are instant — a seek, a property set. sub-add is not: mpv
// fetches the file before replying, and a slow subtitle host takes longer
// than any sane default. Reporting failure at four seconds meant saying a
// subtitle hadn't loaded while mpv was still loading it.
func (p *Player) commandWait(wait time.Duration, args ...any) (map[string]any, error) {
	return p.request(wait, args)
}

// request sends a command: a list of arguments, or a map of named ones.
func (p *Player) request(wait time.Duration, command any) (map[string]any, error) {
	p.mu.Lock()
	c := p.conn
	if c == nil {
		p.mu.Unlock()
		return nil, errNoMpv
	}
	id := atomic.AddUint32(&p.seq, 1)
	ch := make(chan map[string]any, 1)
	p.pending[id] = ch
	p.mu.Unlock()

	payload, _ := json.Marshal(map[string]any{"command": command, "request_id": id})
	payload = append(payload, '\n')

	p.wmu.Lock()
	_, err := c.Write(payload)
	p.wmu.Unlock()
	if err != nil {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
		return nil, err
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			return nil, errNoMpv
		}
		if e, _ := resp["error"].(string); e != "success" {
			return resp, fmt.Errorf("mpv: %s", e)
		}
		return resp, nil
	case <-time.After(wait):
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
		return nil, errors.New("mpv did not respond")
	}
}

func (p *Player) observe() {
	props := []string{"duration", "pause", "media-title", "paused-for-cache"} // time-pos: see pollPos
	for i, prop := range props {
		p.command("observe_property", i+1, prop)
	}
}

// ── Event dispatch ────────────────────────────────────────────────────────────

func (p *Player) dispatch(m map[string]any) {
	if rid, ok := m["request_id"].(float64); ok {
		p.mu.Lock()
		ch := p.pending[uint32(rid)]
		delete(p.pending, uint32(rid))
		p.mu.Unlock()
		if ch != nil {
			ch <- m
		}
		return
	}

	switch ev, _ := m["event"].(string); ev {
	case "property-change":
		name, _ := m["name"].(string)
		p.onProperty(name, m["data"])
	case "file-loaded":
		p.onFileLoaded()
	case "seek":
		p.mu.Lock()
		p.seekedAt = time.Now()
		p.mu.Unlock()
	case "playback-restart":
		p.mu.Lock()
		p.restarted = !p.replacing
		cmd := p.takeKindCommand()
		p.mu.Unlock()
		p.sendKindCommand(cmd)
	case "end-file":
		reason, _ := m["reason"].(string)
		p.onEndFile(reason)
	}
}

func (p *Player) onProperty(name string, data any) { p.property(name, data, nil) }

// property applies a value. A polled one carries the file it was asked for,
// and is dropped if another has started since.
func (p *Player) property(name string, data any, asked *PlayRequest) {
	p.mu.Lock()
	if asked != nil && (p.now != asked || p.replacing) {
		p.mu.Unlock()
		return
	}
	paused := false
	switch name {
	case "time-pos":
		if f, ok := data.(float64); ok {
			p.state.Pos = f
		}
	case "duration":
		if f, ok := data.(float64); ok {
			p.state.Duration = f
		}
	case "pause":
		b, _ := data.(bool)
		paused = b && !p.state.Paused
		p.state.Paused = b
	case "paused-for-cache":
		p.state.Buffering, _ = data.(bool)
	case "media-title":
		if s, ok := data.(string); ok {
			p.state.Title = stremio.CleanTitle(s)
		}
	}

	over := p.now != nil && p.over == p.now
	p.state.ErrorClip = !over && isErrorClip(p.now, p.state.Duration)
	var again *PlayRequest
	if p.state.ErrorClip && !p.replacing && !p.waiting() {
		if again = p.takeRetry(); again == nil {
			p.markErrorClip()
		}
	} else if p.clip && !p.state.ErrorClip {
		// A stream whose length mpv learns as it plays looked short at first.
		p.clip, p.ended = false, false
	}
	addHist := p.takeHistory()
	kindCmd := p.takeKindCommand()
	histMax := p.cfg.HistoryMax
	st := p.state
	now := p.now

	// Throttle history writes to once a second.
	save := now != nil && !over && st.Duration > 0 && st.Pos > 0 && time.Since(p.lastSave) >= time.Second
	if save {
		p.lastSave = time.Now()
	}

	// Look ahead once we're far enough in.
	prefetch := false
	if now != nil && !over && !p.prefetched && (p.cfg.AutoNext || p.cfg.Autoplay) &&
		hasNext(now.Queue, p.cfg) && st.Duration > 0 && !st.ErrorClip &&
		st.Duration-st.Pos <= store.PrefetchLead(st.Duration) {
		p.prefetched = true
		prefetch = true
	}

	// Only repaint when the displayed second actually changes, otherwise mpv's
	// property firehose turns into a Bubble Tea message firehose.
	sec := int(st.Pos)
	repaint := sec != p.lastEmit || name != "time-pos"
	if repaint {
		p.lastEmit = sec
	}
	p.mu.Unlock()

	if again != nil {
		p.retry(*again)
		return
	}
	if addHist {
		store.AddHistory(now.Entry, histMax)
	}
	p.sendKindCommand(kindCmd)
	if save {
		go p.record(now, st, false)
	}
	if paused && now != nil {
		account.Paused(now.track)
	}
	if prefetch && now != nil {
		p.emit(PrefetchNextMsg{Prev: *now})
	}
	if repaint {
		p.emit(StateMsg{State: st})
	}
}

// kindCommand is the setting's mpv command for what req is: anime, a movie
// or a show.
func kindCommand(req *PlayRequest, cfg store.Config) string {
	var cmd string
	switch {
	case req == nil:
	case req.Entry.Source == "anime":
		cmd = cfg.MpvCmdAnime
	case req.MediaType == "movie":
		cmd = cfg.MpvCmdMovie
	case req.MediaType == "series":
		cmd = cfg.MpvCmdShow
	}
	cmd = strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(cmd))
	if strings.HasPrefix(cmd, "{") {
		return "" // mpv would read it as JSON
	}
	return cmd
}

// takeKindCommand returns the kind's mpv command once per mpv window, when
// the first real file starts playing: after an error clip, and with the
// video size known. Callers hold the lock.
func (p *Player) takeKindCommand() string {
	if p.kindSent || !p.restarted || p.replacing || p.state.Duration <= 0 || p.state.ErrorClip {
		return ""
	}
	cmd := kindCommand(p.now, p.cfg)
	if cmd != "" {
		p.kindSent = true
	}
	return cmd
}

// sendKindCommand writes cmd as an input.conf line, which mpv runs without
// a reply.
func (p *Player) sendKindCommand(cmd string) {
	if cmd == "" {
		return
	}
	p.mu.Lock()
	c := p.conn
	p.mu.Unlock()
	if c == nil {
		return
	}
	p.wmu.Lock()
	c.Write([]byte(cmd + "\n"))
	p.wmu.Unlock()
}

// takeHistory reports whether the playing file should be written to history
// now: once its length is known and it isn't a status clip. Callers hold the
// lock.
func (p *Player) takeHistory() bool {
	if p.historied || p.replacing || p.now == nil || p.now.Entry.ID == "" ||
		p.state.Duration <= 0 || p.state.ErrorClip {
		return false
	}
	p.historied = true
	return true
}

func (p *Player) onFileLoaded() {
	p.mu.Lock()
	if p.waiting() {
		p.mu.Unlock()
		return
	}
	p.replacing = false
	p.state.Loading = false
	seek := p.seekTo
	p.seekTo = 0
	// The duration can arrive before the file counts as loaded.
	var again *PlayRequest
	if p.state.ErrorClip {
		if again = p.takeRetry(); again == nil {
			p.markErrorClip()
		}
	}
	addHist := p.takeHistory()
	histMax := p.cfg.HistoryMax
	now := p.now
	over := now != nil && p.over == now
	st := p.state
	p.mu.Unlock()

	if over {
		p.sendAsync(func() { p.replayed(now) })
	}
	if again != nil {
		p.retry(*again)
		return
	}

	if addHist {
		store.AddHistory(now.Entry, histMax)
	}

	// Off the read loop — see sendAsync. Calling command() here blocked the
	// reader for the full timeout, twice on a resume, and no property updates
	// were processed in the meantime.
	p.sendAsync(func() {
		// Only into a file known to be long enough: an error clip plays from
		// the start, and a seek past the end closes the file at once.
		if seek > 5 {
			if d := p.duration(); d > 0 && !isErrorClip(now, d) && seek < d {
				p.command("seek", seek, "absolute")
			}
		}
		// Loading a new file while paused leaves mpv paused, so you'd have to
		// go and hit play yourself. Picking a stream means you want it to play.
		p.command("set_property", "pause", false)
	})

	p.emit(StateMsg{State: st})
}

// replayed saves req again if it's what mpv started over by itself.
func (p *Player) replayed(req *PlayRequest) {
	m, err := p.command("get_property", "path")
	if err != nil || m["data"] != req.URL {
		return
	}
	p.mu.Lock()
	if p.over == req {
		p.over = nil
	}
	p.mu.Unlock()
}

func (p *Player) onEndFile(reason string) {
	p.mu.Lock()
	if p.waiting() {
		p.mu.Unlock()
		return
	}
	// A `loadfile ... replace` makes mpv emit end-file/stop for the outgoing
	// file. That is bookkeeping, not the end of playback — ignore it.
	if p.replacing {
		if reason != "error" {
			p.mu.Unlock()
			return
		}
		// The new file failed to open, so file-loaded never comes to clear it.
		p.replacing = false
	}
	now := p.now
	st := p.state
	cfg := p.cfg
	autoNext := cfg.AutoNext || cfg.Autoplay
	prefetched := p.prefetched
	queued := p.queued
	// A seek to the end from the ending (a skip-outro key) ends the file
	// before the once-a-second position read catches up.
	skipped := time.Since(p.seekedAt) < 2*time.Second && st.Pos >= 0.75*st.Duration
	over := p.over == now
	p.mu.Unlock()

	if now == nil || over { // or a file you opened in mpv yourself
		return
	}
	// Ended by itself or closed by you, a status clip goes no further.
	if (reason == "eof" || reason == "quit") && isErrorClip(now, st.Duration) {
		p.mu.Lock()
		p.markErrorClip()
		p.state.Loading = false
		p.mu.Unlock()
		p.emit(ErrorClipMsg{Prev: *now})
		p.emit(StateMsg{State: p.State()})
		return
	}

	switch reason {
	case "eof":
		// mpv also reports a dropped connection as the end of the file.
		if st.Duration <= 0 || !skipped && !store.IsWatchedAt(st.Pos, st.Duration) {
			p.record(now, st, true)
			p.endEarly(*now, st.Pos)
			return
		}

		// Watched in full — pin it at 100% so history is unambiguous.
		p.recMu.Lock()
		p.mu.Lock()
		p.over = now
		p.mu.Unlock()
		store.UpdatePosition(now.VideoID, st.Duration, st.Duration)
		account.Finished(now.track, st.Duration)
		p.recMu.Unlock()

		// The last polled position can be well short of the end after a skip,
		// and closing mpv saves it again.
		p.mu.Lock()
		if p.now == now {
			p.state.Pos = st.Duration
		}
		p.mu.Unlock()

		// A queued stream beats everything: you've already chosen, so don't
		// open a picker or announce anything, just play it. Off the read loop,
		// since play() sends a command and this handler runs inside it.
		//
		// Cleared before the play, not by it. play() nils the field, but it
		// runs on another goroutine — until it does, the slot still holds this
		// request, and a second end-file would hand the same one over again.
		// Read again under the lock so an autoplay pick can't land in between.
		p.mu.Lock()
		queued = p.queued
		if queued != nil {
			p.queued = nil
			p.state.NextLabel = ""
		} else {
			p.ended = true
		}
		p.mu.Unlock()

		if queued != nil {
			p.start(*queued)
			return
		}

		if autoNext && hasNext(now.Queue, cfg) && !prefetched {
			p.emit(EpisodeEndedMsg{Prev: *now})
			return
		}
		if prefetched {
			return // the next episode's stream list is already open
		}
		p.emit(NoticeMsg{Text: "finished — " + now.Label})
	case "error":
		// Deliberately doesn't skip ahead: a failure here means this stream is
		// bad, so what you want is a different stream for the same episode,
		// which is where you already are.
		p.mu.Lock()
		if again := p.takeRetry(); again != nil {
			p.mu.Unlock()
			p.retry(*again)
			return
		}
		p.state.Loading = false
		p.ended = true // nothing to wait behind: n plays straight away
		p.mu.Unlock()
		p.emit(ErrMsg{Err: errors.New("mpv couldn't play that stream — R to refetch, or pick another")})
		p.emit(StateMsg{State: p.State()})
		return
	case "redirect": // a playlist: its file comes next
	default:
		p.record(now, st, true)
	}

	p.mu.Lock()
	p.state.Loading = false
	p.mu.Unlock()
}

// endEarly stops on a file that ended well short of its end, so nothing
// moves on and the position is there to resume from.
func (p *Player) endEarly(req PlayRequest, pos float64) {
	p.mu.Lock()
	p.queued = nil
	p.noAuto = true // an autoplay pick still on its way mustn't start
	p.state.NextLabel = ""
	p.ended = true
	p.state.Loading = false
	p.mu.Unlock()
	p.emit(ErrMsg{Err: fmt.Errorf("playback stopped early at %s — pick a stream to resume", download.FmtSecs(pos))})
	p.emit(StateMsg{State: p.State()}) // screens re-read the saved position
}

// retryWait is how long a failed link is left before it's tried again: a
// debrid service that wasn't ready often is a few seconds later.
var retryWait = 3 * time.Second

// waiting reports whether the current request failed and what replaces it
// hasn't started. Callers hold the lock.
func (p *Player) waiting() bool { return p.now != nil && p.again == p.now }

// takeRetry returns what to load after a failure: the same request, once,
// then for an autoplay pick the next best streams. Callers hold the lock.
func (p *Player) takeRetry() *PlayRequest {
	if p.now == nil || !p.cfg.RetryLoads {
		return nil
	}
	req := *p.now
	switch {
	case req.Retry:
		req.Retry = false
	case len(req.Others) > 0 && p.cfg.Autoplay:
		req = p.now.Others[0]
		req.Others = p.now.Others[1:]
		req.Auto = true
	default:
		return nil
	}
	req.retried = true
	p.again = p.now
	p.replacing = true // the clip's events until then aren't the end of anything
	return &req
}

// retry loads req in place of the request that failed, unless something else
// was picked or mpv was closed in the meantime.
func (p *Player) retry(req PlayRequest) {
	p.mu.Lock()
	failed := p.again
	p.mu.Unlock()
	if failed == nil {
		return
	}
	if req.URL != failed.URL {
		p.emit(NoticeMsg{Text: "didn't load — trying another stream"})
		p.start(req)
		return
	}
	p.emit(NoticeMsg{Text: "didn't load — trying once more"})
	time.AfterFunc(retryWait, func() {
		p.mu.Lock()
		same := p.now == failed
		p.mu.Unlock()
		if same {
			p.start(req)
		}
	})
}

// markErrorClip drops anything queued behind a status clip, once per file.
// Callers hold the lock.
func (p *Player) markErrorClip() {
	if p.clip {
		return
	}
	p.clip = true // also stops an autoplay pick still on its way
	p.queued = nil
	p.state.NextLabel = ""
	p.ended = true // nothing worth waiting for: n plays straight away
}

// duration asks mpv for the file's length, 0 while it doesn't know.
func (p *Player) duration() float64 {
	m, err := p.command("get_property", "duration")
	if err != nil {
		return 0
	}
	d, _ := m["data"].(float64)
	return d
}

// ── Public controls ───────────────────────────────────────────────────────────

// Play returns a tea.Cmd so screens can fire it without blocking the UI.
func (p *Player) Play(req PlayRequest) tea.Cmd {
	return func() tea.Msg { return p.play(req) }
}

func (p *Player) play(req PlayRequest) tea.Msg {
	p.plays.Add(1)
	defer p.plays.Add(-1)
	p.playMu.Lock()
	defer p.playMu.Unlock()

	if err := p.connect(); err != nil {
		return ErrMsg{Err: err}
	}

	// Flush the outgoing item's position before we lose track of it.
	p.mu.Lock()
	prev, prevSt := p.now, p.state
	p.replacing = true
	p.prefetched = false
	p.seekedAt = time.Time{}
	p.historied = false
	p.clip = false
	p.restarted = false
	if !req.retried {
		p.queued = nil // choosing something now supersedes whatever was lined up
		p.noAuto = false
	}
	p.ended = false
	req.track = account.TrackFor(req.Entry.ID, req.Entry.Name, req.MediaType, req.VideoID, req.Queue)
	p.now = &req
	p.seekTo = req.Resume
	p.state = State{
		Alive:   true,
		Loading: true,
		Label:   req.Label,
		VideoID: req.VideoID,
	}
	if p.queued != nil {
		p.state.NextLabel = p.queued.Label
	}
	if req.Queue != nil {
		p.state.QueuePos = req.Queue.Index + 1
		p.state.QueueLen = len(req.Queue.Episodes)
	}
	st := p.state
	p.mu.Unlock()

	p.record(prev, prevSt, true)

	// Set before the load so mpv has it for the first frame. It is a global
	// property rather than a per-file one, so it survives the loadfile.
	if title := mpvTitle(req); title != "" {
		p.command("set_property", "force-media-title", title)
	} else {
		p.command("set_property", "force-media-title", "")
	}

	p.setLangs()
	if err := p.load(req); err != nil {
		p.mu.Lock()
		p.replacing = false
		p.state.Loading = false
		p.mu.Unlock()
		return ErrMsg{Err: err}
	}
	return StateMsg{State: st}
}

// setLangs passes on a subtitle language changed since mpv was opened.
func (p *Player) setLangs() {
	p.mu.Lock()
	want := langList(p.cfg.SubtitleLang)
	changed := want != p.slang
	p.slang = want
	p.mu.Unlock()
	if changed {
		p.command("set_property", "slang", want)
	}
}

// load replaces the file in mpv. Headers go with the file, so the next one
// doesn't get them. Named arguments because mpv 0.38 put another one ahead of
// the options.
func (p *Player) load(req PlayRequest) error {
	if len(req.Headers) == 0 {
		_, err := p.command("loadfile", req.URL, "replace")
		return err
	}
	_, err := p.request(4*time.Second, map[string]any{
		"name": "loadfile", "url": req.URL, "flags": "replace",
		"options": map[string]string{"http-header-fields": headerFields(req.Headers)},
	})
	return err
}

// headerFields is h as mpv's list option, which commas separate.
func headerFields(h stremio.Headers) string {
	var out []string
	for k, v := range h {
		out = append(out, k+": "+strings.ReplaceAll(v, ",", `\,`))
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// Stop quits mpv outright. `stop` alone leaves the window sitting there when
// the user's mpv.conf sets idle=yes, which looks like the key did nothing.
func (p *Player) Stop() tea.Cmd {
	return func() tea.Msg {
		p.playMu.Lock()
		defer p.playMu.Unlock()

		p.mu.Lock()
		c, now, st := p.conn, p.now, p.state
		p.now = nil
		p.state = State{Alive: st.Alive}
		p.mu.Unlock()

		p.record(now, st, true)
		p.command("quit")
		// A stream picked before mpv has gone would load into the one closing.
		for end := time.Now().Add(3 * time.Second); c != nil && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			p.mu.Lock()
			gone := p.conn != c
			p.mu.Unlock()
			if gone {
				break
			}
		}
		return StateMsg{}
	}
}

// Quit flushes position and tells mpv to exit.
func (p *Player) Quit() {
	p.Shutdown()
	p.command("quit")
}

// Shutdown flushes the current position without touching mpv.
func (p *Player) Shutdown() {
	p.mu.Lock()
	now, st := p.now, p.state
	p.mu.Unlock()
	p.record(now, st, true)
}
