package account

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// pullEvery spaces out pulls: the apps read on focus, we read on the way
// back to a menu.
const pullEvery = 5 * time.Minute

var (
	pullMu sync.Mutex // one pull at a time

	seenMu   sync.Mutex
	lastPull time.Time
	seen     map[string]int64 // item id: _mtime in ms when last read or sent
	lib      map[string]bool  // ids in the account's Library, as last known
	passed   map[string]bool  // ids in seen that no addon claimed
	pulled   bool             // seen is from a whole pull since signing in
	unread   map[string]bool  // ids sent on top of another device's change, not read yet
)

func seenFile() string { return filepath.Join(store.ProfileState(), "account-sync.json") }

type syncState struct {
	Seen   map[string]int64 `json:"seen"`
	Pulled bool             `json:"pulled,omitempty"`
	Lib    []string         `json:"lib,omitempty"`

	Passed []string `json:"passed"`
	Unread []string `json:"unread,omitempty"`
}

func loadSeen() {
	if seen != nil {
		return
	}
	var st syncState
	if b, err := store.ReadFile(seenFile()); err == nil {
		json.Unmarshal(b, &st)
	}
	seen, pulled = st.Seen, st.Pulled
	if seen == nil {
		seen = map[string]int64{}
	}
	lib = map[string]bool{}
	for _, id := range st.Lib {
		lib[id] = true
	}
	passed = map[string]bool{}
	for _, id := range st.Passed {
		passed[id] = true
	}
	unread = map[string]bool{}
	for _, id := range st.Unread {
		unread[id] = true
	}
	if st.Passed == nil { // saved before these were kept apart
		for id := range seen {
			if !Syncable(id) {
				passed[id] = true
			}
		}
	}
}

func saveSeen() error {
	st := syncState{Seen: seen, Pulled: pulled, Passed: []string{}}
	for id := range passed {
		st.Passed = append(st.Passed, id)
	}
	slices.Sort(st.Passed)
	for id := range unread {
		st.Unread = append(st.Unread, id)
	}
	slices.Sort(st.Unread)
	for id := range lib {
		st.Lib = append(st.Lib, id)
	}
	slices.Sort(st.Lib)
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return store.WriteAtomic(seenFile(), b, 0600)
}

// forgetSeen has it read from the file again, or start over without one.
func forgetSeen(remove bool) {
	seenMu.Lock()
	seen = nil
	if remove {
		os.Remove(seenFile())
	}
	lastPull = time.Time{}
	seenMu.Unlock()
}

// sent notes our own pushes, so the next pull doesn't read them back, unless
// was, what they were made from, has another device's change not read yet.
func sent(items, was []json.RawMessage) {
	seenMu.Lock()
	defer seenMu.Unlock()
	loadSeen()
	for _, raw := range was {
		var h itemHead
		if json.Unmarshal(raw, &h) != nil {
			continue
		}
		if t, err := time.Parse(time.RFC3339, h.MTime); err == nil && seen[h.ID] != t.UnixMilli() {
			unread[h.ID] = true
		}
	}
	n := len(lib)
	for _, raw := range items {
		var h itemHead
		if json.Unmarshal(raw, &h) != nil {
			continue
		}
		if t, err := time.Parse(time.RFC3339, h.MTime); err == nil {
			seen[h.ID] = t.UnixMilli()
			delete(passed, h.ID)
		}
		if !unread[h.ID] {
			setLib(h.ID, !h.Removed)
		}
	}
	if len(lib) != n {
		saveLib()
	}
}

// errMissing is an item the account had at the last sync and didn't answer
// with now. It never loses items, so writing a new one would drop its ticks.
var errMissing = errors.New("the account didn't answer with a title it has")

func known(id string) bool {
	seenMu.Lock()
	defer seenMu.Unlock()
	loadSeen()
	return seen[id] != 0
}

// favsOf lists the favourites kept here for the account's id. An anime played
// by two of its parts is two titles, and either may have the favourite.
func favsOf(acc string) (out []string) {
	for _, f := range store.LoadFavs().Items {
		if f.Season == 0 && (f.ID == acc || slices.Contains(store.Aliases(f.ID), acc)) {
			out = append(out, f.ID)
		}
	}
	return out
}

