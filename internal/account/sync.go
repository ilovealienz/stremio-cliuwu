package account

import (
	"cmp"
	"encoding/json"
	"errors"
	"math"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Track is the title a report is about.
type Track struct {
	ShowID  string // the library item's id: the series or the movie
	VideoID string
	Name    string
	Type    string          // "movie" or "series"
	Videos  []stremio.Video // the whole series, for the watched field
	Next    string          // the episode after this one, if it has aired
}

// pushEvery is how often progress goes up while playing.
const pushEvery = 2 * time.Minute

// pauseGap stops pause and unpause in a row from sending a push each.
const pauseGap = 15 * time.Second

// minLen matches the player's: anything shorter is an addon's status clip.
const minLen = 180

// Ids the Stremio apps can look up.
var syncable = regexp.MustCompile(`^(tt\d+|(kitsu|mal|anilist|anidb|tmdb):\d+)$`)

func canSync(t Track) bool {
	return (t.Type == "movie" || t.Type == "series") && Syncable(t.ShowID) && t.VideoID != ""
}

// forAccount puts a title under the id the account knows it by: an anime
// shown here with imdb episodes goes under that imdb id, which Cinemeta, and
// so every Stremio app, can look up. With Kitsu on, it goes under its kitsu
// entry instead.
func forAccount(t Track) Track {
	if Kitsu.Load() {
		kt, _, ok := toKitsu(t, nil)
		if ok || imdbOf(t.VideoID) == "" {
			return kt
		}
		// No kitsu entry, such as a special: the imdb show has it.
	}
	if strings.HasPrefix(t.ShowID, "tt") {
		return t
	}
	tt := imdbOf(t.VideoID)
	for i := 0; tt == "" && i < len(t.Videos); i++ {
		tt = imdbOf(t.Videos[i].ID)
	}
	if tt == "" {
		tt = knownImdb(t.ShowID)
	} else {
		imdbMu.Lock()
		imdbs[t.ShowID] = tt
		imdbMu.Unlock()
	}
	if tt == "" {
		return t
	}
	if t.VideoID == t.ShowID {
		t.VideoID = tt
	}
	t.ShowID = tt
	return t
}

func imdbOf(video string) string {
	id, _, ok := strings.Cut(video, ":")
	if !ok || !strings.HasPrefix(id, "tt") {
		return ""
	}
	return id
}

var (
	imdbMu sync.Mutex
	imdbs  = map[string]string{} // title id: its imdb id here, "" for none
)

// knownImdb looks in history once per title, as playback asks every tick.
func knownImdb(id string) string {
	imdbMu.Lock()
	defer imdbMu.Unlock()
	tt, ok := imdbs[id]
	if !ok {
		tt = store.AccountID(id)
		imdbs[id] = tt
	}
	return tt
}

// Syncable reports whether a title id is one the Stremio apps can look up.
func Syncable(id string) bool { return syncable.MatchString(id) }

// play is what one file has done since its last push.
type play struct {
	t        Track
	pos, dur float64 // seconds
	watched  float64 // seconds really played, seeks left out
	lastPos  float64
	finished bool
	final    bool // stopped: push and forget
	dirty    bool
	due      bool
	sent     time.Time
	tries    int
	at       time.Time // not before this, after a failure
}

type mark struct {
	t     Track
	ids   []string
	on    bool
	isAll bool // no episode list to go by: the whole title
	exact bool // t.ShowID is the account's id already
	op    int
	tries int
	at    time.Time
}

// What a mark does.
const (
	opMark   = iota
	opForget // deleted from history here: unwatched, and out of Continue Watching
	opWipe   // the whole title deleted from history
	opLibrary
)

// retryIn is the wait before each retry of a stop or a mark that failed.
var retryIn = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute}

var (
	mu      sync.Mutex
	plays   []*play
	marks   []mark
	kick    = make(chan struct{}, 1)
	busy    atomic.Bool
	expired atomic.Bool
	start   sync.Once

	done string // the file last finished: a stop after the end isn't news

	// Notify reports a failed push, once per kind of failure.
	Notify  func(string)
	lastErr string

	now = time.Now
)

func signedIn() bool { return Current().Key != "" && !expired.Load() }

// Manual stops sync going on by itself: only SyncNow talks to the account.
var Manual atomic.Bool

