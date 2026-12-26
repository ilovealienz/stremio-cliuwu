package account

import (
	"cmp"
	"encoding/json"
	"errors"
	"math"
	"net/http"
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
	return (t.Type == "movie" || t.Type == "series" || !Syncable(t.ShowID)) && Handles(t.Type, t.ShowID) && t.VideoID != ""
}

// Claimed is the base of an installed addon that names id as its own for
// details, or "", and the type it names. Stremio's apps look a title up the
// same way. For "other", a library's file list, any type the addon names
// will do.
var Claimed func(typ, id string) (base, kind string)

// Files lists the ids of a library entry's files, in the addon's order.
var Files func(id, base string) ([]string, error)

// Handles reports whether a title can go to the account: one every Stremio
// app can look up, or one an installed addon claims.
func Handles(typ, id string) bool {
	if Syncable(id) {
		return true
	}
	if Claimed == nil {
		return false
	}
	base, _ := Claimed(typ, id)
	return base != ""
}

// forAccount puts a title under the id the account knows it by: an anime
// shown here with imdb episodes goes under that imdb id, which Cinemeta, and
// so every Stremio app, can look up. With Kitsu on, it goes under its kitsu
// entry instead.
func forAccount(t Track) Track {
	if t.Type == "other" && Claimed != nil {
		if _, kind := Claimed(t.Type, t.ShowID); kind != "" {
			t.Type = kind // as the addon has it, so the account's apps can open it
		}
	}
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

// clearImdbs starts over for another profile's history.
func clearImdbs() {
	imdbMu.Lock()
	clear(imdbs)
	imdbMu.Unlock()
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

// A change waits gatherFor for another, up to gatherMax in all. It is saved
// already, so closing the app meanwhile loses nothing.
const (
	gatherFor = time.Second
	gatherMax = 5 * time.Second
)

// downAfter is how many of those mean the account is down, not the title.
const downAfter = 3

// retryIn is the wait before each retry of a stop or a mark that failed.
var retryIn = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute}

var (
	mu      sync.Mutex
	plays   []*play
	marks   []mark
	flying  []mark    // being sent now, all for one title
	gather  time.Time // changes wait until then for more to go with them
	first   time.Time // when the oldest of them was made
	downs   int       // tries in a row the account didn't answer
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
	if on {
		// Its end won't be reported any more, and an open play holds back
		// pulls. Sync now sends its progress from history.
		mu.Lock()
		plays = nil
		mu.Unlock()
	}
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
	// Written so a NaN from the player fails too.
	if !auto() || !(dur >= minLen) || math.IsInf(dur, 0) || !(pos > 0) {
		return
	}
	pos = min(pos, dur)
	title := t.ShowID
	if t = forAccount(t); !canSync(t) {
		return
	}
	store.NoteAlias(title, t.ShowID) // for deleting it there too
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
		m := mark{t: Track{ShowID: id, VideoID: id, Name: t.Name, Type: t.Type}, isAll: true, op: opWipe, exact: true}
		if mine, shared := store.Shared(id, t.ShowID); shared {
			// Another title here plays under it too, such as another part
			// of an anime: only this one's resume point goes.
			m.op, m.isAll, m.ids = opForget, false, mine
			if len(mine) == 0 {
				continue
			}
		}
		queue(m)
	}
}

// Library adds a title to the account's Library, the website's favourites,
// or takes it out. An anime can be there under another id too, from before it
// was played here or before the anime setting changed.
func Library(t Track, in bool) {
	queue(mark{t: t, on: in, isAll: true, op: opLibrary})
	if in {
		return
	}
	acc := forAccount(t).ShowID
	ids := append([]string{t.ShowID, knownImdb(t.ShowID)}, store.Aliases(t.ShowID)...)
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		if id != acc && inLibrary(id) {
			queue(mark{t: Track{ShowID: id, VideoID: id, Name: t.Name, Type: t.Type}, isAll: true, op: opLibrary, exact: true})
		}
	}
}

// Waiting counts the changes still to go up.
func Waiting() int {
	mu.Lock()
	defer mu.Unlock()
	return len(marks)
}

// pending reports a change for id still to go up.
func pending(id string) bool {
	mu.Lock()
	defer mu.Unlock()
	same := func(m mark) bool { return m.t.ShowID == id }
	return slices.ContainsFunc(flying, same) || slices.ContainsFunc(marks, same)
}