func inLibrary(id string) bool {
	seenMu.Lock()
	defer seenMu.Unlock()
	loadSeen()
	return lib[id]
}

// noteLib is setLib for a favourite just sent.
func noteLib(id string, in bool) {
	seenMu.Lock()
	defer seenMu.Unlock()
	loadSeen()
	setLib(id, in)
	saveLib()
}

// saveLib keeps a change to lib over a restart: without it, a favourite sent
// and then taken off on another device would stay here. History goes first,
// as after a pull.
func saveLib() {
	if store.FlushHistory() == nil {
		saveSeen()
	}
}

func setLib(id string, in bool) {
	if in {
		lib[id] = true
	} else {
		delete(lib, id)
	}
}

func playing() bool {
	mu.Lock()
	defer mu.Unlock()
	return slices.ContainsFunc(plays, func(p *play) bool { return !p.final })
}

// Pull brings titles changed on the account since the last look into
// history, and reports how many changed here. It waits pullEvery between
// pulls unless forced, and never runs during playback.
func Pull(force bool) (int, error) {
	if !auto() {
		return 0, nil
	}
	Identify(false)
	return pull(force)
}

func pull(force bool) (int, error) {
	if !signedIn() || playing() {
		return 0, nil
	}
	if !pendingRead() {
		return 0, errPending
	}
	pullMu.Lock()
	defer pullMu.Unlock()
	t := now().Round(0) // wall time, which goes on while the computer sleeps
	key := Current().Key
	seenMu.Lock()
	d := t.Sub(lastPull)
	wait := !force && d >= 0 && d < pullEvery
	if !wait {
		lastPull = t
	}
	seenMu.Unlock()
	if wait {
		return 0, nil
	}

	rows, err := metaRows(key)
	if err != nil {
		return 0, pullErr(key, err)
	}
	if !holdKey(key) {
		return 0, nil
	}
	seenMu.Lock()
	loadSeen()
	if len(rows) == 0 && len(seen) > 0 {
		// The account never loses items: an empty list is a bad answer.
		seenMu.Unlock()
		swapMu.RUnlock()
		return 0, errors.New("the account answered with an empty library")
	}
	if !store.Synced() {
		// An older version saved history since. Titles deleted there stay
		// deleted; the rest are read again.
		for id := range seen {
			if store.Has(id) {
				delete(seen, id)
			}
		}
	}
	var ids []string
	was := map[string]int64{}
	for id, ms := range rows {
		if seen[id] != ms || unread[id] {
			ids = append(ids, id)
			was[id] = seen[id]
		}
	}
	seenMu.Unlock()
	swapMu.RUnlock()
	slices.Sort(ids)

	n := 0
	noFiles := map[string]int{} // addon: file lists in a row that failed to load
	for len(ids) > 0 {
		chunk := ids[:min(batch, len(ids))]
		ids = ids[len(chunk):]
		raws, err := getItems(key, chunk)
		if err != nil {
			return n, pullErr(key, err)
		}
		rs := make([]store.Remote, 0, len(raws))
		var acc []string // the account's id for each of rs
		var kitsu []store.Remote
		var kacc []string
		owner := map[string]string{} // imdb id: the title its kitsu entries go to
		got := map[string]bool{}     // read, and not waiting to be sent: seen
		none := map[string]bool{}    // no addon claims it
		for _, raw := range raws {
			r, ok := toRemote(raw)
			if r.ID != "" && !pending(r.ID) {
				got[r.ID] = true
				none[r.ID] = !Syncable(r.ID) && r.Base == ""
			}
			if !ok || !got[r.ID] {
				continue
			}
			r.Since = was[r.ID] / 1000
			if r.Type == "other" && r.Played && Files != nil && !store.KnowsVideo(r.ID, r.VideoID) {
				// History knows a library file by its place in the list.
				var files []string
				err := errNoFiles
				if noFiles[r.Base] < downAfter { // else the addon is down
					files, err = Files(r.ID, r.Base)
				}
				if err != nil && !answered(err) {
					noFiles[r.Base]++
					delete(got, r.ID) // read again at the next pull
					continue
				}
				noFiles[r.Base] = 0
				if i := slices.Index(files, r.VideoID); i >= 0 {
					r.Season, r.Episode, r.Known = 0, i+1, true
				}
			}
			if k, ok := kitsuEp(r); ok {
				// Every part of a long anime is one title here, as when played.
				if tt := imdbOf(k.VideoID); tt != "" {
					if owner[tt] == "" {
						if id := store.LocalID(tt, k.VideoID); id != tt {
							owner[tt] = id
						} else {
							owner[tt] = k.ID
						}
					}
					k.ID = owner[tt]
				}
				kitsu, kacc = append(kitsu, k), append(kacc, r.ID)
				continue
			}
			acc = append(acc, r.ID)
			// An anime here plays under the imdb id the account has.
			if id := store.LocalID(r.ID, r.VideoID); id != r.ID {
				r.ID, r.Source = id, source(id, r.Type)
			}
			rs = append(rs, r)
		}
		if !holdKey(key) {
			return n, nil // signed out, or on another profile, meanwhile
		}
		n += store.ApplyRemote(rs)
		// After its imdb twin, which it then takes in.
		n += store.ApplyRemote(kitsu)
		rs, acc = append(rs, kitsu...), append(acc, kacc...)
		var add []store.Favourite
		var drop []string
		seenMu.Lock()
		for i, r := range rs {
			if r.Type != "movie" && r.Type != "series" && r.Type != "other" || seen[acc[i]] != was[acc[i]] {
				continue // sent since this was read: older than what is here
			}
			switch {
			case r.Library && !lib[acc[i]]:
				if len(favsOf(acc[i])) > 0 {
					break // kept as another part of the same anime
				}
				add = append(add, store.Favourite{Name: r.Name, ID: r.ID, Type: r.Type, Source: r.Source, Base: r.Base})
			case !r.Library && lib[acc[i]]:
				drop = append(append(drop, r.ID), favsOf(acc[i])...)
			}
			setLib(acc[i], r.Library)
		}
		for _, id := range chunk {
			if got[id] && seen[id] == was[id] {
				seen[id] = rows[id]
				delete(passed, id)
				delete(unread, id)
				if none[id] {
					passed[id] = true
				}
			}
		}
		seenMu.Unlock()
		// A title here kept as two account items stays a favourite while
		// either is in the Library.
		drop = slices.DeleteFunc(drop, func(id string) bool {
			seenMu.Lock()
			defer seenMu.Unlock()
			return lib[id] || slices.ContainsFunc(store.Aliases(id), func(a string) bool { return lib[a] })
		})
		favs, err := store.SyncFavs(add, drop)
		if n += favs; err != nil {
			swapMu.RUnlock()
			return n, err
		}
		for i, r := range rs {
			store.NoteAlias(r.ID, acc[i])
		}
		for _, r := range kitsu {
			store.Fold(r.ID, r.VideoID)
		}
		swapMu.RUnlock()
	}

	if !holdKey(key) {
		return n, nil
	}
	defer swapMu.RUnlock()
	// Saved before what was read is: a kill in between would leave these
	// titles marked as read but not in history.
	if err := store.SaveSynced(); err != nil {
		return n, err
	}

	seenMu.Lock()
	defer seenMu.Unlock()
	for id := range seen {
		if _, ok := rows[id]; !ok {
			delete(seen, id)
			delete(lib, id)
			delete(passed, id)
			delete(unread, id)
		}
	}
	pulled = true
	return n, saveSeen()
}

