package store

import (
	"cmp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"stremio-cliuwu/internal/stremio"
)

// Remote is a title as the Stremio account has it, for ApplyRemote.
type Remote struct {
	ID, Name, Type, Source string
	Base                   string // the addon that has its details, if not a usual id
	At                     int64  // when the account last changed it, unix seconds
	LastWatched            int64
	Since                  int64 // when the account was last synced with, 0 for never

	VideoID         string
	Season, Episode int  // of VideoID, when its id says
	Known           bool // Season and Episode are set
	Pos, Dur        float64
	OldPos, OldDur  float64 // instead of Pos on a title taken out of the Library
	Watched, Played bool
	Next            bool   // VideoID is only next to watch: nothing of it played
	Start           bool   // VideoID is next to watch, whatever else was played
	Bits            string // the account's watched episodes, read later
	NoTicks         bool   // Bits has none watched
	Library         bool   // in the account's Library: a favourite
}

// past is t, or 0 for a time still to come: the clock was wrong then, and
// for the account it would stay the newest change forever.
func past(t int64) int64 {
	if t > time.Now().Unix()+120 {
		return 0
	}
	return t
}

// latest is when anything about a title last changed here.
func (sh *showState) latest() int64 {
	t := past(sh.SeenAt)
	for _, e := range sh.Eps {
		t = max(t, past(e.T))
	}
	return t
}

// ApplyRemote takes in titles from the account. A title changed here more
// recently, or deleted here since, is left as it is. It reports how many
// titles changed.
func ApplyRemote(items []Remote) int {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()

	n, bits := 0, false
	for _, it := range items {
		if it.Type != "movie" && it.Type != "series" && (it.Type != "other" || it.Base == "") || hist.deleted(it.ID, it.At) {
			continue
		}
		// Deleted here since it was last watched there: a Library change
		// doesn't bring a film back.
		if it.Type == "movie" && it.LastWatched > 0 &&
			(hist.deleted(it.ID, it.LastWatched) || hist.deleted(it.ID+" "+epKey(0, 0), it.LastWatched)) {
			continue
		}
		key := ""
		switch ref, seen := hist.byVideo[it.VideoID]; {
		case it.Type == "movie":
			key = epKey(0, 0)
		case seen && ref.showID == it.ID:
			// Played here before: its own numbers beat ones read off the id.
			key = ref.key
			it.Season, it.Episode = parseEpKey(key)
		case it.Known:
			key = epKey(it.Season, it.Episode)
		}
		old := hist.data.Shows[it.ID]
		if it.NoTicks {
			bits = old.dropBits(it.Bits) || bits
			it.Bits = ""
		}
		// A library played there gets a row, even with nothing to resume: it
		// opens to its list.
		row := it.Type == "other" && it.Played && !hist.showInRecent(it.ID)
		// Next up from an episode finished on another device. A Library change
		// doesn't bring back a deleted show, and a row here may lead to it already.
		next := it.Next && !hist.deleted(it.ID, it.LastWatched) && !slices.ContainsFunc(hist.data.Recent, func(r recentEntry) bool {
			return r.ShowID == it.ID && r.NextVideoID == it.VideoID
		})
		// Saved by a version without next-up rows.
		lost := next && !hist.showInRecent(it.ID)
		// Changed here since, unless it's news of an episode this has older
		// or not at all, as one part of an anime the account has as two.
		if old != nil && !row && !lost && old.latest() >= it.At && (key == "" || old.Eps[key] != nil && past(old.Eps[key].T) >= it.At ||
			it.Type == "movie") {
			if it.Type == "series" && it.Bits != "" {
				old.addBits(it.Bits, it.At) // ticks from there still add up
				bits = true
			}
			if e := old.Eps[key]; it.Type == "movie" && it.Watched && e != nil && !e.W && e.P > 0 {
				e.W, e.K = true, it.At // ticked there, then played here: unticking leaves no position
				bits = true
			}
			continue
		}
		if old == nil && !it.Played && !next && !it.Watched && it.Bits == "" {
			continue // only in the Library: nothing for history
		}
		if old == nil && it.Bits == "" && !row && key != "" && hist.deleted(it.ID+" "+key, it.At) {
			continue // all it has is an episode deleted here
		}
		m := stremio.Meta{Name: it.Name, Type: it.Type}
		if old == nil {
			m.Source, m.Base = it.Source, it.Base // a guess: keep the one from here
		}
		sh := hist.show(it.ID, m)
		sh.addBits(it.Bits, it.At)
		if key != "" && !hist.deleted(it.ID+" "+key, it.At) {
			e := sh.Eps[key]
			if e == nil {
				e = &epState{}
				sh.Eps[key] = e
			}
			e.W = e.W || it.Watched // the account never unticks here: it may just not know
			e.O = e.O && !it.Watched
			// Played here since both the last sync and the last play there: the
			// account changed for something else, such as its Library.
			// Only next to watch there: nothing says the place here is old.
			keep := it.Start && e.P > 0 && !e.W
			if !keep && (it.LastWatched == 0 && (it.Pos > 0 || e.P == 0) || past(e.T) <= it.Since || past(e.T) <= it.LastWatched) {
				if e.P > 0 && it.OldPos > 0 { // being watched here: that goes on
					it.Pos, it.Dur = it.OldPos, it.OldDur
				}
				e.P, e.D = it.Pos, max(it.Dur, e.D)
				e.T = it.At
			}
			if it.VideoID != "" {
				hist.byVideo[it.VideoID] = epRef{showID: it.ID, key: key}
			}
			if (it.Played || next) && (it.LastWatched > 0 || row) {
				hist.insertRecent(recentEntry{ShowID: it.ID, Season: it.Season, Episode: it.Episode,
					VideoID: it.VideoID, At: cmp.Or(it.LastWatched, it.At)})
			}
		}
		if row && key == "" {
			if at := cmp.Or(it.LastWatched, it.At); !hist.deleted(it.ID+" "+epKey(0, 0), at) {
				hist.insertRecent(recentEntry{ShowID: it.ID, VideoID: it.VideoID, At: at})
			}
		}
		sh.SeenAt = max(sh.SeenAt, it.LastWatched)
		n++
	}
	if n > 0 || bits {
		hist.trimRecent()
		hist.touch()
	}
	return n
}