func auto() bool { return signedIn() && !Manual.Load() }

// SetManual turns Manual on or off. Off sends what waited.
func SetManual(on bool) {
	Manual.Store(on)
	mu.Lock()
	savePending() // what waits is kept only while held
	if !on {
		os.Remove(pendingFile())
	}
	mu.Unlock()
	if !on && signedIn() {
		wake()
	}
}

// syncing lets marks made with Manual on go up, during SyncNow.
var syncing atomic.Bool

func held() bool { return Manual.Load() && !syncing.Load() }

func wake() {
	start.Do(func() { go worker() })
	select {
	case kick <- struct{}{}:
	default:
	}
}

// Progress records playback at pos of dur seconds. final is a stop or a
// switch to another file.
func Progress(t Track, pos, dur float64, final bool) {
	if !auto() || dur < minLen || pos <= 0 {
		return
	}
	if t = forAccount(t); !canSync(t) {
		return
	}
	mu.Lock()
	var p *play
	for _, q := range plays {
		if q.t.ShowID == t.ShowID && q.t.VideoID == t.VideoID && !q.final {
			p = q
		}
	}
	key := t.ShowID + "\x00" + t.VideoID
	// A late tick after the end would put the finished file back at the credits.
	if p == nil && key == done && (final || store.IsWatchedAt(pos, dur)) {
		mu.Unlock()
		return
	}
	if p == nil {
		done = ""
		// One file plays at a time: whatever came before has stopped.
		kept := plays[:0]
		for _, q := range plays {
			if !q.final {
				q.final, q.due = true, q.due || q.dirty
			}
			if q.due {
				kept = append(kept, q)
			}
		}
		plays = kept
		p = &play{t: t, lastPos: pos, due: true}
		plays = append(plays, p)
	}
	if d := pos - p.lastPos; d > 0 && d <= 5 {
		p.watched += d
	}
	p.lastPos = pos
	if pos != p.pos || dur != p.dur {
		p.pos, p.dur, p.dirty = pos, dur, true
	}
	p.t.Next = t.Next
	if final {
		p.final, p.due = true, true
	}
	if p.dirty && now().Sub(p.sent) >= pushEvery {
		p.due = true
	}
	due := p.due
	mu.Unlock()
	if due {
		wake()
	}
}

// Finished records that a file was watched to the end.
func Finished(t Track, dur float64) {
	if !auto() || dur < minLen {
		return
	}
	if t = forAccount(t); !canSync(t) {
		return
	}
	Progress(t, dur, dur, false)
	mu.Lock()
	done = t.ShowID + "\x00" + t.VideoID
	for _, p := range plays {
		if p.t.ShowID == t.ShowID && p.t.VideoID == t.VideoID && !p.final {
			p.finished, p.final, p.due, p.dirty = true, true, true, true
		}
	}
	mu.Unlock()
	wake()
}

// Paused pushes progress now rather than at the next tick, as Stremio does.
func Paused(t Track) {
	if !auto() {
		return
	}
	t = forAccount(t)
	mu.Lock()
	due := false
	for _, p := range plays {
		if p.t.ShowID == t.ShowID && p.t.VideoID == t.VideoID && !p.final && p.dirty && now().Sub(p.sent) >= pauseGap {
			p.due, due = true, true
		}
	}
	mu.Unlock()
	if due {
		wake()
	}
}

// Mark sends a watched mark made by hand. ids are episodes of t.Videos; none
// marks the whole title, as for a movie.
func Mark(t Track, ids []string, on bool) {
	queue(mark{t: t, ids: ids, on: on, isAll: len(ids) == 0})
}

// Forget sends a history delete. ids are episodes of t.Videos; none means the
// whole title, as for a movie.
func Forget(t Track, ids []string) { queue(mark{t: t, ids: ids, isAll: len(ids) == 0, op: opForget}) }

// Wipe sends a title's history delete: every episode unwatched, no resume
// point. It goes to every account item the title here took in too.
func Wipe(t Track) {
	ids := append([]string{forAccount(t).ShowID, t.ShowID}, store.Aliases(t.ShowID)...)
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		queue(mark{t: Track{ShowID: id, VideoID: id, Name: t.Name, Type: t.Type}, isAll: true, op: opWipe, exact: true})
	}
}