var errNoFiles = errors.New("the addon isn't answering")

// pullErr says once that the sign-in has expired. Other failures stay
// quiet: the next pull tries again.
func pullErr(key string, err error) error {
	if errors.Is(err, ErrSession) && holdKey(key) {
		was := expired.Swap(true)
		swapMu.RUnlock()
		if !was {
			report(err)
		}
	}
	return err
}

// toRemote reads an account item for the store, which keeps only movies
// and series.
func toRemote(raw []byte) (store.Remote, bool) {
	it, err := parseItem(raw, Track{}, time.Time{})
	if err != nil {
		return store.Remote{}, false
	}
	h, s := it.head, it.st
	r := store.Remote{ID: h.ID, Name: stremio.CleanLine(h.Name), Type: h.Type, At: unix(h.MTime), Library: !h.Removed,
		LastWatched: unix(deref(s.LastWatched)), VideoID: it.video(), Bits: deref(s.Watched)}
	if h.ID == "" || r.At == 0 || stremio.CleanLine(r.ID+r.VideoID) != r.ID+r.VideoID {
		return r, false
	}
	// Marking a season not all aired on stremio moves it to a date to come.
	r.LastWatched = min(r.LastWatched, r.At)
	if r.Source = source(h.ID, h.Type); !Syncable(h.ID) {
		// An addon's own title: opened through that addon.
		if Claimed != nil {
			r.Base, _ = Claimed(h.Type, h.ID)
		}
		switch {
		case r.Base == "":
			return r, false
		case h.Type == "movie":
			r.Source = "movie"
		case h.Type == "series":
			r.Source = "show"
		default:
			r.Type, r.Source = "other", "other" // a library entry's files
		}
	}
	if h.Type == "movie" {
		r.Watched = s.TimesWatched > 0 // stremio leaves flaggedWatched when it's unticked
	} else {
		r.Season, r.Episode, r.Known = episodeOf(h.ID, r.VideoID)
	}
	r.NoTicks = noTicks(r.Bits)
	// 1 ms is core's "up next" marker, not a place to resume from, and
	// anything shorter than minLen is an addon's status clip.
	if (!h.Removed || h.Temp) && s.TimeOffset > 1000 && s.Duration >= minLen*1000 {
		r.Pos, r.Dur = s.TimeOffset/1000, s.Duration/1000
	}
	r.Played = s.TimesWatched > 0 || r.Pos > 0 ||
		r.Type == "other" && r.LastWatched > 0 && r.VideoID != "" && r.VideoID != r.ID // a library file opened there
	// Only films get timesWatched from here, so for a show it can be 0.
	r.Next = !r.Played && r.Type == "series" && (!h.Removed || h.Temp) && s.TimeOffset == 1
	return r, true
}