// Settle takes back times still to come, or they would win again once they
// are past. at is when the account last changed a title, 0 if it hasn't it:
// what was watched here counts as no newer than that.
func Settle(at func(id string) int64) {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	now, n := time.Now().Unix(), 0
	top := map[string]int64{}
	fix := func(id string, t *int64) {
		if past(*t) == *t {
			return
		}
		to, ok := top[id]
		if !ok {
			to = at(id)
			if sh := hist.data.Shows[id]; sh != nil {
				for _, a := range sh.Also {
					to = max(to, at(a))
				}
			}
			to = cmp.Or(to, now)
			top[id] = to
		}
		if *t > to {
			*t = to
			n++
		}
	}
	for id, sh := range hist.data.Shows {
		fix(id, &sh.SeenAt)
		for _, e := range sh.Eps {
			fix(id, &e.T)
			fix(id, &e.K)
		}
	}
	for i := range hist.data.Recent {
		fix(hist.data.Recent[i].ShowID, &hist.data.Recent[i].At)
	}
	if n > 0 {
		hist.touch()
	}
}

// Synced reports whether history still holds all that was pulled into it.
func Synced() bool {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	return hist.data.Synced
}

// SaveSynced writes history out as holding all that was pulled.
func SaveSynced() error {
	hist.mu.Lock()
	hist.load()
	if !hist.data.Synced {
		hist.data.Synced = true
		hist.touch()
	}
	hist.mu.Unlock()
	return hist.Flush()
}

// noFile is the stamp of a file that was missing or damaged.
const noFile = -1

// Stamps are the numbers of the last sync history and favourites were saved
// after. One lower than the sync state's is an old copy, or lost.
func Stamps() (history, favs int64) {
	hist.mu.Lock()
	hist.load()
	history = hist.data.Stamp
	hist.mu.Unlock()
	favMu.Lock()
	defer favMu.Unlock()
	return history, LoadFavs().Stamp
}

// Stamp saves history and favourites as holding all up to sync n.
func Stamp(n int64) error {
	hist.mu.Lock()
	hist.load()
	if hist.data.Stamp != n {
		hist.data.Stamp = n
		hist.touch()
	}
	hist.mu.Unlock()
	if err := hist.Flush(); err != nil {
		return err
	}
	favMu.Lock()
	defer favMu.Unlock()
	fl := LoadFavs()
	if fl.Stamp == n {
		return nil
	}
	fl.Stamp = n
	return saveFavs(fl)
}

