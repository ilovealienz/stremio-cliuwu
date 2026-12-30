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
// entry instead, as it does when the account has it only that way.
func forAccount(t Track) Track {
	if t.Type == "other" && Claimed != nil {
		if _, kind := Claimed(t.Type, t.ShowID); kind != "" {
			t.Type = kind // as the addon has it, so the account's apps can open it
		}
	}
	if onKitsu(t) {
		kt, _, ok := toKitsu(t, nil)
		if ok || imdbOf(t.VideoID) == "" {
			return kt
		}
		// No kitsu entry, such as a special: the imdb show has it.
	}
	if strings.HasPrefix(t.ShowID, "tt") {
		return t
	}
	if noteOrder(t.ShowID, t.Videos) || store.IsOrder(t.ShowID) { // its list may not have loaded
		return t
	}
	if addonID(t.ShowID) && playedThere(t.ShowID) {
		return t // as Stremio has it: under the imdb id too, that one would be left behind
	}
	tt := imdbOf(t.VideoID)
	for i := 0; tt == "" && i < len(t.Videos); i++ {
		tt = imdbOf(t.Videos[i].ID)
	}
	if tt == "" {
		if !partOnly(t.VideoID, t.ShowID, t.Videos) {
			tt = knownImdb(t.ShowID)
		}
	} else {
		imdbMu.Lock()
		imdbs[t.ShowID] = tt
		imdbMu.Unlock()
	}
	if tt == "" || addonID(t.ShowID) && clearedThere(t.ShowID) && !playedThere(tt) {
		return t
	}
	if t.VideoID == t.ShowID {
		t.VideoID = tt
	}
	t.ShowID = tt
	return t
}

// addonID reports an addon's own id for a title, such as "tmdb:1399", and not
// an anime's.
func addonID(id string) bool {
	return strings.HasPrefix(id, "tmdb:") || !Syncable(id)
}

// partOnly reports a title kept under its imdb show, with none of that show's
// episodes to go by: the whole show's list didn't load, or came from an addon
// with ids of its own. The show doesn't have those: its ticks would no longer
// match its episodes, for good.
func partOnly(video, show string, videos []stremio.Video) bool {
	if len(videos) == 0 {
		return video != show && imdbOf(video) == ""
	}
	return !slices.ContainsFunc(videos, func(v stremio.Video) bool { return imdbOf(v.ID) != "" })
}

// noteOrder reports an addon's title with episodes of several shows, and has
// history remember it.
func noteOrder(id string, videos []stremio.Video) bool {
	if Syncable(id) {
		return false
	}
	show := ""
	for _, v := range videos {
		tt := imdbOf(v.ID)
		if show != "" && tt != "" && tt != show {
			imdbMu.Lock()
			imdbs[id] = ""
			imdbMu.Unlock()
			store.NoteOrder(id)
			return true
		}
		show = cmp.Or(tt, show)
	}
	return false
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
	gone     bool // deleted since
	off      bool // deleted, unticked or ticked while open, and not played on since
	dirty    bool
	due      bool
	out      bool // being sent
	sent     time.Time
	moved    time.Time // when pos last changed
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
	made  time.Time
	old   bool // from the file: it may have gone up already
	tries int
	noes  int // tries turned down, not just unanswered
	at    time.Time

	pos, dur float64 // seconds, for opPlace
}

// clears reports a mark that takes a whole title's history away.
func (m mark) clears() bool {
	return m.op == opWipe || m.isAll && (m.op == opForget || m.op == opMark && !m.on)
}

// takes reports a delete or an untick.
func (m mark) takes() bool { return m.op == opWipe || m.op == opForget || m.op == opMark && !m.on }

