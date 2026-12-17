package store

import (
	"cmp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"

	"stremio-cliuwu/internal/stremio"
)

// Remote is a title as the Stremio account has it, for ApplyRemote.
type Remote struct {
	ID, Name, Type, Source string
	At                     int64 // when the account last changed it, unix seconds
	LastWatched            int64

	VideoID         string
	Season, Episode int  // of VideoID, when its id says
	Known           bool // Season and Episode are set
	Pos, Dur        float64
	Watched, Played bool
	Bits            string // the account's watched episodes, read later
	Library         bool   // in the account's Library: a favourite
}

// latest is when anything about a title last changed here.
func (sh *showState) latest() int64 {
	t := sh.SeenAt
	for _, e := range sh.Eps {
		t = max(t, e.T)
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

	n := 0
	for _, it := range items {
		if it.Type != "movie" && it.Type != "series" || hist.deleted(it.ID, it.At) {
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
		// Changed here since, unless it's news of an episode this has older
		// or not at all, as one part of an anime the account has as two.
		if old != nil && old.latest() >= it.At && (key == "" || old.Eps[key] != nil && old.Eps[key].T >= it.At ||
			it.Type == "movie") {
			continue
		}
		if old == nil && !it.Played && !it.Watched && it.Bits == "" {
			continue // only in the Library: nothing for history
		}
		m := stremio.Meta{Name: it.Name, Type: it.Type}
		if old == nil {
			m.Source = it.Source // a guess: keep the one from here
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
			e.P, e.D = it.Pos, max(it.Dur, e.D)
			e.T = it.At
			if it.VideoID != "" {
				hist.byVideo[it.VideoID] = epRef{showID: it.ID, key: key}
			}
			if it.Played && it.LastWatched > 0 {
				hist.insertRecent(recentEntry{ShowID: it.ID, Season: it.Season, Episode: it.Episode,
					VideoID: it.VideoID, At: it.LastWatched})
			}
		}
		sh.SeenAt = max(sh.SeenAt, it.LastWatched)
		n++
	}
	if n > 0 {
		hist.trimRecent()
		hist.touch()
	}
	return n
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
	sh := hist.data.Shows[id]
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

// ApplyRemoteBits ticks episodes the account's field has watched, once read
// against the episode list. Episodes changed here since stay as they are.
func ApplyRemoteBits(id, field string, watched map[[2]int]bool) {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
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
		at, sh.More = sh.More[i].At, slices.Delete(sh.More, i, i+1)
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
		if !w || e != nil && e.T >= at {
			continue // never unticks here: the account may just not know
		}
		if e == nil {
			e = &epState{}
			sh.Eps[key] = e
		}
		e.W, e.T = w, at
	}
	hist.touch()
}

// Local is a title as this device has it, for the first upload.
type Local struct {
	ID, Name, Type, Source, Base string
	At, LastWatched              int64
	Fav                          bool
	Watched                      [][2]int // series: episodes watched here
	MovieWatched                 bool
	Season, Episode              int // the episode to resume, or last played
	Pos, Dur                     float64
	Acc                          string // the account it was synced with, if any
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
			At: sh.latest(), LastWatched: sh.SeenAt, Acc: sh.Acc}
		var cur *epState
		for k, e := range sh.Eps {
			s, ep := parseEpKey(k)
			switch {
			case sh.Type == "movie":
				l.MovieWatched = l.MovieWatched || e.W
			case ep > 0 && e.W:
				l.Watched = append(l.Watched, [2]int{s, ep})
			}
			if cur == nil || e.T > cur.T || e.T == cur.T && k > epKey(l.Season, l.Episode) {
				cur, l.Season, l.Episode = e, s, ep
			}
		}
		if cur != nil && !cur.W {
			l.Pos, l.Dur = cur.P, cur.D
		}
		f, fav := favs[id]
		l.Fav, l.Acc = fav, cmp.Or(l.Acc, f.Acc)
		delete(favs, id)
		out = append(out, l)
	}
	hist.mu.Unlock()

	for id, f := range favs {
		if f.Type == "movie" || f.Type == "series" {
			out = append(out, Local{ID: id, Name: f.Name, Type: f.Type, Source: f.Source, Base: f.Base, Fav: true, Acc: f.Acc})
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
	for v, ref := range hist.byVideo {
		if ref.showID == id {
			if tt := imdbOf(v); tt != "" {
				return tt
			}
		}
	}
	return ""
}

// LocalID is the title here that plays under the imdb id tt, or tt itself.
// The one that played video, the account's current episode, comes first.
func LocalID(tt, video string) string {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	return hist.localID(tt, video)
}

// alias is the anime kept here for an imdb id it plays under, or id.
// Callers hold the lock.
func (h *historyStore) alias(id string) string {
	if !strings.HasPrefix(id, "tt") {
		return id
	}
	return h.localID(id, "")
}

func (h *historyStore) localID(tt, video string) string {
	if ref, ok := h.byVideo[video]; ok && imdbOf(video) == tt && h.data.Shows[ref.showID] != nil {
		return ref.showID
	}
	if AnimeApart.Load() {
		return tt
	}
	// Two parts of one anime can both play under it: the latest played wins.
	best, at := tt, int64(-1)
	for v, ref := range h.byVideo {
		if sh := h.data.Shows[ref.showID]; ref.showID != tt && sh != nil && imdbOf(v) == tt &&
			(sh.SeenAt > at || sh.SeenAt == at && ref.showID < best) {
			best, at = ref.showID, sh.SeenAt
		}
	}
	return best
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

// fold merges a title pulled under the imdb id of video into id, the anime
// it plays as here, so it isn't listed twice. It reports the id folded.
// Callers hold the lock.
func (h *historyStore) fold(id, video string) string {
	tt := imdbOf(video)
	old := h.data.Shows[tt]
	if tt == "" || tt == id || old == nil || AnimeApart.Load() {
		return ""
	}
	sh := h.show(id, stremio.Meta{Name: old.Name})
	for k, e := range old.Eps {
		if cur := sh.Eps[k]; cur == nil || cur.T < e.T {
			sh.Eps[k] = e
		}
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
	for i, r := range h.data.Recent {
		if r.ShowID == tt {
			h.data.Recent[i].ShowID = id
		}
	}
	return tt
}
