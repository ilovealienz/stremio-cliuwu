package store

import (
	"cmp"
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"stremio-cliuwu/internal/stremio"
)

// History is held in memory and flushed on a timer.
//
// The old shape was a flat array of fully-populated entries, rewritten whole
// on every position update — once a second during playback — and re-parsed by
// every reader. Marking a 300-episode season watched wrote 300 records that
// each repeated the show's name, id, type, source and year plus the next-up
// fields, to express one bit per episode, and then evicted the rest of the
// history under the entry cap.
//
// Now a show is stored once and an episode carries only what differs from the
// default: 19 bytes for a watched one. Reads never touch disk, and writes are
// debounced, turning ~1300 KB/s into about 6 KB every fifteen seconds.

const (
	flushDelay    = 15 * time.Second
	defaultRecent = 300 // fallback when the setting is unreadable
	historyVer    = 2
)

// recentLimit is how many entries the history screen keeps. Watched state is
// unbounded and lives separately — this only caps the list you browse.
func recentLimit() int {
	if m := CfgNow().HistoryMax; m > 0 {
		return m
	}
	return defaultRecent
}

// ── On-disk shape ─────────────────────────────────────────────────────────────

// epState is one episode. Short keys and omitempty throughout: this is the
// part that repeats thousands of times.
type epState struct {
	W bool    `json:"w,omitempty"` // watched
	P float64 `json:"p,omitempty"` // position, seconds
	D float64 `json:"d,omitempty"` // duration, seconds
	T int64   `json:"t,omitempty"` // last touched, unix seconds
	K int64   `json:"k,omitempty"` // when it was watched, if touched since
	O bool    `json:"o,omitempty"` // ticked, or played if not watched, signed out of its title's account, and not sent since
	N bool    `json:"n,omitempty"` // numbered as its kitsu part, whose show hadn't loaded: see Whole

	next int64 // T, if that is only from being next to watch on the account
}

// tickedAt is when it was watched.
func (e *epState) tickedAt() int64 { return cmp.Or(e.K, e.T) }

// touch notes it as opened or played at now, which may be again.
func (e *epState) touch(now int64) {
	if e.W {
		e.K = e.tickedAt()
	}
	e.T = now
}

// showState holds a title's details once, with its episodes beneath.
type showState struct {
	Name   string `json:"name"`
	Type   string `json:"type,omitempty"`
	Source string `json:"source,omitempty"`
	Year   string `json:"year,omitempty"`
	SeenAt int64  `json:"seen_at,omitempty"`

	// The addon that served a library entry. Kept on the show rather than
	// on a recent row, because recent rows age out and the entry is still
	// openable from the grouped view long afterwards.
	Base string `json:"base,omitempty"`

	// Keyed "season:episode". Movies use "0:0".
	Eps map[string]*epState `json:"eps,omitempty"`

	// The Stremio account's watched episodes, kept as it sent them until
	// the episode list is loaded to read them, and when it sent them.
	RemoteBits string `json:"rb,omitempty"`
	RemoteKey  string `json:"rk,omitempty"` // the item it is from, if it doesn't say
	RemoteAt   int64  `json:"ra,omitempty"`

	// Fields of other account items, as an anime the account has under its
	// imdb and its kitsu ids.
	More []remoteField `json:"rm,omitempty"`

	// The account it was synced with, for keeping accounts apart on a
	// shared device. "" for one watched while signed out.
	Acc string `json:"acc,omitempty"`

	// When it was first changed here signed out of Acc, 0 if it wasn't.
	Out int64 `json:"out,omitempty"`

	// Other account items taken into this title, such as an anime's imdb
	// twin, for deleting it everywhere.
	Also []string `json:"also,omitempty"`
}

type remoteField struct {
	F  string `json:"f"`
	At int64  `json:"a"`
	K  string `json:"k,omitempty"` // see RemoteKey
}

// recentEntry is one line of the history screen.
//
// Deliberately separate from watched state: bulk-marking a season writes
// hundreds of episode states but nothing here, because marking isn't
// watching, and it used to flush the entire history list off the end.
type recentEntry struct {
	ShowID  string `json:"id"`
	Season  int    `json:"s,omitempty"`
	Episode int    `json:"e,omitempty"`
	VideoID string `json:"v,omitempty"`
	EpTitle string `json:"t,omitempty"`
	Total   int    `json:"n,omitempty"` // episodes in that season
	At      int64  `json:"at"`
	Ticked  bool   `json:"k,omitempty"` // only here because it was ticked, never opened
	Left    bool   `json:"l,omitempty"` // of a show taken out of the Library: no place to go on from
	Off     bool   `json:"x,omitempty"` // the show's or film's place was taken away on the account since

	// What follows this episode, recorded at play time.
	//
	// EpQueue has the real video list at that moment, including the next
	// season, so this is exact. Working it out later from Episode+1 can't
	// know a season has five episodes and can't roll over — which is how a
	// finished season came to offer S28E06. An empty NextVideoID means there
	// genuinely is nothing after this one.
	NextVideoID string `json:"nv,omitempty"`
	NextSeason  int    `json:"ns,omitempty"`
	NextEpisode int    `json:"ne,omitempty"`
	NextTitle   string `json:"nt,omitempty"`
	NextRelease string `json:"nr,omitempty"`
}