// kitsuEp reads an account's kitsu episode as the episode here, which
// carries an imdb id when the anime addon has one for it.
func kitsuEp(r store.Remote) (store.Remote, bool) {
	if r.Type != "series" || Episodes == nil || !strings.HasPrefix(r.VideoID, "kitsu:") {
		return r, false
	}
	v, ok := fromKitsu(Episodes(r.ID), r.VideoID)
	if !ok {
		return r, false
	}
	r.VideoID, r.Season, r.Episode, r.Known = v.ID, v.Season, v.Episode, true
	return r, true
}

// source is the catalog a title would have come from here.
func source(id, typ string) string {
	switch {
	case !strings.HasPrefix(id, "tt") && !strings.HasPrefix(id, "tmdb:"):
		return "anime"
	case typ == "movie":
		return "movie"
	}
	return "show"
}

func unix(s string) int64 {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0
	}
	return t.Unix()
}

// episodeOf reads "<show>:<season>:<episode>", or an anime's
// "<show>:<episode>", which has one season.
func episodeOf(show, video string) (season, episode int, ok bool) {
	rest, found := strings.CutPrefix(video, show+":")
	a, b, two := strings.Cut(rest, ":")
	if found && !two && Syncable(show) && source(show, "series") == "anime" {
		a, b, two = "1", rest, true
	}
	if !found || !two {
		return 0, 0, false
	}
	s, err1 := strconv.Atoi(a)
	e, err2 := strconv.Atoi(b)
	if err1 != nil || err2 != nil || s < 0 || e < 1 {
		return 0, 0, false
	}
	return s, e, true
}