// WipeAll clears the watch history of every title on the account, a
// hundred at a time. Library membership stays.
func WipeAll() error {
	key := Current().Key
	if !signedIn() {
		return nil
	}
	if !pendingRead() {
		return errPending
	}
	mu.Lock()
	if Current().Key != key {
		mu.Unlock()
		return ErrSession
	}
	// Ticks still waiting would come back after it.
	marks = slices.DeleteFunc(marks, func(m mark) bool { return m.op != opLibrary })
	savePending()
	mu.Unlock()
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
	if errors.Is(err, ErrSession) && holdKey(key) {
		expired.Store(true)
		swapMu.RUnlock()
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
		if err != nil || it.head.ID == "" || it.head.Type == "other" && !Handles("other", it.head.ID) {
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
	return putItems(key, out, raws)
}

// queue keeps marks with Manual on too, for the next SyncNow.
func queue(m mark) {
	if !signedIn() {
		return
	}
	title := m.t.ShowID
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
	store.NoteAlias(title, m.t.ShowID)
	mu.Lock()
	marks = append(marks, m)
	savePending()
	if !held() {
		t := now()
		if !t.Before(gather) {
			first = t
		}
		gather = t.Add(gatherFor)
		if last := first.Add(gatherMax); last.Before(gather) {
			gather = last
		}
		time.AfterFunc(gather.Sub(t), wake)
	}
	mu.Unlock()
}

// Flush waits up to d for pending pushes, for quitting.
func Flush(d time.Duration) {
	if held() {
		return
	}
	mu.Lock()
	gather = time.Time{}
	mu.Unlock()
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
		left = left && !unreadMarks
		mu.Unlock()
		if !busy.Load() && (!left || !signedIn()) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Only marks are kept in a file: what finished but didn't go up needs one.
	mu.Lock()
	defer mu.Unlock()
	if Current().Key == "" {
		return
	}
	plays = slices.DeleteFunc(plays, func(p *play) bool {
		n := len(marks)
		if p.final {
			keepTick(p)
		}
		return len(marks) > n
	})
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
		plays = nil // marks wait for a sign-in to the same account
		mu.Unlock()
		return false
	}
	if held() || !pendingRead() {
		return false
	}

	mu.Lock()
	var (
		ms   []mark
		p    play
		took *play
	)
	if Current().Key != key {
		mu.Unlock() // what waits now is another profile's
		return true
	}
	t := now()
	if t.Before(gather) {
		mu.Unlock()
		return false
	}
	// Marks go in order per title: one waiting to retry holds back the rest.
	held := map[string]bool{}
	var rest []mark
	for _, m := range marks {
		id := m.t.ShowID
		held[id] = held[id] || t.Before(m.at)
		if held[id] || len(ms) > 0 && ms[0].t.ShowID != id {
			rest = append(rest, m)
			continue
		}
		ms = append(ms, m) // all of one title's go together
	}
	marks = rest
	if ms == nil {
		for _, q := range plays {
			if q.due && !t.Before(q.at) {
				took, p = q, *q
				q.watched, q.finished, q.due, q.dirty = 0, false, false, false
				q.sent = now()
				break
			}
		}
	}
	flying = ms
	show := ""
	switch {
	case ms != nil:
		show = ms[0].t.ShowID
	case took != nil:
		show = p.t.ShowID
	}
	mu.Unlock()
	if ms == nil && took == nil {
		return false
	}

	// Read afresh each time: another device may have changed it since.
	raw, err := getItem(key, show)
	noAnswer := err != nil && !answered(err)
	if err == nil && raw == nil && known(show) {
		err = errMissing
	}
	var out []byte
	if err == nil {
		if ms != nil {
			out, err = applyMarks(raw, ms, now())
		} else {
			out, err = applyPlay(raw, p, now())
		}
	}
	if err == nil && out != nil {
		err = putItem(key, out, raw)
		noAnswer = err != nil && !answered(err)
		for _, m := range ms {
			if err == nil && m.op == opLibrary && holdKey(key) {
				noteLib(show, m.on)
				swapMu.RUnlock()
			}
		}
	}

	mu.Lock()
	flying = nil
	if Current().Key != key {
		mu.Unlock() // signed out meanwhile: the file still has a mark not sent
		return true
	}
	if err == nil {
		lastErr = ""
	}
	if noAnswer {
		downs++
	} else {
		downs = 0
	}
	again := err != nil && !errors.Is(err, ErrSession)
	switch {
	case errors.Is(err, ErrSession):
		expired.Store(true)
		marks = slices.Insert(marks, 0, ms...)
	case again && ms != nil:
		if answered(err) {
			// Offline, they wait as long as it takes; turned down, they give up.
			ms = slices.DeleteFunc(ms, func(m mark) bool { return m.tries >= len(retryIn) })
		}
		if len(ms) == 0 {
			break
		}
		at := now().Add(retryIn[min(ms[0].tries, len(retryIn)-1)])
		for i := range ms {
			ms[i].at = at
			ms[i].tries++
		}
		marks = slices.Insert(marks, 0, ms...)
		if downs >= downAfter {
			// Asking for each of the rest would only add to it.
			for i := range marks {
				if marks[i].at.Before(at) {
					marks[i].at = at
				}
			}
		}
		time.AfterFunc(at.Sub(now()), wake)
	}
	if took == nil {
		savePending()
	}
	if err == nil && took != nil {
		// Newer progress is up: an older stop's retry would undo it.
		plays = slices.DeleteFunc(plays, func(q *play) bool {
			old := q != took && q.t.ShowID == show && q.tries > 0
			if old && q.t.VideoID != p.t.VideoID {
				keepTick(q)
			}
			return old
		})
		savePending()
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
		if again {
			keepTick(took)
		}
		for i, q := range plays {
			if q == took {
				plays = append(plays[:i], plays[i+1:]...)
				break
			}
		}
	}
	mu.Unlock()

	if err != nil {
		report(err)
	}
	return true
}

// keepTick leaves a finished file's watched mark to go up when its stop
// won't. Callers hold mu.
func keepTick(p *play) {
	if !p.finished && !store.IsWatchedAt(p.pos, p.dur) {
		return
	}
	m := mark{t: p.t, on: true, isAll: p.t.Type == "movie", exact: true}
	if !m.isAll {
		m.ids = []string{p.t.VideoID}
	}
	marks = append(marks, m)
	savePending()
}

// answered reports a failure the server gave, not the network. Being asked
// to slow down isn't an answer.
func answered(err error) bool {
	var ae *apiError
	var he *stremio.HTTPError
	return errors.Is(err, ErrSession) || errors.As(err, &ae) ||
		errors.As(err, &he) && he.Code < 500 && he.Code != http.StatusTooManyRequests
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
	if f := past(it); at.Before(f) {
		at = f // another device's clock is ahead: still newer than its copy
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
	if f := past(it); !f.IsZero() && f.Before(at) {
		return f
	}
	return at
}

// past is the first time core sees as newer than the item's: it compares
// whole seconds.
func past(it *item) time.Time {
	t, err := time.Parse(time.RFC3339, it.head.MTime)
	if err != nil {
		return time.Time{}
	}
	return t.Truncate(time.Second).Add(time.Second)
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

// ticked reports an episode already watched on the account.
func (it *item) ticked(t Track, id string) bool {
	ids := episodeIDs(t.Videos)
	w, ok := decodeWatched(deref(it.st.Watched), ids)
	i := slices.Index(ids, id)
	return ok && i >= 0 && w[i]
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
	if done {
		// Unticked since, it can still be flagged: that alone isn't watched.
		if p.t.Type == "movie" && (s.FlaggedWatched == 0 || s.TimesWatched == 0) { // core counts episodes too, and stremio then ticks the whole show
			s.TimesWatched++
		}
		s.FlaggedWatched = 1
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

// applyMarks makes one title's changes in order, to go up as one. nil when
// there is nothing to send.
func applyMarks(raw []byte, ms []mark, at time.Time) (out []byte, err error) {
	it, err := parseItem(raw, ms[0].t, at)
	if err != nil {
		return nil, err
	}
	was, newest := it.head.MTime, ""
	for _, m := range ms {
		b, err := applyMark(raw, m, at)
		if err != nil {
			return nil, err
		}
		if b == nil {
			continue
		}
		if len(ms) == 1 {
			return b, nil
		}
		// Each is stamped as if alone, or every one would add a second.
		var f map[string]json.RawMessage
		var mt string
		if err := json.Unmarshal(b, &f); err != nil {
			return nil, err
		}
		json.Unmarshal(f["_mtime"], &mt)
		newest = max(newest, mt)
		f["_mtime"], _ = json.Marshal(newest)
		if out, err = json.Marshal(f); err != nil {
			return nil, err
		}
		f["_mtime"], _ = json.Marshal(was)
		if raw, err = json.Marshal(f); err != nil {
			return nil, err
		}
	}
	return out, nil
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
			// Core keeps flaggedWatched, but other apps read it as watched. With
			// the time played left in, core would tick it at the next play.
			s.TimesWatched, s.FlaggedWatched, s.TimeWatched = 0, 0, 0
		}
		return it.encode(at)
	}
	it.setBits(m.t, m.ids, m.on)
	if !m.on && slices.Contains(m.ids, it.video()) {
		s.FlaggedWatched, s.TimeWatched = 0, 0 // or core won't tick it when watched again
	} else if !m.on && len(m.ids) == 1 && s.TimeOffset == 1 {
		// Up next only because this one was ticked: this one is again, as in
		// the history here.
		ids := episodeIDs(m.t.Videos)
		if i := slices.Index(ids, m.ids[0]); i >= 0 && i+1 < len(ids) && ids[i+1] == it.video() {
			it.moveTo(m.ids[0])
			s.TimeOffset = 1
		}
	}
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
			if len(m.ids) > 1 || it.ticked(m.t, next) {
				next = it.firstUnwatched(m.t, cur, at)
			}
			s.TimeOffset = 0
			if next != "" {
				it.moveTo(next)
				s.TimeOffset = 1
			}
		} else if s.TimeOffset <= 1 {
			// Not resuming anything: Continue Watching goes on after the
			// newest tick, as the history here does. Core leaves it out.
			ids := episodeIDs(m.t.Videos)
			last := -1
			for _, id := range m.ids {
				last = max(last, slices.Index(ids, id))
			}
			if last >= 0 && last > slices.Index(ids, cur) {
				if next := it.firstUnwatched(m.t, ids[last], at); next != "" {
					it.moveTo(next)
					s.TimeOffset = 1
					it.head.Temp = it.head.Temp || it.head.Removed
				}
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