type historyFile struct {
	Version int                   `json:"version"`
	Shows   map[string]*showState `json:"shows"`
	Recent  []recentEntry         `json:"recent"`

	// When titles ("id") and episodes ("id s:e") were deleted, and when it
	// was all cleared, so a pull doesn't bring back what is older. These are
	// the ones made signed out; By has each account's own.
	Gone    map[string]int64   `json:"gone,omitempty"`
	Cleared int64              `json:"cleared,omitempty"`
	By      map[string]deletes `json:"by,omitempty"`

	Since map[string]int64 `json:"since,omitempty"` // when each account was first synced here

	// The account was pulled into this file. A version from before accounts
	// drops this on saving, along with ticks not read yet. Renamed once, as
	// titles pulled before next-up rows were saved without one.
	Synced bool `json:"synced2,omitempty"`

	Stamp int64 `json:"stamp,omitempty"` // see Stamp

	// showState.Also for favourites with no history under their own id, such
	// as after clearing it: the account can have one under another id.
	FavAlso map[string][]string `json:"fav_also,omitempty"`
}

// ── In-memory store ───────────────────────────────────────────────────────────

// epRef locates an episode's state without a second lookup.
type epRef struct {
	showID string
	key    string
}

type historyStore struct {
	mu      sync.Mutex
	writeMu sync.Mutex // so the exit flush waits for a timed one mid-write
	data    historyFile

	byVideo map[string]epRef
	orders  map[string]bool   // see NoteOrder
	same    map[string]string // see NoteSame
	loaded  bool
	dirty   bool
	pending bool // a flush is already scheduled
}

var hist = &historyStore{}

func epKey(season, episode int) string {
	return strconv.Itoa(season) + ":" + strconv.Itoa(episode)
}

func parseEpKey(k string) (season, episode int) {
	if i := strings.IndexByte(k, ':'); i > 0 {
		season, _ = strconv.Atoi(k[:i])
		episode, _ = strconv.Atoi(k[i+1:])
	}
	return
}

// load reads the file once. Callers hold the lock.
func (h *historyStore) load() {
	if h.loaded {
		return
	}
	h.loaded = true
	h.data = historyFile{Version: historyVer, Shows: map[string]*showState{}, Synced: true, Stamp: noFile}
	h.byVideo = map[string]epRef{}

	b, err := ReadFile(histFile())
	if err != nil {
		return
	}

	// One file, one format. Nothing here reads the old flat array — if that
	// ever needs moving across, a standalone script can do it once rather
	// than the app carrying a migration path forever.
	var f historyFile
	if json.Unmarshal(b, &f) != nil || f.Version < historyVer || f.Shows == nil {
		Quarantine(histFile())
		return
	}

	h.data = f
	if h.data.Shows == nil {
		h.data.Shows = map[string]*showState{}
	}
	if h.unclaimed() {
		h.claim(curOwner(), 0)
	}
	h.reindex()
}

// reindex rebuilds the videoID lookup after loading.
func (h *historyStore) reindex() {
	h.byVideo = map[string]epRef{}
	// A null show or episode only comes from a hand edit, but it would
	// crash every launch, so drop it.
	for id, sh := range h.data.Shows {
		if sh == nil {
			delete(h.data.Shows, id)
			continue
		}
		if sh.Eps == nil {
			sh.Eps = map[string]*epState{}
		}
		if sh.Type == "anime" { // from an older version; it's a series
			sh.Type = "series"
		}
		for k, st := range sh.Eps {
			if st == nil {
				delete(sh.Eps, k)
			}
		}
	}
	for _, r := range h.data.Recent {
		if r.VideoID != "" {
			h.byVideo[r.VideoID] = epRef{showID: r.ShowID, key: epKey(r.Season, r.Episode)}
		}
	}
}

func (h *historyStore) show(id string, m stremio.Meta) *showState {
	sh, ok := h.data.Shows[id]
	if !ok {
		sh = &showState{Eps: map[string]*epState{}, Acc: curOwner()}
		h.data.Shows[id] = sh
		if h.orders[id] {
			sh.Also = []string{id}
		} else {
			sh.Also = h.data.FavAlso[id]
		}
		delete(h.data.FavAlso, id)
	}
	sh.changed()
	if sh.Eps == nil {
		sh.Eps = map[string]*epState{}
	}
	if m.Name != "" {
		sh.Name = m.Name
	}
	if m.Type != "" {
		sh.Type = m.Type
	}
	if m.Source != "" {
		sh.Source = m.Source
	}
	if m.Year != "" {
		sh.Year = m.Year
	}
	if m.Base != "" {
		sh.Base = m.Base
	}
	return sh
}