// ApplyBits reads a pulled title's watched episodes, now that its episode
// list is known.
// A title the account has twice keeps an episode watched if either has it.
func ApplyBits(id string, videos []stremio.Video) {
	if strings.HasPrefix(id, "kitsu:") {
		// Watched on another device, it came in under its imdb id.
		if i := slices.IndexFunc(videos, func(v stremio.Video) bool { return imdbOf(v.ID) != "" }); i >= 0 {
			store.Adopt(id, videos[i].ID)
		}
	}
	fields := store.RemoteBits(id)
	read := make([]map[[2]int]bool, len(fields))
	either := map[[2]int]bool{}
	for i, f := range fields {
		read[i] = readField(f, videos)
		for se, w := range read[i] {
			either[se] = either[se] || w
		}
	}
	for i, f := range fields {
		if read[i] == nil {
			continue
		}
		for se := range read[i] {
			read[i][se] = either[se]
		}
		store.ApplyRemoteBits(id, f, read[i])
	}
}

// readField is a watched field as episodes here, nil if it can't be read.
func readField(field string, videos []stremio.Video) map[[2]int]bool {
	ids := episodeIDs(videos)
	w, ok := decodeWatched(field, ids)
	byID := make(map[string]stremio.Video, len(videos))
	if rest, kitsu := strings.CutPrefix(field, "kitsu:"); !ok && kitsu {
		// Kept under its kitsu entry: read with that numbering.
		k, _, _ := strings.Cut(rest, ":")
		vs, m := asKitsu(videos, k)
		ids = episodeIDs(vs)
		w, ok = decodeWatched(field, ids)
		for _, v := range videos {
			if x := m[v.ID]; x != "" {
				byID[x] = v
			}
		}
	}
	if !ok {
		return nil
	}
	for _, v := range videos {
		byID[v.ID] = v
	}
	out := make(map[[2]int]bool, len(ids))
	for i, vid := range ids {
		if v := byID[vid]; v.Episode > 0 || v.Season > 0 {
			out[[2]int{v.Season, v.Episode}] = w[i]
		}
	}
	return out
}

// AddonsChanged has titles no addon claimed read again at the next pull:
// one may now.
func AddonsChanged() {
	seenMu.Lock()
	defer seenMu.Unlock()
	loadSeen()
	for id := range passed {
		delete(seen, id)
	}
	clear(passed)
}

// PullNow pulls whatever the setting, for a fresh sign-in.
func PullNow() (int, error) { return pull(true) }

// SyncNow sends up marks made since, pulls the account in, then sends up
// what is newer here. It is the only sync there is with Manual on. It
// reports titles in and out.
func SyncNow(titles []store.Local, videos func(store.Local) []stremio.Video) (in, out int, err error) {
	if !signedIn() {
		return 0, 0, ErrSession
	}
	key := Current().Key
	defer func() {
		if err == nil && (!signedIn() || Current().Key != key) {
			err = ErrSession // cut short: not all of it went
		}
	}()
	if !pendingRead() {
		return 0, 0, errPending
	}
	mu.Lock()
	for i := range marks {
		marks[i].at = time.Time{} // a failed try's wait is over: asked again
	}
	queued := len(marks)
	mu.Unlock()
	seenMu.Lock()
	loadSeen()
	before, whole := maps.Clone(seen), pulled
	seenMu.Unlock()
	syncing.Store(true)
	Flush(time.Minute) // marks and deletes made since the last one
	syncing.Store(false)
	mu.Lock()
	sent := max(queued-len(marks), 0)
	if Manual.Load() {
		savePending()
	}
	mu.Unlock()
	if in, err = pull(true); err != nil {
		return in, sent, err
	}
	favs := store.LoadFavs().Items
	for i, l := range titles {
		// Taken off elsewhere, and so here by the pull: not to go back up.
		titles[i].Fav = l.Fav && slices.ContainsFunc(favs, func(f store.Favourite) bool { return f.ID == l.ID && f.Season == 0 })
	}
	out, err = upload(titles, videos, before, whole)
	return in, out + sent, err
}