// Library adds a title to the account's Library, the website's favourites,
// or takes it out.
func Library(t Track, in bool) { queue(mark{t: t, on: in, isAll: true, op: opLibrary}) }

// pending reports a change for id still to go up.
func pending(id string) bool {
	mu.Lock()
	defer mu.Unlock()
	return slices.ContainsFunc(marks, func(m mark) bool { return m.t.ShowID == id })
}

// WipeAll clears the watch history of every title on the account, a
// hundred at a time. Library membership stays.
func WipeAll() error {
	key := Current().Key
	if !signedIn() {
		return nil
	}
	rows, err := metaRows(key)
	ids := make([]string, 0, len(rows))
	for id := range rows {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for len(ids) > 0 && err == nil {
		n := min(batch, len(ids))
		err = wipeBatch(key, ids[:n])
		ids = ids[n:]
	}
	if errors.Is(err, ErrSession) {
		expired.Store(true)
	}
	return err
}

func wipeBatch(key string, ids []string) error {
	raws, err := getItems(key, ids)
	if err != nil {
		return err
	}
	at := now()
	var out []json.RawMessage
	for _, raw := range raws {
		it, err := parseItem(raw, Track{}, at)
		if err != nil || it.head.Type == "other" || it.head.ID == "" {
			continue
		}
		s := &it.st
		if s.Watched == nil && s.TimeOffset == 0 && s.TimesWatched == 0 && s.FlaggedWatched == 0 {
			continue // nothing to clear
		}
		s.Watched = nil
		s.TimeOffset, s.TimeWatched, s.TimesWatched, s.FlaggedWatched = 0, 0, 0, 0
		b, err := it.encode(at)
		if err == nil {
			out = append(out, b)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return putItems(key, out)
}

// queue keeps marks with Manual on too, for the next SyncNow.
func queue(m mark) {
	if !signedIn() {
		return
	}
	switch {
	case m.exact:
	case Kitsu.Load():
		if groups := byKitsu(m.t.Videos, m.ids); groups != nil {
			for _, ids := range groups {
				n := m
				n.ids, n.t.VideoID = ids, ids[0]
				queue(n)
			}
			return
		}
		kt, ids, ok := toKitsu(m.t, m.ids)
		if ok {
			m.t, m.ids = kt, ids
		} else {
			m.t = forAccount(m.t)
		}
	default:
		m.t = forAccount(m.t)
	}
	if !canSync(m.t) {
		return
	}
	mu.Lock()
	marks = append(marks, m)
	if held() {
		savePending()
	}
	mu.Unlock()
	if !held() {
		wake()
	}
}

// Flush waits up to d for pending pushes, for quitting.
func Flush(d time.Duration) {
	if held() {
		return
	}
	wake()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		mu.Lock()
		t := now()
		left := false
		for _, m := range marks {
			left = left || !t.Before(m.at)
		}
		for _, p := range plays {
			left = left || p.due && !t.Before(p.at)
		}
		mu.Unlock()
		if !left && !busy.Load() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func worker() {
	for range kick {
		busy.Store(true)
		for step() {
		}
		busy.Store(false)
	}
}

// step sends one pending change. It reports whether there may be more.
func step() bool {
	key := Current().Key
	if key == "" || expired.Load() {
		mu.Lock()
		plays, marks = nil, nil
		mu.Unlock()
		return false
	}
	if held() {
		return false
	}

	mu.Lock()
	var (
		m    *mark
		p    play
		took *play
	)
	t := now()
	// Marks go in order per title: one waiting to retry holds back the rest.
	held := map[string]bool{}
	for i, mm := range marks {
		if held[mm.t.ShowID] {
			continue
		}
		if t.Before(mm.at) {
			held[mm.t.ShowID] = true
			continue
		}
		marks = append(marks[:i], marks[i+1:]...)
		m = &mm
		break
	}
	if m == nil {
		for _, q := range plays {
			if q.due && !t.Before(q.at) {
				took, p = q, *q
				q.watched, q.finished, q.due, q.dirty = 0, false, false, false
				q.sent = now()
				break
			}
		}
	}
	show := ""
	switch {
	case m != nil:
		show = m.t.ShowID
	case took != nil:
		show = p.t.ShowID
	}
	mu.Unlock()
	if m == nil && took == nil {
		return false
	}

	// Read afresh each time: another device may have changed it since.
	raw, err := getItem(key, show)
	var out []byte
	if err == nil {
		if m != nil {
			out, err = applyMark(raw, *m, now())
		} else {
			out, err = applyPlay(raw, p, now())
		}
	}
	if err == nil && out != nil {
		err = putItem(key, out)
	}

	mu.Lock()
	if err == nil {
		lastErr = ""
	}
	again := err != nil && !errors.Is(err, ErrSession)
	if again && m != nil && m.tries < len(retryIn) {
		m.at = now().Add(retryIn[m.tries])
		m.tries++
		marks = slices.Insert(marks, 0, *m)
		time.AfterFunc(m.at.Sub(now()), wake)
	}
	if err == nil && took != nil {
		// Newer progress is up: an older stop's retry would undo it.
		plays = slices.DeleteFunc(plays, func(q *play) bool {
			return q != took && q.t.ShowID == show && q.tries > 0
		})
	}
	if err != nil && took != nil && !p.final {
		// Goes again with the next push.
		took.watched += p.watched
		took.finished = took.finished || p.finished
		took.dirty = true
	}
	if again && took != nil && p.final && took.tries < len(retryIn) {
		took.at = now().Add(retryIn[took.tries])
		took.tries++
		took.watched += p.watched
		took.finished = took.finished || p.finished
		took.due = true
		time.AfterFunc(took.at.Sub(now()), wake)
	} else if took != nil && p.final {
		// A stopped file is done once it has gone up, or given up on.
		for i, q := range plays {
			if q == took {
				plays = append(plays[:i], plays[i+1:]...)
				break
			}
		}
	}
	mu.Unlock()

	if err != nil {
		if errors.Is(err, ErrSession) {
			expired.Store(true)
		}
		report(err)
	}
	return true
}

func report(err error) {
	mu.Lock()
	same := err.Error() == lastErr
	lastErr = err.Error()
	mu.Unlock()
	if !same && Notify != nil {
		Notify(err.Error())
	}
}

// ── The library item ─────────────────────────────────────────────────────────

// Only these fields are ours to change. Everything else on the item, and in
// its state, goes back as it came.
type itemHead struct {
	ID          string          `json:"_id"`
	Name        string          `json:"name"`
	Type        string          `json:"type"`
	Poster      string          `json:"poster"`
	PosterShape string          `json:"posterShape"`
	Removed     bool            `json:"removed"`
	Temp        bool            `json:"temp"`
	CTime       string          `json:"_ctime"`
	MTime       string          `json:"_mtime"`
	Hints       json.RawMessage `json:"behaviorHints"`
}

type itemState struct {
	LastWatched        *string `json:"lastWatched"`
	TimeWatched        float64 `json:"timeWatched"`
	TimeOffset         float64 `json:"timeOffset"`
	OverallTimeWatched float64 `json:"overallTimeWatched"`
	TimesWatched       float64 `json:"timesWatched"`
	FlaggedWatched     float64 `json:"flaggedWatched"`
	Duration           float64 `json:"duration"`
	VideoID            *string `json:"video_id"`
	Watched            *string `json:"watched"`
	NoNotif            bool    `json:"noNotif"`
}

type item struct {
	raw   map[string]json.RawMessage
	rawSt map[string]json.RawMessage
	head  itemHead
	st    itemState
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func parseItem(raw []byte, t Track, at time.Time) (*item, error) {
	it := &item{raw: map[string]json.RawMessage{}, rawSt: map[string]json.RawMessage{}}
	if raw == nil {
		// A title played but never added shows in Continue Watching only.
		it.head = itemHead{ID: t.ShowID, Name: t.Name, Type: t.Type, Poster: posterOf(t.ShowID),
			PosterShape: "poster", Removed: true, Temp: true, CTime: stamp(at), Hints: json.RawMessage("{}")}
		return it, nil
	}
	if err := json.Unmarshal(raw, &it.raw); err != nil {
		return nil, err
	}
	if it.raw == nil {
		it.raw = map[string]json.RawMessage{} // "null"
	}
	if err := json.Unmarshal(raw, &it.head); err != nil {
		return nil, err
	}
	// Core drops an item without these.
	h := &it.head
	h.ID, h.Name, h.Type = cmp.Or(h.ID, t.ShowID), cmp.Or(h.Name, t.Name), cmp.Or(h.Type, t.Type)
	// Continue Watching shows the item's own poster, blank without one.
	h.Poster = cmp.Or(h.Poster, posterOf(h.ID))
	if s := it.raw["state"]; len(s) > 0 && string(s) != "null" {
		if err := json.Unmarshal(s, &it.rawSt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(s, &it.st); err != nil {
			return nil, err
		}
	}
	return it, nil
}

// posterOf is the poster Stremio's own apps give a new item, "" if unknown.
func posterOf(id string) string {
	if k, ok := strings.CutPrefix(id, "kitsu:"); ok {
		return "https://media.kitsu.app/anime/poster_images/" + k + "/medium.jpg"
	}
	if strings.HasPrefix(id, "tt") {
		return "https://images.metahub.space/poster/small/" + id + "/img"
	}
	return ""
}

func overlay(dst map[string]json.RawMessage, v any) {
	b, _ := json.Marshal(v)
	var m map[string]json.RawMessage
	json.Unmarshal(b, &m)
	for k, x := range m {
		dst[k] = x
	}
}

func (it *item) encode(at time.Time) ([]byte, error) {
	s := &it.st
	// Core's rule: an item no one added stays out of the Library until watched.
	if it.head.Temp && s.TimesWatched == 0 {
		it.head.Removed = true
	}
	if it.head.Hints == nil {
		it.head.Hints = json.RawMessage("{}")
	}
	for _, f := range []*float64{&s.TimeWatched, &s.TimeOffset, &s.OverallTimeWatched, &s.Duration} {
		*f = math.Round(math.Max(*f, 0))
	}
	it.head.MTime = stamp(at)
	overlay(it.rawSt, s)
	overlay(it.raw, it.head)
	st, err := json.Marshal(it.rawSt)
	if err != nil {
		return nil, err
	}
	it.raw["state"] = st
	return json.Marshal(it.raw)
}

// quiet stamps a change that isn't watching just past the item's own time:
// newer, so every device takes it, but stremio orders Continue Watching by
// it, and the title shouldn't jump to the front for it.
func quiet(it *item, at time.Time) time.Time {
	t, err := time.Parse(time.RFC3339, it.head.MTime)
	if err != nil || !t.Before(at) {
		return at
	}
	return t.Add(time.Millisecond)
}

func str(s string) *string { return &s }

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (it *item) video() string {
	if it.st.VideoID == nil {
		return ""
	}
	return *it.st.VideoID
}

// moveTo points the item at another episode, as core's player does.
func (it *item) moveTo(id string) {
	s := &it.st
	s.VideoID = str(id)
	s.OverallTimeWatched += s.TimeWatched
	s.TimeWatched = 0
	s.FlaggedWatched = 0
}

func (it *item) setBits(t Track, ids []string, on bool) {
	if t.Type != "series" || len(t.Videos) == 0 {
		return
	}
	f := ""
	if it.st.Watched != nil {
		f = *it.st.Watched
	}
	if nf, ok := setWatched(f, t.Videos, ids, on); ok {
		it.st.Watched = str(nf)
	}
}

// firstUnwatched is the first aired, unwatched episode after from, as core
// moves on after a season mark. Specials only follow specials.
func (it *item) firstUnwatched(t Track, from string, at time.Time) string {
	ids := episodeIDs(t.Videos)
	w, ok := decodeWatched(deref(it.st.Watched), ids)
	if !ok {
		return ""
	}
	byID := make(map[string]stremio.Video, len(t.Videos))
	for _, v := range t.Videos {
		byID[v.ID] = v
	}
	k := slices.Index(ids, from)
	if k < 0 {
		return ""
	}
	cur := byID[from]
	for j := k + 1; j < len(ids); j++ {
		v := byID[ids[j]]
		if v.Season == 0 && cur.Season != 0 {
			continue
		}
		if released(v) > at.UnixMilli() {
			return ""
		}
		if !w[j] {
			return ids[j]
		}
	}
	return ""
}

func applyPlay(raw []byte, p play, at time.Time) ([]byte, error) {
	it, err := parseItem(raw, p.t, at)
	if err != nil {
		return nil, err
	}
	s := &it.st
	if it.video() != p.t.VideoID {
		it.moveTo(p.t.VideoID)
	}
	ms := p.watched * 1000
	s.TimeWatched += ms
	s.OverallTimeWatched += ms
	s.TimeOffset = p.pos * 1000
	s.Duration = p.dur * 1000
	s.LastWatched = str(stamp(at))
	// Played but not in the Library: Continue Watching only.
	it.head.Temp = it.head.Temp || it.head.Removed

	// Watched by the same rule as the history here, so both sides agree.
	done := p.finished || store.IsWatchedAt(p.pos, p.dur)
	if s.FlaggedWatched == 0 && done {
		s.FlaggedWatched = 1
		if p.t.Type != "series" { // core counts episodes too, and stremio then ticks the whole show
			s.TimesWatched++
		}
		it.setBits(p.t, []string{p.t.VideoID}, true)
	}
	// Stopped in the credits: Continue Watching moves on, as it does here.
	if p.finished || p.final && done {
		s.TimeOffset = 0
		if p.t.Next != "" {
			it.moveTo(p.t.Next)
			s.TimeOffset = 1 // Continue Watching shows the next episode from its start
		}
	}
	return it.encode(at)
}

func applyMark(raw []byte, m mark, at time.Time) ([]byte, error) {
	if raw == nil && !m.on {
		return nil, nil // nothing there to undo
	}
	it, err := parseItem(raw, m.t, at)
	if err != nil {
		return nil, err
	}
	if m.op == opLibrary || m.op == opForget || !m.on && m.op != opWipe {
		at = quiet(it, at)
	}
	s := &it.st
	switch {
	case m.op == opLibrary:
		// Out of the Library but still resuming: stays in Continue Watching.
		it.head.Removed, it.head.Temp = !m.on, !m.on && s.TimeOffset > 0
		return it.encode(at)
	case m.op == opWipe || m.op == opForget && m.isAll:
		if m.op == opWipe {
			s.Watched = nil
		}
		s.TimeOffset, s.TimeWatched, s.TimesWatched, s.FlaggedWatched = 0, 0, 0, 0
		return it.encode(at)
	case m.op == opForget:
		it.setBits(m.t, m.ids, false)
		if slices.Contains(m.ids, it.video()) {
			s.TimeOffset, s.TimeWatched, s.FlaggedWatched = 0, 0, 0
		}
		return it.encode(at)
	case m.isAll:
		if m.on {
			s.TimesWatched++
			s.LastWatched = str(stamp(at))
			s.TimeOffset = 0
		} else {
			// Core keeps flaggedWatched, but other apps read it as watched.
			s.TimesWatched, s.FlaggedWatched = 0, 0
		}
		return it.encode(at)
	}
	it.setBits(m.t, m.ids, m.on)
	if m.on {
		// As core does: a mark moves it to the newest marked episode's air
		// date, never back, so ticking off old episodes doesn't reorder.
		for _, v := range m.t.Videos {
			r, err := time.Parse(time.RFC3339, v.Released)
			if err != nil || !slices.Contains(m.ids, v.ID) {
				continue
			}
			if old, err := time.Parse(time.RFC3339, deref(s.LastWatched)); err != nil || r.After(old) {
				s.LastWatched = str(stamp(r))
			}
		}
		if cur := it.video(); slices.Contains(m.ids, cur) {
			next := m.t.Next
			if len(m.ids) > 1 {
				next = it.firstUnwatched(m.t, cur, at)
			}
			s.TimeOffset = 0
			if next != "" {
				it.moveTo(next)
				s.TimeOffset = 1
			}
		}
	}
	return it.encode(at)
}

// TrackFor builds a Track. q is the episode queue for a series, nil for a movie.
func TrackFor(id, name, typ, videoID string, q *stremio.EpQueue) Track {
	t := Track{ShowID: id, Name: name, Type: typ, VideoID: videoID}
	if q == nil {
		return t
	}
	t.Videos = q.All
	if len(t.Videos) == 0 {
		t.Videos = q.Episodes
	}
	if n, _, ok := q.Upcoming(); ok && aired(n) {
		t.Next = n.ID
	}
	return t
}

func aired(v stremio.Video) bool {
	r, err := time.Parse(time.RFC3339, v.Released)
	return err != nil || !r.After(now())
}