// changed notes who a title is changed by. It reports a change made signed
// out of the account the title is from.
func (sh *showState) changed() (out bool) {
	switch o := curOwner(); {
	case sh.Acc == "" || sh.Acc == mixed || sh.Acc == o:
		return false
	case o != "":
		sh.Acc, sh.Out = mixed, 0
		return false
	}
	if sh.Out == 0 {
		sh.Out = time.Now().Unix()
	}
	return true
}

func (h *historyStore) ep(showID, key string) *epState {
	if sh, ok := h.data.Shows[showID]; ok {
		return sh.Eps[key]
	}
	return nil
}

func (h *historyStore) trimRecent() {
	if n := recentLimit(); len(h.data.Recent) > n {
		clear(h.data.Recent[n:])
		h.data.Recent = h.data.Recent[:n]
	}
}

// touch marks the store dirty and schedules a flush, if one isn't already due.
func (h *historyStore) touch() {
	h.dirty = true
	InvalidateInProgress()

	if h.pending {
		return
	}
	h.pending = true
	go func() {
		time.Sleep(flushDelay)
		hist.Flush()
	}()
}

// Flush writes the store out if anything changed.
func (h *historyStore) Flush() error {
	h.writeMu.Lock()
	defer h.writeMu.Unlock()
	h.mu.Lock()
	h.pending = false
	if !h.dirty || !h.loaded {
		h.mu.Unlock()
		return nil
	}
	h.dirty = false
	h.data.Version = historyVer
	b, err := json.Marshal(h.data)
	h.mu.Unlock()

	if err == nil {
		err = WriteAtomic(histFile(), b, 0600)
	}
	if err != nil {
		h.mu.Lock()
		h.dirty = true // still unsaved, so the next flush tries again
		h.mu.Unlock()
	}
	return err
}

// WarmHistory parses the file off the critical path. Without it the first
// read happens while the first frame is being drawn, which is the one moment
// it's visible.
func WarmHistory() {
	go func() {
		hist.mu.Lock()
		defer hist.mu.Unlock()
		hist.load()
	}()
}

// FlushHistory is called on the way out so the last few seconds aren't lost.
func FlushHistory() error { return hist.Flush() }

// ── In-progress cache ─────────────────────────────────────────────────────────

var (
	inProgressCache *ContinueItem
	inProgressValid atomic.Bool // cleared from the UI without hist.mu
)

func InvalidateInProgress() { inProgressValid.Store(false) }

// ── Episode state ─────────────────────────────────────────────────────────────

// EpState is one episode's recorded state.
type EpState struct {
	Position float64
	Duration float64
	Watched  bool
}

// EpisodeStates returns every recorded episode for a show — a map lookup now,
// where it used to be a file read and a linear scan.
func EpisodeStates(showID string) map[[2]int]EpState {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()

	out := map[[2]int]EpState{}
	sh, ok := hist.data.Shows[hist.alias(showID)]
	if !ok {
		return out
	}
	for k, e := range sh.Eps {
		season, episode := parseEpKey(k)
		if season < 0 || season == 0 && episode <= 0 { // season 0 is specials; 0:0 is a film
			continue
		}
		out[[2]int{season, episode}] = EpState{Position: e.P, Duration: e.D, Watched: e.W}
	}
	return out
}

func GetPosition(videoID string) (pos, duration float64, watched bool) {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()

	if ref, ok := hist.byVideo[videoID]; ok {
		if e := hist.ep(ref.showID, ref.key); e != nil {
			return e.P, e.D, e.W
		}
	}
	return 0, 0, false
}

func GetPositionByEpisode(showID string, season, episode int) (pos, duration float64, watched bool) {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()

	if e := hist.ep(hist.alias(showID), epKey(season, episode)); e != nil {
		return e.P, e.D, e.W
	}
	return 0, 0, false
}

// ── Mutations ─────────────────────────────────────────────────────────────────

// AddHistory records that something was opened. maxEntries is kept in the
// signature for callers; the recent list has its own bound.
func AddHistory(e HistoryEntry, maxEntries int) {
	hist.mu.Lock()
	hist.load()
	if id := hist.alias(e.ID); id != e.ID {
		// Opened by its imdb id, but kept here as the anime it plays as.
		e.ID, e.Source, e.Base = id, "", ""
	}
	if tt := hist.fold(e.ID, e.VideoID); tt != "" {
		defer renameFav(tt, e.ID) // after the unlock below
	}
	defer hist.mu.Unlock()

	sh := hist.show(e.ID, stremio.Meta{Name: e.Name, Type: e.Type, Source: e.Source, Year: e.Year, Base: e.Base})
	now := time.Now().Unix()
	sh.SeenAt = now

	key := epKey(e.Season, e.Episode)
	if sh.Eps[key] == nil {
		sh.Eps[key] = &epState{N: e.Part}
	}
	sh.Eps[key].touch(now)
	if e := sh.Eps[key]; sh.changed() && !e.W {
		e.O = true
	}

	if e.VideoID != "" {
		hist.byVideo[e.VideoID] = epRef{showID: e.ID, key: key}
	}

	hist.pushRecent(e, now)
	hist.touch()
}