// KnowsVideo reports whether history has which episode or file of title id
// video is.
func KnowsVideo(id, video string) bool {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	ref, ok := hist.byVideo[video]
	return ok && ref.showID == id
}

// Has reports whether the account's title id is in history here.
func Has(id string) bool {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	return hist.data.Shows[hist.localID(id, "")] != nil
}

// insertRecent puts a row in time order, unless the list has a newer one for
// that episode. Callers hold the lock.
func (h *historyStore) insertRecent(r recentEntry) {
	for i, x := range h.data.Recent {
		if x.ShowID == r.ShowID && x.Season == r.Season && x.Episode == r.Episode {
			if x.At >= r.At {
				return
			}
			h.data.Recent = append(h.data.Recent[:i], h.data.Recent[i+1:]...)
			// The title and next episode were only known here.
			x.At, x.VideoID, x.Ticked = r.At, cmp.Or(r.VideoID, x.VideoID), false
			r = x
			break
		}
	}
	i := sort.Search(len(h.data.Recent), func(i int) bool { return h.data.Recent[i].At < r.At })
	h.data.Recent = append(h.data.Recent, recentEntry{})
	copy(h.data.Recent[i+1:], h.data.Recent[i:])
	h.data.Recent[i] = r
}

// RemoteBits is the account's watched fields for a title, not yet read.
func RemoteBits(id string) []string {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	sh := hist.data.Shows[hist.alias(id)]
	if sh == nil || sh.RemoteBits == "" {
		return nil
	}
	out := []string{sh.RemoteBits}
	for _, m := range sh.More {
		out = append(out, m.F)
	}
	return out
}

// bitsKey is the title a watched field is about: its anchor's show id.
func bitsKey(f string) string {
	k, rest, _ := strings.Cut(f, ":")
	if k == "kitsu" {
		n, _, _ := strings.Cut(rest, ":")
		return k + ":" + n
	}
	return k
}

// addBits keeps an account item's field to read later, one per item.
func (sh *showState) addBits(f string, at int64) {
	switch {
	case f == "":
	case sh.RemoteBits == "" || bitsKey(sh.RemoteBits) == bitsKey(f):
		sh.RemoteBits, sh.RemoteAt = f, at
	default:
		i := slices.IndexFunc(sh.More, func(m remoteField) bool { return bitsKey(m.F) == bitsKey(f) })
		if i < 0 {
			sh.More = append(sh.More, remoteField{})
			i = len(sh.More) - 1
		}
		sh.More[i] = remoteField{f, at}
	}
}

// dropBits forgets a field from f's item not read yet: it was unticked since.
func (sh *showState) dropBits(f string) bool {
	if sh == nil || f == "" {
		return false
	}
	n := len(sh.More)
	sh.More = slices.DeleteFunc(sh.More, func(m remoteField) bool { return bitsKey(m.F) == bitsKey(f) })
	if sh.RemoteBits == "" || bitsKey(sh.RemoteBits) != bitsKey(f) {
		return len(sh.More) < n
	}
	sh.RemoteBits, sh.RemoteAt = "", 0
	if len(sh.More) > 0 {
		sh.RemoteBits, sh.RemoteAt, sh.More = sh.More[0].F, sh.More[0].At, sh.More[1:]
	}
	return true
}

// ApplyRemoteBits ticks episodes the account's field has watched, once read
// against the episode list. Episodes changed here since stay as they are.
func ApplyRemoteBits(id, field string, watched map[[2]int]bool) {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	id = hist.alias(id)
	sh := hist.data.Shows[id]
	if sh == nil || field == "" {
		return
	}
	var at int64
	switch i := slices.IndexFunc(sh.More, func(m remoteField) bool { return m.F == field }); {
	case sh.RemoteBits == field:
		at, sh.RemoteBits, sh.RemoteAt = sh.RemoteAt, "", 0
		if len(sh.More) > 0 {
			sh.RemoteBits, sh.RemoteAt, sh.More = sh.More[0].F, sh.More[0].At, sh.More[1:]
		}
	case i >= 0:
		at = sh.More[i].At // first: Delete clears it
		sh.More = slices.Delete(sh.More, i, i+1)
	default:
		return
	}
	if len(sh.More) == 0 {
		sh.More = nil
	}
	for se, w := range watched {
		key := epKey(se[0], se[1])
		if hist.deleted(id+" "+key, at) {
			continue
		}
		e := sh.Eps[key]
		if !w {
			continue // never unticks here: the account may just not know
		}
		if e != nil && e.T > at {
			// Unticking leaves no position: with one it was played since.
			if !e.W && e.P > 0 {
				e.W, e.K = true, at
			}
			continue
		}
		if e == nil {
			e = &epState{}
			sh.Eps[key] = e
		}
		e.W, e.T, e.K, e.O = w, at, 0, false
	}
	hist.touch()
}