// What a mark does.
const (
	opMark   = iota
	opForget // deleted from history here: unwatched, and out of Continue Watching
	opWipe   // the whole title deleted from history
	opLibrary
	opPlace // stopped part way through, when the stop itself couldn't go up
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

// writeMu is held from reading items to sending them back changed, or a change
// made in between would be undone. It is taken before swapMu.
var writeMu sync.Mutex

func signedIn() bool { return Current().Key != "" && !expired.Load() }

// Manual stops sync going on by itself: only SyncNow talks to the account.
var Manual atomic.Bool

func auto() bool { return signedIn() && !Manual.Load() }

// SetManual turns Manual on or off. Off sends what waited.
func SetManual(on bool) {
	Manual.Store(on)
	if on {
		// Its end won't be reported any more, and an open play holds back
		// pulls. Sync now sends its progress from history, but not a place
		// after ticks that wait too.
		mu.Lock()
		for _, p := range plays {
			if p.final { // stopped, but not up yet
				keepStop(p)
			}
		}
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
	progress(t, pos, dur, final, false)
}

// progress is Progress, with ended for a file played to its end.
func progress(t Track, pos, dur float64, final, ended bool) {
	// Written so a NaN from the player fails too.
	if !(dur >= minLen) || math.IsInf(dur, 0) || !(pos > 0) {
		return
	}
	pos = min(pos, dur)
	if !auto() {
		if final || ended {
			tickLater(t, pos, dur)
		}
		return
	}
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
			if q.due || q.out { // it may fail yet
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
		p.pos, p.dur, p.dirty, p.moved = pos, dur, true, now()
		p.off = false
	}
	p.t.Next = t.Next
	if ended {
		done = key
		if !p.off { // deleted at its end otherwise
			p.finished, p.dirty = true, true
		}
	}
	if final || ended {
		p.final, p.due, p.gone = true, !p.off, p.off
		if p.off && !p.out {
			plays = slices.DeleteFunc(plays, func(q *play) bool { return q == p })
		}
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
	progress(t, dur, dur, false, true)
}

// tickLater queues the tick of a file watched with Manual on or an expired
// sign-in, or its place with an expired one. Left to history alone, it would
// look older than a change to the same title sent first, and never go up.
func tickLater(t Track, pos, dur float64) {
	done := store.IsWatchedAt(pos, dur)
	if Current().Key == "" || !done && Manual.Load() { // SyncNow reads the place from history
		return
	}
	title := t.ShowID
	if t = forAccount(t); !canSync(t) {
		return
	}
	store.NoteAlias(title, t.ShowID)
	mu.Lock()
	defer mu.Unlock()
	if !done {
		keepStop(&play{t: t, pos: pos, dur: dur, moved: now()})
		return
	}
	for _, m := range slices.Backward(marks) {
		if m.op == opPlace && m.t.ShowID == t.ShowID {
			break // played again since any tick
		}
		if m.op == opLibrary || m.t.ShowID != t.ShowID || !m.isAll && !slices.Contains(m.ids, t.VideoID) {
			continue
		}
		if m.on {
			return // the end, then closing mpv
		}
		break
	}
	keepTick(&play{t: t, pos: pos, dur: dur, moved: now()})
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
		if id != acc && (inLibrary(id) || favWaits(id)) {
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

// favWaits reports a favourite still to go up under id.
func favWaits(id string) bool {
	mu.Lock()
	defer mu.Unlock()
	is := func(m mark) bool { return m.op == opLibrary && m.on && m.t.ShowID == id }
	return slices.ContainsFunc(flying, is) || slices.ContainsFunc(marks, is)
}

// WipeAll clears the watch history of every title on the account, a
// hundred at a time. Library membership stays.
func WipeAll() error {
	key := Current().Key
	if !signedIn() {
		return ErrSession
	}
	if !pendingRead() {
		return errPending
	}
	writeMu.Lock()
	defer writeMu.Unlock()
	mu.Lock()
	if Current().Key != key {
		mu.Unlock()
		return ErrSession
	}
	// Ticks still waiting would come back after it.
	marks = slices.DeleteFunc(marks, func(m mark) bool { return m.op != opLibrary })
	plays = slices.DeleteFunc(plays, func(p *play) bool { return p.final })
	savePending()
	mu.Unlock()
	rows, err := listRows(key)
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
	if len(raws) < len(ids) {
		return errMissing
	}
	at := now()
	var out []json.RawMessage
	for _, raw := range raws {
		it, err := parseItem(raw, Track{}, at)
		if err != nil || it.head.ID == "" || it.head.Type == "other" && !Handles("other", it.head.ID) {
			continue
		}
		s := &it.st
		if noTicks(deref(s.Watched)) && s.TimeOffset == 0 && s.TimesWatched == 0 && s.FlaggedWatched == 0 && !it.opened() {
			continue // nothing to clear
		}
		s.Watched = nil
		s.TimeOffset, s.TimeWatched, s.TimesWatched, s.FlaggedWatched = 0, 0, 0, 0
		it.close()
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

// queue keeps marks with Manual on too, for the next SyncNow, and with an
// expired sign-in, for a new one to the same account.
func queue(m mark) {
	if Current().Key == "" {
		return
	}
	for _, c := range append(copies(m), m) {
		enqueue(c)
	}
}

func enqueue(m mark) {
	title := m.t.ShowID
	switch {
	case m.exact:
	case onKitsu(m.t):
		if groups := byKitsu(m.t.Videos, m.ids); groups != nil {
			for _, ids := range groups {
				n := m
				n.ids, n.t.VideoID = ids, ids[0]
				enqueue(n)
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
	if m.op == opLibrary && m.on {
		store.NoteFav(title, m.t.ShowID)
	}
	m.made = now()
	mu.Lock()
	if m.takes() {
		// A stop still to go up would bring it back.
		plays = slices.DeleteFunc(plays, func(p *play) bool {
			hit := p.t.ShowID == m.t.ShowID && (m.isAll || slices.Contains(m.ids, p.t.VideoID))
			if hit && !p.final { // paused: closing it wouldn't be playing on
				p.off, p.dirty, p.due = true, false, false
			}
			p.gone = hit && p.final
			return p.gone
		})
	}
	if m.op == opMark && m.on {
		// Stopping, or a stop still to go up, would put its place back.
		plays = slices.DeleteFunc(plays, func(p *play) bool {
			if p.t.ShowID != m.t.ShowID || !m.isAll && !slices.Contains(m.ids, p.t.VideoID) || p.finished || store.IsWatchedAt(p.pos, p.dur) {
				return false
			}
			if !p.final {
				p.off, p.dirty, p.due = true, false, false
			}
			p.gone = p.final
			return p.gone
		})
	}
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
		return p.final && keepStop(p)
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
	more, err := sendOne()
	if err != nil {
		report(err)
	}
	return more
}

func sendOne() (more bool, failed error) {
	writeMu.Lock()
	defer writeMu.Unlock()
	key := Current().Key
	if key == "" || expired.Load() {
		mu.Lock()
		if Current().Key != key {
			mu.Unlock() // signed in just now
			return true, nil
		}
		if key != "" {
			for _, p := range plays {
				if p.final {
					keepStop(p)
				}
			}
		}
		plays = nil // marks wait for a sign-in to the same account
		mu.Unlock()
		return false, nil
	}
	if held() || !pendingRead() {
		return false, nil
	}

	mu.Lock()
	var (
		ms   []mark
		p    play
		took *play
	)
	if Current().Key != key {
		mu.Unlock() // what waits now is another profile's
		return true, nil
	}
	t := now()
	if t.Before(gather) {
		mu.Unlock()
		return false, nil
	}
	// Marks go in order per title: one waiting to retry holds back the rest.
	held := map[string]time.Time{}
	after := map[string]time.Time{} // when a delete or untick of the title goes
	var rest []mark
	for _, m := range marks {
		id := m.t.ShowID
		if t.Before(m.at) && m.at.After(held[id]) {
			held[id] = m.at
		}
		if m.takes() {
			after[id] = held[id]
		}
		if !held[id].IsZero() || len(ms) > 0 && ms[0].t.ShowID != id {
			rest = append(rest, m)
			continue
		}
		ms = append(ms, m) // all of one title's go together
	}
	marks = rest
	if ms == nil {
		for _, q := range plays {
			if at := after[q.t.ShowID]; at.After(q.at) {
				q.at = at // or what waits would undo this
			}
			if q.due && !t.Before(q.at) {
				took, p = q, *q
				q.watched, q.finished, q.due, q.dirty = 0, false, false, false
				q.out = true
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
		return false, nil
	}

	// Read afresh each time: another device may have changed it since.
	raw, err := getItem(key, show)
	noAnswer := err != nil && !answered(err)
	switch {
	case err != nil:
	case raw == nil:
		err = checkNew(key, show)
	default:
		met.Store(key+" "+show, true)
		err = checkOld(key, show, raw)
	}
	var out []byte
	if err == nil {
		if ms != nil {
			if todo := undeleted(raw, ms); len(todo) > 0 {
				out, err = applyMarks(raw, todo, now())
			}
		} else if !overtaken(raw, p) {
			out, err = applyPlay(raw, p, now())
		} else if (p.dirty || p.tries > 0) && (p.finished || store.IsWatchedAt(p.pos, p.dur)) {
			out, err = applyMark(raw, tickOf(p), now())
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
	if took != nil {
		took.out = false
	}
	if Current().Key != key {
		mu.Unlock() // signed out meanwhile: the file still has a mark not sent
		return true, nil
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
			ms = slices.DeleteFunc(ms, func(m mark) bool { return m.noes >= len(retryIn) })
			for i := range ms {
				ms[i].noes++
			}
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
		newer := false
		plays = slices.DeleteFunc(plays, func(q *play) bool {
			newer = newer || q == took
			old := !newer && q.t.ShowID == show && q.tries > 0
			if old && q.t.VideoID != p.t.VideoID {
				keepTick(q)
			}
			return old
		})
		savePending()
	}
	if err != nil && took != nil && !p.final && !took.off {
		// Goes again with the next push.
		took.watched += p.watched
		took.finished = took.finished || p.finished
		took.dirty = true
		took.due = took.due || took.final // the next file started meanwhile
	}
	if again && took != nil && p.final && took.tries < len(retryIn) {
		took.at = now().Add(retryIn[took.tries])
		took.tries++
		took.watched += p.watched
		took.finished = took.finished || p.finished
		took.due = true
		time.AfterFunc(took.at.Sub(now()), wake)
	} else if took != nil && (p.final || took.final && !took.due) {
		// A stopped file is done once it has gone up, or given up on.
		if err != nil && !took.gone {
			keepStop(took)
		}
		for i, q := range plays {
			if q == took {
				plays = append(plays[:i], plays[i+1:]...)
				break
			}
		}
	}
	mu.Unlock()
	return true, err
}

// keepTick leaves a finished file's watched mark to go up when its stop
// won't. Callers hold mu.
func keepTick(p *play) {
	if !p.finished && !store.IsWatchedAt(p.pos, p.dur) {
		return
	}
	marks = append(marks, tickOf(*p))
	savePending()
}

// keepStop is keepTick, or leaves the place of one stopped part way. It
// reports whether anything waits now. Callers hold mu.
func keepStop(p *play) bool {
	if p.finished || store.IsWatchedAt(p.pos, p.dur) {
		keepTick(p)
		return true
	}
	if p.pos <= 0 || p.off {
		return false
	}
	marks = slices.DeleteFunc(marks, func(m mark) bool { return m.op == opPlace && m.t.ShowID == p.t.ShowID })
	marks = append(marks, mark{t: p.t, ids: []string{p.t.VideoID}, on: true, exact: true, op: opPlace, made: p.moved, at: p.at, tries: p.tries, pos: p.pos, dur: p.dur})
	savePending()
	return true
}

func tickOf(p play) mark {
	m := mark{t: p.t, on: true, isAll: p.t.Type == "movie", exact: true, made: p.moved}
	if !m.isAll {
		m.ids = []string{p.t.VideoID}
	}
	return m
}

// overtaken reports a title watched on another device since p last moved, such
// as while it was left paused here: its place there is the newer one.
func overtaken(raw []byte, p play) bool {
	it, err := parseItem(raw, p.t, p.moved)
	if raw == nil || err != nil {
		return false
	}
	last := deref(it.st.LastWatched)
	if ours, _ := stamped.Load(it.head.ID); ours == last {
		return false
	}
	t, err := time.Parse(time.RFC3339, last)
	return err == nil && t.After(p.moved) && !t.After(now()) // one to come is a wrong clock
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
	if err := json.Unmarshal(raw, &it.head); err != nil {
		return nil, err
	}
	// Core drops an item without these.
	h := &it.head
	h.ID, h.Name, h.Type = cmp.Or(h.ID, t.ShowID), cmp.Or(h.Name, t.Name), cmp.Or(h.Type, t.Type)
	// Continue Watching shows the item's own poster, blank without one.
	h.Poster = cmp.Or(h.Poster, posterOf(h.ID))
	s := it.raw["state"]
	if len(s) == 0 || string(s) == "null" {
		return nil, errHalf
	}
	if err := json.Unmarshal(s, &it.rawSt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(s, &it.st); err != nil {
		return nil, err
	}
	return it, nil
}

// errHalf is an item cut short: every one has a state, and filling in an
// empty one would clear the title's ticks.
var errHalf = errors.New("the account answered with half a title")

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

// opened reports a library with a file opened, which is in history for that
// alone.
func (it *item) opened() bool { return it.onFile() && Handles("other", it.head.ID) }

func (it *item) onFile() bool {
	h := it.head
	return h.Type != "movie" && h.Type != "series" && !Syncable(h.ID) && it.video() != "" && it.video() != h.ID
}

// close forgets which file of a library was opened, or it would come back.
// The addons may not have loaded yet.
func (it *item) close() {
	if it.onFile() {
		it.st.VideoID = nil
	}
}

// unplayed reports a title only added to the Library. Stremio's lastWatched is
// then when it was added.
func (it *item) unplayed() bool {
	s := it.st
	return it.video() == "" && s.TimeOffset == 0 && s.Duration == 0 && s.TimeWatched == 0 && s.OverallTimeWatched == 0 &&
		s.TimesWatched == 0 && noTicks(deref(s.Watched))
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
	s.LastWatched = str(stamp(it.watchedAt(p, at)))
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

// watchedAt is when p was last watched. A stop can go up long after, and
// dated then it would look newer than what was watched since, here or there.
func (it *item) watchedAt(p play, at time.Time) time.Time {
	if p.moved.IsZero() || p.moved.After(at) {
		return at
	}
	old, err := time.Parse(time.RFC3339, deref(it.st.LastWatched))
	switch {
	case err != nil || !old.After(p.moved):
		return p.moved
	case old.After(at): // a wrong clock
		return at
	}
	return old
}

// undeleted is what's left to do of ms: not a delete that is outdated, nor the
// ticks from before a delete, outdated or not. It may have gone up with its
// answer lost, and a tick sent after it would undo it.
func undeleted(raw []byte, ms []mark) (out []mark) {
	for _, m := range ms {
		if m.clears() {
			out = slices.DeleteFunc(out, func(o mark) bool { return o.op == opMark || o.op != opLibrary && m.op != opMark })
		}
		if !m.outdated(raw) {
			out = append(out, m)
		}
	}
	return out
}

// outdated reports a delete that waited, such as offline, while another device
// went on watching: what it would remove is newer than it. One read from the
// file may have gone up long ago, if the file couldn't be written since or is
// from a backup: any later change to the title, from here too, outdates it.
func (m mark) outdated(raw []byte) bool {
	if raw == nil || m.made.IsZero() {
		return false
	}
	it, err := parseItem(raw, m.t, m.made)
	if err == nil && m.old && m.clears() && unix(it.head.MTime) > m.made.Unix() {
		return true
	}
	if m.op != opWipe && m.op != opForget {
		return false
	}
	if err != nil || m.op == opForget && !m.isAll && !slices.Contains(m.ids, it.video()) {
		return false
	}
	if t, err := time.Parse(time.RFC3339, it.head.MTime); err == nil && seenAt(it.head.ID) == t.UnixMilli() {
		return false // as this device left it
	}
	t, err := time.Parse(time.RFC3339, deref(it.st.LastWatched))
	return err == nil && t.After(m.made)
}

// changedAfter reports a change from another device since m was made, for a
// mark that waited: one sent at once is the newest, whatever the clocks say.
func (it *item) changedAfter(m mark) bool {
	t, err := time.Parse(time.RFC3339, it.head.MTime)
	return err == nil && m.waited() && t.After(m.made) && seenAt(it.head.ID) != t.UnixMilli()
}

// playedAfter is changedAfter for the title being played, or m sent already.
func (it *item) playedAfter(m mark) bool {
	t, err := time.Parse(time.RFC3339, deref(it.st.LastWatched))
	return err == nil && m.waited() && t.UnixMilli() >= m.made.UnixMilli() && !t.After(now())
}

func (m mark) waited() bool { return !m.made.IsZero() && now().Sub(m.made) > time.Minute }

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
	if m.exact && m.takes() && !m.isAll && len(m.t.Videos) > 0 && !slices.Contains(m.ids, it.video()) &&
		!slices.ContainsFunc(m.ids, func(id string) bool { return it.ticked(m.t, id) }) {
		return nil, nil // another copy of the title, without any of it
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
		it.close()
		return it.encode(at)
	case m.op == opForget:
		it.setBits(m.t, m.ids, false)
		if slices.Contains(m.ids, it.video()) {
			s.TimeOffset, s.TimeWatched, s.FlaggedWatched = 0, 0, 0
			it.close()
		}
		return it.encode(at)
	case m.op == opPlace:
		// Watched, deleted or played on elsewhere since: that is newer.
		video := m.ids[0]
		done := s.TimesWatched > 0
		if m.t.Type != "movie" {
			done = it.ticked(m.t, video)
		}
		gone := s.TimeOffset == 0 && s.TimesWatched == 0 && noTicks(deref(s.Watched)) && it.video() != ""
		if it.playedAfter(m) || (done || gone) && it.changedAfter(m) {
			return nil, nil
		}
		it.resume(video, m.pos, m.dur)
		if old, err := time.Parse(time.RFC3339, deref(s.LastWatched)); err != nil || m.made.After(old) {
			s.LastWatched = str(stamp(m.made))
		}
		return it.encode(m.made)
	case m.isAll:
		if m.on {
			s.TimesWatched++
			if !it.playedAfter(m) {
				w := at
				if m.waited() {
					w = m.made
				}
				s.LastWatched = str(stamp(w))
				s.TimeOffset = 0
			}
		} else {
			// Core keeps flaggedWatched, but other apps read it as watched. With
			// the time played left in, core would tick it at the next play.
			s.TimesWatched, s.FlaggedWatched, s.TimeWatched = 0, 0, 0
		}
		return it.encode(at)
	case m.on && m.t.Type != "movie" && m.t.Type != "series":
		// A library's file: there are no ticks for those, only the last one played.
		made := m.made
		if made.IsZero() || made.After(at) {
			made = at
		}
		if old, err := time.Parse(time.RFC3339, deref(s.LastWatched)); err == nil && old.After(made) || len(m.ids) == 0 {
			return nil, nil
		}
		if id := m.ids[len(m.ids)-1]; it.video() != id {
			it.moveTo(id)
		}
		s.TimeOffset, s.FlaggedWatched = 0, 1
		s.LastWatched = str(stamp(made))
		it.head.Temp = it.head.Temp || it.head.Removed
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
		if cur := it.video(); s.TimeOffset > 1 && it.playedAfter(m) {
			// Being watched since on another device: that place is newer.
		} else if slices.Contains(m.ids, cur) {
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