// pushRecent moves an entry to the front of the recent list, dropping any
// earlier row for the same episode. Callers hold the lock.
func (h *historyStore) pushRecent(e HistoryEntry, now int64) {
	out := h.data.Recent[:0]
	for _, r := range h.data.Recent {
		if r.ShowID == e.ID && r.Season == e.Season && r.Episode == e.Episode {
			continue
		}
		out = append(out, r)
	}

	// No clear needed here: the append below builds a new slice, so the old
	// backing array goes unreachable whole.
	h.data.Recent = append([]recentEntry{{
		ShowID: e.ID, Season: e.Season, Episode: e.Episode,
		VideoID: e.VideoID, EpTitle: e.EpTitle, Total: e.EpisodeTotal, At: now,
		NextVideoID: e.NextVideoID, NextSeason: e.NextSeason,
		NextEpisode: e.NextEpisode, NextTitle: e.NextTitle,
		NextRelease: e.NextReleased,
	}}, out...)

	h.trimRecent()
}

// pushTicked is pushRecent for an episode ticked by hand.
func (h *historyStore) pushTicked(e HistoryEntry, now int64) {
	opened := slices.ContainsFunc(h.data.Recent, func(r recentEntry) bool {
		return r.ShowID == e.ID && r.Season == e.Season && r.Episode == e.Episode && !r.Ticked
	})
	h.pushRecent(e, now)
	h.data.Recent[0].Ticked = !opened
}

// dropUnticked removes the rows ticks put in the list, once they're unticked.
// Left there, continue watching offers an episode that was never opened.
func (h *historyStore) dropUnticked(sh *showState, id string) {
	h.data.Recent = slices.DeleteFunc(h.data.Recent, func(r recentEntry) bool {
		if r.ShowID != id || !r.Ticked {
			return false
		}
		st := sh.Eps[epKey(r.Season, r.Episode)]
		return st == nil || !st.W
	})
}

// UpdatePosition records playback progress. Called about once a second, so it
// only mutates memory — the write is on a timer.
func UpdatePosition(videoID string, pos, duration float64) {
	if videoID == "" || duration <= 0 {
		return
	}

	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()

	ref, ok := hist.byVideo[videoID]
	if !ok {
		return
	}
	e := hist.ep(ref.showID, ref.key)
	if e == nil {
		return
	}
	if e.P == pos && e.D == duration && (e.W || !IsWatchedAt(pos, duration)) {
		return // paused: not newer than what another device did meanwhile
	}

	e.touch(time.Now().Unix())
	e.P, e.D = pos, duration
	done := IsWatchedAt(pos, duration)
	if done {
		e.W, e.K = true, 0
	}
	if out := hist.data.Shows[ref.showID].changed(); done || !e.W { // else its tick is as it was
		e.O = out
	}
	hist.touch()
}

// SetWatchedByEpisode marks an episode watched or unwatched, creating the
// record if there isn't one.
func SetWatchedByEpisode(e HistoryEntry, watched bool) {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	if id := hist.alias(e.ID); id != e.ID {
		e.ID, e.Source, e.Base = id, "", ""
	}

	sh := hist.show(e.ID, stremio.Meta{Name: e.Name, Type: e.Type, Source: e.Source, Year: e.Year, Base: e.Base})
	key := epKey(e.Season, e.Episode)

	st := sh.Eps[key]
	if st == nil {
		if !watched {
			return // nothing recorded, nothing to unmark
		}
		st = &epState{N: e.Part}
		sh.Eps[key] = st
	}

	now := time.Now().Unix()
	st.W, st.K, st.O = watched, 0, watched && sh.changed()
	st.T = now
	if watched {
		st.P = st.D
	} else {
		st.P = 0
	}
	if e.VideoID != "" {
		hist.byVideo[e.VideoID] = epRef{showID: e.ID, key: key}
	}

	// Marking one episode is a deliberate act about that episode, so it
	// belongs in history the same as watching it would. Bulk marking is the
	// case that mustn't flood the list — see SetSeasonWatched.
	if watched {
		sh.SeenAt = now
		hist.pushTicked(e, now)
	} else {
		hist.dropUnticked(sh, e.ID)
	}
	hist.touch()
}

func ToggleWatchedByEpisode(e HistoryEntry) bool {
	_, _, watched := GetPositionByEpisode(e.ID, e.Season, e.Episode)
	SetWatchedByEpisode(e, !watched)
	return !watched
}