// Local is a title as this device has it, for the first upload.
type Local struct {
	ID, Name, Type, Source, Base string
	At, LastWatched              int64
	Fav                          bool
	Watched                      [][2]int // series: episodes watched here
	WatchedAt                    []int64  // when, for each of Watched
	MovieWatched                 bool
	MovieAt                      int64 // when
	Season, Episode              int   // the episode to resume, or last played
	Pos, Dur                     float64
	Done                         bool             // that episode, or the film, is finished
	Acc                          string           // the account it was synced with, if any
	Synced                       bool             // its history, not only a favourite of it, is an account's
	Out                          int64            // when it was first changed signed out of Acc, 0 if it wasn't
	Unsent                       map[[2]int]int64 // of that, what hasn't gone up, and when it changed. A film is 0:0
	Listed                       bool             // by LocalTitles
}

// LocalTitles lists the movies and series in history, and whole-title
// favourites, newest first.
func LocalTitles() []Local {
	favs := map[string]Favourite{}
	for _, f := range LoadFavs().Items {
		if f.Season == 0 {
			favs[f.ID] = f
		}
	}

	hist.mu.Lock()
	hist.load()
	var out []Local
	for id, sh := range hist.data.Shows {
		if sh.Type != "movie" && sh.Type != "series" {
			continue
		}
		l := Local{ID: id, Name: sh.Name, Type: sh.Type, Source: sh.Source, Base: sh.Base,
			At: sh.latest(), LastWatched: past(sh.SeenAt), Acc: sh.Acc, Synced: sh.Acc != "", Out: sh.Out, Listed: true}
		var cur *epState
		for k, e := range sh.Eps {
			s, ep := parseEpKey(k)
			if e.O && sh.Out > 0 {
				if l.Unsent == nil {
					l.Unsent = map[[2]int]int64{}
				}
				l.Unsent[[2]int{s, ep}] = e.T
			}
			switch {
			case sh.Type == "movie":
				if e.W {
					l.MovieWatched, l.MovieAt = true, max(l.MovieAt, past(e.tickedAt()))
				}
			case (ep > 0 || s > 0) && e.W:
				l.Watched = append(l.Watched, [2]int{s, ep})
				l.WatchedAt = append(l.WatchedAt, past(e.tickedAt()))
			}
			// A season ticked in one go has one time: the last episode counts.
			if t := past(e.T); cur == nil || t > past(cur.T) || t == past(cur.T) &&
				cmp.Or(cmp.Compare(s, l.Season), cmp.Compare(ep, l.Episode)) > 0 {
				cur, l.Season, l.Episode = e, s, ep
			}
		}
		if cur != nil && !cur.W {
			l.Pos, l.Dur = cur.P, cur.D
		}
		// Watched but part way through is being watched again.
		l.Done = cur != nil && cur.W && (cur.P == 0 || IsWatchedAt(cur.P, cur.D))
		f, fav := favs[id]
		// A favourite of another account's isn't this one's to send.
		l.Fav = fav && (l.Acc == "" || f.Acc == "" || f.Acc == l.Acc)
		l.Acc = cmp.Or(l.Acc, f.Acc)
		delete(favs, id)
		out = append(out, l)
	}
	hist.mu.Unlock()

	for id, f := range favs {
		if f.Type == "movie" || f.Type == "series" {
			out = append(out, Local{ID: id, Name: f.Name, Type: f.Type, Source: f.Source, Base: f.Base, Fav: true, Acc: f.Acc, Listed: true})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].At != out[j].At {
			return out[i].At > out[j].At
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Sent notes what of title id went up to its account, unless changed since.
func Sent(id string, eps map[[2]int]int64) {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	for se, t := range eps {
		if e := hist.ep(hist.alias(id), epKey(se[0], se[1])); e != nil && e.O && e.T == t {
			e.O = false
			hist.touch()
		}
	}
}

// AnimeApart keeps an anime and its imdb title as two titles here.
var AnimeApart atomic.Bool

// imdbOf is the imdb id at the front of a video id, "" if it has none.
func imdbOf(video string) string {
	id, _, ok := strings.Cut(video, ":")
	if !ok || len(id) < 3 || id[:2] != "tt" {
		return ""
	}
	return id
}

// AccountID is the imdb id a title plays under here, such as an anime shown
// with its imdb episodes, or "" if it has none of its own.
func AccountID(id string) string {
	if strings.HasPrefix(id, "tt") {
		return ""
	}
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	if hist.isOrder(id) {
		return ""
	}
	for v, ref := range hist.byVideo {
		if ref.showID == id {
			if tt := imdbOf(v); tt != "" {
				return tt
			}
		}
	}
	// Its rows have aged out of the list.
	if sh := hist.data.Shows[id]; sh != nil {
		for _, a := range sh.Also {
			if strings.HasPrefix(a, "tt") {
				return a
			}
		}
	}
	return ""
}

// Shared reports whether a title here other than id has history under the
// account item acc, and lists id's own episodes there.
func Shared(acc, id string) (mine []string, shared bool) {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	if acc != id && hist.data.Shows[acc] != nil {
		shared = true
	}
	for other, sh := range hist.data.Shows { // its rows may have aged out of the list
		shared = shared || other != id && slices.Contains(sh.Also, acc) && !hist.isOrder(other)
	}
	for v, ref := range hist.byVideo {
		if v != acc && !strings.HasPrefix(v, acc+":") {
			continue
		}
		if ref.showID == id {
			mine = append(mine, v)
		} else if !hist.isOrder(ref.showID) { // its episodes aren't on this item
			shared = true
		}
	}
	return mine, shared
}

// LocalID is the title here that plays under the imdb id tt, or tt itself.
// The one that played video, the account's current episode, comes first.
func LocalID(tt, video string) string {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	return hist.localID(tt, video)
}

// NoteOrder records that title id, an addon's own, has episodes of several
// shows, such as a watch order: it isn't any one of them. In history it is
// marked by having itself in Also.
func NoteOrder(id string) {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	if hist.orders == nil {
		hist.orders = map[string]bool{}
	}
	hist.orders[id] = true
	if sh := hist.data.Shows[id]; sh != nil && !slices.Contains(sh.Also, id) {
		sh.Also = append(sh.Also, id)
		hist.touch()
	}
}

// IsOrder reports a title NoteOrder was told of.
func IsOrder(id string) bool {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	return hist.isOrder(id)
}

// isOrder reports a title NoteOrder was told of. Callers hold the lock.
func (h *historyStore) isOrder(id string) bool {
	sh := h.data.Shows[id]
	return h.orders[id] || sh != nil && slices.Contains(sh.Also, id)
}

// alias is the anime kept here for an imdb id it plays under, or id.
// Callers hold the lock.
func (h *historyStore) alias(id string) string {
	if !strings.HasPrefix(id, "tt") {
		return id
	}
	to := h.localID(id, "")
	if to != id && h.data.Shows[id] != nil {
		// Watched under both ids, before they were one title.
		h.fold(to, id+":")
		renameFav(id, to)
		h.touch()
	}
	return to
}

func (h *historyStore) localID(tt, video string) string {
	if ref, ok := h.byVideo[video]; ok && imdbOf(video) == tt && h.data.Shows[ref.showID] != nil && !h.isOrder(ref.showID) {
		return ref.showID
	}
	if AnimeApart.Load() {
		return tt
	}
	// Two parts of one anime can both play under it: the latest played wins.
	best, at := tt, int64(-1)
	for v, ref := range h.byVideo {
		if sh := h.data.Shows[ref.showID]; ref.showID != tt && sh != nil && imdbOf(v) == tt && !h.isOrder(ref.showID) &&
			(sh.SeenAt > at || sh.SeenAt == at && ref.showID < best) {
			best, at = ref.showID, sh.SeenAt
		}
	}
	if best != tt {
		return best
	}
	// Its rows have aged out of the list: the show itself still says.
	for id, sh := range h.data.Shows {
		if id != tt && slices.Contains(sh.Also, tt) && !h.isOrder(id) && (sh.SeenAt > at || sh.SeenAt == at && id < best) {
			best, at = id, sh.SeenAt
		}
	}
	return best
}

// join makes a title watched signed out one of to's account, before the two
// are merged: what it has is still to be sent there.
func (sh *showState) join(to *showState) {
	if to.Acc != mixed {
		for _, e := range sh.Eps {
			e.O = true
		}
		to.Out = cmp.Or(to.Out, time.Now().Unix())
	}
	sh.Acc, sh.Out = to.Acc, to.Out
}

// Fold merges the title under video's imdb id into id, an anime the account
// also has it as.
func Fold(id, video string) {
	hist.mu.Lock()
	hist.load()
	tt := ""
	if hist.data.Shows[id] != nil {
		tt = hist.fold(id, video)
	}
	if tt != "" {
		hist.touch()
	}
	hist.mu.Unlock()
	if tt != "" {
		renameFav(tt, id)
	}
}

// Adopt has id, an anime opened here, take in what was pulled under video's
// imdb id, so its history shows before anything is played.
func Adopt(id, video string) {
	hist.mu.Lock()
	hist.load()
	tt := hist.fold(id, video)
	if tt != "" {
		sh := hist.data.Shows[id]
		sh.Type, sh.Source = "series", "anime"
		hist.touch()
	}
	hist.mu.Unlock()
	if tt != "" {
		renameFav(tt, id)
	}
}

// fold merges a title pulled under the imdb id of video into id, the anime
// it plays as here, so it isn't listed twice. It reports the id folded.
// Callers hold the lock.
func (h *historyStore) fold(id, video string) string {
	tt := imdbOf(video)
	old := h.data.Shows[tt]
	if tt == "" || tt == id || old == nil || AnimeApart.Load() || h.isOrder(id) {
		return ""
	}
	isNew := h.data.Shows[id] == nil
	sh := h.show(id, stremio.Meta{})
	sh.Name = cmp.Or(sh.Name, old.Name)
	switch {
	case isNew:
		sh.Acc, sh.Out = old.Acc, old.Out
	case old.Acc == sh.Acc:
		sh.Out = cmp.Or(min(sh.Out, old.Out), max(sh.Out, old.Out))
	case old.Acc == "":
		old.join(sh)
	case sh.Acc == "":
		sh.join(old)
	default:
		sh.Acc, sh.Out = mixed, 0
	}
	for k, e := range old.Eps {
		cur := sh.Eps[k]
		if cur != nil {
			var k int64 // the later tick
			for _, x := range []*epState{cur, e} {
				if x.W {
					k = max(k, x.tickedAt())
				}
			}
			w, o := cur.W || e.W, cur.O || e.O
			if cur.T >= e.T {
				e = cur
			}
			e.O = o
			if e.W, e.K = w, k; k == e.T {
				e.K = 0
			}
		}
		sh.Eps[k] = e
	}
	sh.addBits(old.RemoteBits, old.RemoteAt)
	for _, m := range old.More {
		sh.addBits(m.F, m.At)
	}
	sh.SeenAt = max(sh.SeenAt, old.SeenAt)
	for _, a := range append(old.Also, tt) {
		if a != id && !slices.Contains(sh.Also, a) {
			sh.Also = append(sh.Also, a)
		}
	}
	delete(h.data.Shows, tt)
	for k, at := range h.data.Gone {
		if rest, ok := strings.CutPrefix(k, tt+" "); ok {
			h.data.Gone[id+" "+rest] = max(h.data.Gone[id+" "+rest], at)
			delete(h.data.Gone, k)
		}
	}
	for v, ref := range h.byVideo {
		if ref.showID == tt {
			h.byVideo[v] = epRef{showID: id, key: ref.key}
		}
	}
	rows := map[string]bool{}
	h.data.Recent = slices.DeleteFunc(h.data.Recent, func(r recentEntry) bool {
		if r.ShowID != tt && r.ShowID != id {
			return false
		}
		k := epKey(r.Season, r.Episode)
		twice := rows[k] // the newer row came first
		rows[k] = true
		return twice
	})
	for i, r := range h.data.Recent {
		if r.ShowID == tt {
			h.data.Recent[i].ShowID = id
		}
	}
	return tt
}