// SetSeasonWatched applies a state to a whole season in one pass. Episodes
// that haven't aired aren't marked watched.
//
// This is what the old format handled worst: 300 episodes meant 300 full
// records and 300 lines of history. Now it's 300 × 19 bytes of state and no
// recent entries at all.
//
// all is every episode of the show, to record what follows the season.
func SetSeasonWatched(show stremio.Meta, season int, eps, all []stremio.Video, watched bool) {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()

	if id := hist.alias(show.ID); id != show.ID {
		show = stremio.Meta{ID: id}
	}
	sh := hist.show(show.ID, show)
	now := time.Now().Unix()

	total := len(eps)
	if watched {
		eps = stremio.Aired(eps)
	}
	for _, v := range eps {
		key := epKey(season, v.Episode)
		st := sh.Eps[key]
		if st == nil {
			if !watched {
				continue
			}
			st = &epState{N: v.Part}
			sh.Eps[key] = st
		}

		st.W, st.K, st.O = watched, 0, watched && sh.changed()
		st.T = now
		if watched {
			st.P = st.D
		} else {
			st.P = 0
		}
		if v.ID != "" {
			hist.byVideo[v.ID] = epRef{showID: show.ID, key: key}
		}
	}

	// One row for the season, not one per episode: marking twelve episodes
	// shouldn't push eleven other shows off the history screen. The last
	// episode stands for the lot.
	if watched && len(eps) > 0 {
		last := eps[len(eps)-1]
		for _, v := range eps {
			if v.Episode > last.Episode {
				last = v
			}
		}
		e := HistoryEntry{
			Name: show.Name, ID: show.ID, Type: show.Type,
			Source: show.Source, Year: show.Year,
			Season: season, Episode: last.Episode, VideoID: last.ID,
			EpTitle: last.Title, EpisodeTotal: total,
		}
		if n, ok := sh.unwatchedAfter(season, last.Episode, all); ok {
			e.NextVideoID, e.NextSeason, e.NextEpisode = n.ID, n.Season, n.Episode
			e.NextTitle, e.NextReleased = n.Title, n.Released
		}
		sh.SeenAt = now
		hist.pushTicked(e, now)
	}
	if !watched {
		hist.dropUnticked(sh, show.ID)
	}
	hist.touch()
}

// unwatchedAfter is the first episode in all after the given one that isn't
// watched. The last special isn't followed by season 1.
func (sh *showState) unwatchedAfter(season, episode int, all []stremio.Video) (stremio.Video, bool) {
	var first stremio.Video
	found := false
	for _, v := range all {
		if v.Season < season || v.Season == season && v.Episode <= episode || season == 0 && v.Season > 0 {
			continue
		}
		if st := sh.Eps[epKey(v.Season, v.Episode)]; st != nil && st.W {
			continue
		}
		if !found || v.Season < first.Season || v.Season == first.Season && v.Episode < first.Episode {
			first, found = v, true
		}
	}
	return first, found
}

// ── History screen ────────────────────────────────────────────────────────────

// LoadHistory renders the recent list as the flat entries the UI expects.
func LoadHistory() HistoryList {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	return hist.recentEntries()
}

// recentEntries is the unlocked form, so callers already holding the lock
// don't have to drop it and retake it — a pattern that works until someone
// edits it and then deadlocks.
func (h *historyStore) recentEntries() HistoryList {
	out := HistoryList{Items: make([]HistoryEntry, 0, len(h.data.Recent))}
	for _, r := range h.data.Recent {
		sh := h.data.Shows[r.ShowID]
		if sh == nil {
			continue
		}
		e := HistoryEntry{
			Name: sh.Name, ID: r.ShowID, Type: sh.Type, Source: sh.Source, Year: sh.Year,
			Season: r.Season, Episode: r.Episode, VideoID: r.VideoID, EpTitle: r.EpTitle,
			Base:         sh.Base,
			Off:          r.Off,
			Left:         r.Left,
			EpisodeTotal: r.Total, WatchedAt: time.Unix(r.At, 0),
			NextVideoID: r.NextVideoID, NextSeason: r.NextSeason,
			NextEpisode: r.NextEpisode, NextTitle: r.NextTitle,
			NextReleased: r.NextRelease,
		}
		if st := sh.Eps[epKey(r.Season, r.Episode)]; st != nil {
			e.Position, e.Duration, e.Watched = st.P, st.D, st.W
		}
		out.Items = append(out.Items, e)
	}
	return out
}

// ShowSummary is one title in history, however many of its episodes you've
// watched.
type ShowSummary struct {
	ID       string
	Name     string
	Type     string
	Source   string
	Year     string
	Base     string
	Episodes int   // watched or part-watched
	SeenAt   int64 // most recent activity
	Ticked   bool  // ticks from the account, read once the show is opened
}

// HistoryShows groups history by title, most recently watched first.
//
// The episode list answers "what did I watch", which is the right view most
// of the time. It's the wrong one for clearing out a show you've finished —
// that means deleting thirty rows one at a time.
func HistoryShows() []ShowSummary {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()

	out := make([]ShowSummary, 0, len(hist.data.Shows))
	for id, sh := range hist.data.Shows {
		n := 0
		for _, e := range sh.Eps {
			if e.W || e.P > 0 {
				n++
			}
		}
		ticked := n == 0 && sh.RemoteBits != ""
		if n == 0 && !ticked && (sh.Type != "other" || !hist.showInRecent(id)) {
			continue
		}
		out = append(out, ShowSummary{
			ID: id, Name: sh.Name, Type: sh.Type, Source: sh.Source,
			Year: sh.Year, Base: sh.Base, Episodes: n, SeenAt: sh.SeenAt, Ticked: ticked,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].SeenAt != out[j].SeenAt {
			return out[i].SeenAt > out[j].SeenAt
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ClearShow removes a title and everything under it.
func ClearShow(id string) {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()

	hist.keepAlso(id)
	delete(hist.data.Shows, id)
	hist.gone(id, time.Now().Unix())

	kept := hist.data.Recent[:0]
	for _, r := range hist.data.Recent {
		if r.ShowID != id {
			kept = append(kept, r)
		}
	}
	clear(hist.data.Recent[len(kept):]) // drop the tail's strings
	hist.data.Recent = kept

	hist.reindex()
	hist.touch()
}

// showInRecent reports whether any history row still refers to a show.
func (h *historyStore) showInRecent(id string) bool {
	for _, r := range h.data.Recent {
		if r.ShowID == id {
			return true
		}
	}
	return false
}

// keepAlso remembers the account's other ids of title id, about to be cleared
// ("" for every title), if it is a favourite. Callers hold the lock.
func (h *historyStore) keepAlso(id string) {
	kept := map[string][]string{}
	for _, f := range LoadFavs().Items {
		if f.Season != 0 {
			continue
		}
		also := h.data.FavAlso[f.ID]
		if sh := h.data.Shows[f.ID]; sh != nil && (id == "" || id == f.ID) && !h.isOrder(f.ID) {
			also = sh.Also
		}
		if len(also) > 0 {
			kept[f.ID] = also
		}
	}
	h.data.FavAlso = kept
}

// ClearHistoryEntry forgets one episode: the history row, the watched flag
// and the resume point.
//
// Removing only the row left the episode still ticked in the season list and
// still holding its position, so "delete from history" deleted the evidence
// and kept the effect.
//
// Matched by identity, not position: LoadHistory skips rows whose show is
// missing, so its indexes can drift from the stored list.
func ClearHistoryEntry(e HistoryEntry) {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()

	idx := slices.IndexFunc(hist.data.Recent, func(r recentEntry) bool {
		return r.ShowID == e.ID && r.Season == e.Season && r.Episode == e.Episode
	})
	if idx < 0 {
		return
	}

	r := hist.data.Recent[idx]
	hist.data.Recent = append(hist.data.Recent[:idx], hist.data.Recent[idx+1:]...)
	hist.gone(r.ShowID+" "+epKey(r.Season, r.Episode), time.Now().Unix())

	if sh, ok := hist.data.Shows[r.ShowID]; ok {
		delete(sh.Eps, epKey(r.Season, r.Episode))

		// The show record goes only when nothing needs it: no episode state,
		// no ticks from the account still to read, and no other history row
		// pointing at it.
		//
		// recentEntries drops any row whose show is missing, without
		// complaint — so removing the show one row too early would take
		// unrelated rows down with it and look like they were never there.
		if len(sh.Eps) == 0 && sh.RemoteBits == "" && !hist.showInRecent(r.ShowID) {
			hist.keepAlso(r.ShowID)
			delete(hist.data.Shows, r.ShowID)
		}
	}
	if r.VideoID != "" {
		delete(hist.byVideo, r.VideoID)
	}

	hist.touch()
}

// ClearAllHistory drops everything, watched state included.
func ClearAllHistory() {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()

	hist.keepAlso("")
	old, now := hist.data, time.Now().Unix()
	hist.data = historyFile{Version: historyVer, Shows: map[string]*showState{}, Stamp: old.Stamp,
		Cleared: old.Cleared, Gone: old.Gone, By: old.By, Since: old.Since, FavAlso: old.FavAlso}
	if o := curOwner(); o != "" {
		hist.data.setBy(o, deletes{Cleared: now})
	} else {
		hist.data.Cleared, hist.data.Gone = now, nil
	}
	hist.byVideo = map[string]epRef{}
	hist.touch()
}

// goneFor is how long a delete is remembered: Stremio stops syncing removed
// items after a year too.
const goneFor = 365 * 24 * 3600

// deletes is what was deleted here while signed in to one account.
type deletes struct {
	Gone    map[string]int64 `json:"gone,omitempty"`
	Cleared int64            `json:"cleared,omitempty"`
}

func (f *historyFile) setBy(acc string, d deletes) {
	if f.By == nil {
		f.By = map[string]deletes{}
	}
	f.By[acc] = d
}

func (h *historyStore) gone(key string, at int64) {
	o := curOwner()
	m := h.data.Gone
	if o != "" {
		m = h.data.By[o].Gone
	}
	if m == nil {
		m = map[string]int64{}
	}
	for k, t := range m {
		if at-t > goneFor {
			delete(m, k)
		}
	}
	m[key] = at
	if o != "" {
		h.data.setBy(o, deletes{m, h.data.By[o].Cleared})
	} else {
		h.data.Gone = m
	}
}

// deleted reports whether key was deleted here at or after at, by the account
// signed in, or signed out once that account had been synced here. Another
// account's deletes, and those from before any, don't hide what this one has.
func (h *historyStore) deleted(key string, at int64) bool {
	if at <= 0 {
		return true
	}
	o := curOwner()
	if d := h.data.By[o]; at <= d.Cleared || at <= d.Gone[key] {
		return true
	}
	out := max(h.data.Cleared, h.data.Gone[key])
	return at <= out && h.syncedBy(o, out)
}

// syncedBy reports whether an account had been synced here at a time.
func (h *historyStore) syncedBy(acc string, at int64) bool {
	since, ok := h.data.Since[acc]
	return acc == "" || ok && at >= since || h.unclaimed()
}

// unclaimed is a history synced before it was noted by whom.
func (h *historyStore) unclaimed() bool {
	return len(h.data.Since) == 0 && (h.data.Stamp > 0 || h.data.Stamp == 0 && h.data.Synced)
}

// claim notes that acc is synced here from at on.
func (h *historyStore) claim(acc string, at int64) {
	if _, ok := h.data.Since[acc]; ok || acc == "" {
		return
	}
	if h.unclaimed() {
		at = 0
	}
	if h.data.Since == nil {
		h.data.Since = map[string]int64{}
	}
	h.data.Since[acc] = at
	h.touch()
}

// ── Continue watching ─────────────────────────────────────────────────────────

// ContinueItem is what the main menu offers you next.
type ContinueItem struct {
	Entry    HistoryEntry
	Position float64
	Duration float64

	NextUp    bool
	Airing    string // release date, when the next episode isn't out yet
	LastLabel string
	Index     int
	Total     int
}

func inProgress(e HistoryEntry) bool {
	if e.Watched {
		return false
	}
	return HasResumePoint(e.Position, e.Duration)
}

// ContinueTarget decides what "continue watching" should offer: resume the
// most recent thing if it isn't finished, otherwise the episode after it,
// otherwise the same for the titles before it.
func ContinueTarget() *ContinueItem {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()

	// Not kept while waiting for an episode: it can air with nothing else changing.
	if inProgressValid.Load() && (inProgressCache == nil || inProgressCache.Airing == "") {
		return inProgressCache
	}
	items := hist.recentEntries().Items

	inProgressCache = nil
	inProgressValid.Store(true)
	items = slices.DeleteFunc(items, func(e HistoryEntry) bool { return e.Left })
	off := map[string]bool{} // by the latest row
	for _, e := range items {
		if _, seen := off[e.ID]; !seen {
			off[e.ID] = e.Off
		}
	}
	items = slices.DeleteFunc(items, func(e HistoryEntry) bool { return off[e.ID] })
	if len(items) == 0 {
		return nil
	}

	resume := func(e HistoryEntry) *ContinueItem {
		return &ContinueItem{
			Entry: e, Position: e.Position, Duration: e.Duration,
			Index: e.Episode, Total: e.EpisodeTotal,
		}
	}

	top := items[0]
	if !top.Watched {
		inProgressCache = resume(top)
		return inProgressCache
	}

	// The next episode is whatever was recorded when this one played, not
	// Episode+1. An empty pointer means the queue had nothing after it — end
	// of the series, or a season we've no list for — so there's nothing to
	// offer rather than an episode that doesn't exist.
	if top.Type == "series" && top.NextVideoID != "" {
		if sh := hist.data.Shows[top.ID]; sh != nil {
			if item, ok := nextUpItem(top, sh, items); ok {
				inProgressCache = &item
				return inProgressCache
			}
		}
	}

	// Then the latest other title there's something left of, by its last row.
	// An episode that isn't out yet waits for the rest.
	var waiting *ContinueItem
	seen := map[string]bool{top.ID: !lastSpecial(top)}
	for _, e := range items {
		sh := hist.data.Shows[e.ID]
		if seen[e.ID] || sh == nil || lastSpecial(e) {
			continue
		}
		seen[e.ID] = true
		if inProgress(e) || e.Type == "series" && !e.Watched {
			inProgressCache = resume(e)
			return inProgressCache
		}
		if e.Type != "series" || e.NextVideoID == "" {
			continue
		}
		item, ok := nextUpItem(e, sh, items)
		if ok && item.Airing == "" {
			inProgressCache = &item
			return inProgressCache
		}
		if ok && waiting == nil {
			waiting = &item
		}
	}

	for i := range items {
		if inProgress(items[i]) {
			inProgressCache = resume(items[i])
			return inProgressCache
		}
	}
	inProgressCache = waiting
	return waiting
}

// lastSpecial reports a finished special with none after it. The show goes on
// from the row before it.
func lastSpecial(e HistoryEntry) bool {
	return e.Type == "series" && e.Season == 0 && e.Episode > 0 && e.Watched && e.NextVideoID == ""
}

// unticked has e lead to the first episode it passed over as watched that
// isn't any more.
func (sh *showState) unticked(e *HistoryEntry) {
	for k, st := range sh.Eps {
		s, ep := parseEpKey(k)
		if st.W || s < e.Season || s == e.Season && ep <= e.Episode || s > e.NextSeason || s == e.NextSeason && ep >= e.NextEpisode {
			continue
		}
		e.NextSeason, e.NextEpisode = s, ep
		e.NextVideoID, e.NextTitle, e.NextReleased = "", "", ""
	}
}

// nextUpItem is the episode recorded as following e. One watched already is
// passed over for what follows it, as its own row in items says, or the
// episodes after it. One you've started is offered as a resume.
func nextUpItem(e HistoryEntry, sh *showState, items []HistoryEntry) (ContinueItem, bool) {
	last := stremio.FmtEp(e.Season, e.Episode, e.VideoID)
	sh.unticked(&e)
	next := sh.Eps[epKey(e.NextSeason, e.NextEpisode)]
	if next != nil && next.W {
		rows := map[string]HistoryEntry{}
		for _, r := range items {
			if r.ID == e.ID && r.NextVideoID != "" {
				rows[epKey(r.Season, r.Episode)] = r
			}
		}
		for next != nil && next.W {
			key := epKey(e.NextSeason, e.NextEpisode)
			row, ok := rows[key]
			if !ok {
				// A season ticked whole only has a row for its last episode.
				after := sh.Eps[epKey(e.NextSeason, e.NextEpisode+1)]
				if after == nil {
					return ContinueItem{}, false
				}
				e.NextEpisode++
				e.NextVideoID, e.NextTitle, e.NextReleased = "", "", ""
				next = after
				continue
			}
			delete(rows, key) // once each, whatever the rows say
			sh.unticked(&row)
			e, next = row, sh.Eps[epKey(row.NextSeason, row.NextEpisode)]
		}
	}
	total := e.EpisodeTotal
	if e.NextSeason != e.Season {
		total = 0 // that was the season just finished
	}
	item := ContinueItem{
		Entry: HistoryEntry{
			Name: sh.Name, ID: e.ID, Type: sh.Type,
			Source: sh.Source, Year: sh.Year,
			Season: e.NextSeason, Episode: e.NextEpisode,
			VideoID: e.NextVideoID, EpTitle: e.NextTitle,
			EpisodeTotal: total,
		},
		NextUp:    true,
		LastLabel: last,
		Index:     e.NextEpisode,
		Total:     total,
	}
	if !stremio.VideoAired(stremio.Video{Released: e.NextReleased}) {
		item.Airing = e.NextReleased
	}
	if next != nil && next.P > 0 {
		item.NextUp = false
		item.Position, item.Duration = next.P, next.D
		item.Entry.Position, item.Entry.Duration = next.P, next.D
	}
	return item, true
}

// ContinueList returns the shows you're partway through, most recent first,
// one entry per show.
//
// ContinueTarget answers "what single thing next"; this answers "what am I in
// the middle of", which is a different question — you're usually three or four
// shows deep and the single most recent one isn't always the one you want.
func ContinueList(n int) []ContinueItem {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()

	items := hist.recentEntries().Items
	seen := map[string]bool{}
	out := make([]ContinueItem, 0, n)

	for _, e := range items {
		if len(out) >= n {
			break
		}
		if e.ID == "" || seen[e.ID] {
			continue // one row per show, at whatever the latest point is
		}
		if e.Left || lastSpecial(e) {
			continue
		}

		sh := hist.data.Shows[e.ID]
		if sh == nil {
			continue
		}

		switch {
		case e.Off:
			seen[e.ID] = true

		case !e.Watched:
			seen[e.ID] = true
			out = append(out, ContinueItem{
				Entry: e, Position: e.Position, Duration: e.Duration,
				Index: e.Episode, Total: e.EpisodeTotal,
			})

		case e.Type == "series" && e.NextVideoID != "":
			// Same stored pointer the menu uses. A finished series records no
			// next episode, so it simply drops out of the list.
			seen[e.ID] = true
			if item, ok := nextUpItem(e, sh, items); ok {
				out = append(out, item)
			}

		default:
			seen[e.ID] = true // finished film, nothing to continue
		}
	}
	return out
}

// RecentlyWatched returns the last few things you finished, newest first.
func RecentlyWatched(n int) []HistoryEntry {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()

	out := make([]HistoryEntry, 0, n)
	for _, e := range hist.recentEntries().Items {
		if !e.Watched {
			continue
		}
		out = append(out, e)
		if len(out) >= n {
			break
		}
	}
	return out
}

// Stats summarises everything watched. Walks the in-memory store, so it costs
// nothing to recompute.
type Stats struct {
	Episodes int
	Films    int
	Shows    int
	Hours    float64
}

func HistoryStats() Stats {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()

	var st Stats
	for _, sh := range hist.data.Shows {
		counted := false
		for k, e := range sh.Eps {
			if !e.W {
				continue
			}
			if season, episode := parseEpKey(k); season > 0 || episode > 0 {
				st.Episodes++
				counted = true
			} else {
				st.Films++
			}
			// Duration is only recorded for things actually played, so this
			// undercounts anything marked watched by hand rather than viewed.
			st.Hours += e.D / 3600
		}
		if counted {
			st.Shows++
		}
	}
	return st
}

// ── Rendering ─────────────────────────────────────────────────────────────────
