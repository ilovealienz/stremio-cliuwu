package account

import (
	"cmp"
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
	bare     map[string]bool  // ids in seen that have nothing but a place in the Library
	cleared  map[string]bool  // of those, the ones that had more before
	stampNo  int64            // the last sync's number, which history and favourites have too
	unsynced bool             // seen changed since
)

func seenFile() string { return filepath.Join(store.ProfileState(), "account-sync.json") }

type syncState struct {
	Seen   map[string]int64 `json:"seen"`
	Pulled bool             `json:"pulled,omitempty"`
	Lib    []string         `json:"lib,omitempty"`

	Passed  []string `json:"passed"`
	Unread  []string `json:"unread,omitempty"`
	Bare    []string `json:"bare,omitempty"`
	Emptied []string `json:"emptied,omitempty"`
	Stamp   int64    `json:"stamp,omitempty"`
}

func loadSeen() {
	if seen != nil {
		return
	}
	var st syncState
	if b, err := store.ReadFile(seenFile()); err == nil {
		json.Unmarshal(b, &st)
	}
	seen, pulled, stampNo = st.Seen, st.Pulled, st.Stamp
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
	bare = map[string]bool{}
	for _, id := range st.Bare {
		bare[id] = true
	}
	cleared = map[string]bool{}
	for _, id := range st.Emptied {
		cleared[id] = true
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
	st := syncState{Seen: seen, Pulled: pulled, Passed: []string{}, Stamp: stampNo}
	for id := range passed {
		st.Passed = append(st.Passed, id)
	}
	slices.Sort(st.Passed)
	for id := range unread {
		st.Unread = append(st.Unread, id)
	}
	slices.Sort(st.Unread)
	for id := range bare {
		st.Bare = append(st.Bare, id)
	}
	slices.Sort(st.Bare)
	for id := range cleared {
		st.Emptied = append(st.Emptied, id)
	}
	slices.Sort(st.Emptied)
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

// stamped has the lastWatched each title last had when sent from here.
var stamped sync.Map

// sent notes our own pushes, so the next pull doesn't read them back, unless
// was, what they were made from, has another device's change not read yet.
func sent(items, was []json.RawMessage) {
	seenMu.Lock()
	defer seenMu.Unlock()
	loadSeen()
	unsynced = true
	hidden := map[string]bool{} // out of the Library, with a place not read then
	for _, raw := range was {
		var h struct {
			itemHead
			State itemState `json:"state"`
		}
		if json.Unmarshal(raw, &h) != nil || h.ID == "" {
			continue
		}
		hidden[h.ID] = h.Removed && !h.Temp && h.State.TimeOffset > 0
		if t, err := time.Parse(time.RFC3339, h.MTime); err != nil || seen[h.ID] != t.UnixMilli() {
			unread[h.ID] = true
		}
	}
	n := len(lib)
	for _, raw := range items {
		var h struct {
			itemHead
			State itemState `json:"state"`
		}
		if json.Unmarshal(raw, &h) != nil {
			continue
		}
		stamped.Store(h.ID, deref(h.State.LastWatched))
		if t, err := time.Parse(time.RFC3339, h.MTime); err == nil {
			setBare(h.ID, (&item{st: h.State}).unplayed(), seen[h.ID])
			seen[h.ID] = t.UnixMilli()
			delete(passed, h.ID)
		}
		if !unread[h.ID] {
			setLib(h.ID, !h.Removed)
		}
		if hidden[h.ID] && !h.Removed {
			unread[h.ID] = true // that place counts again
		}
	}
	if len(lib) != n {
		saveLib()
	}
}

// readLost has what is missing here read again, when history or favourites
// were lost, damaged or put back from a backup since the last sync. Without
// it they would stay empty: the account hasn't changed. Callers hold seenMu.
func readLost() error {
	h, f := store.Stamps()
	if h >= stampNo && f >= stampNo {
		return nil
	}
	// Kept as known, only out of date: an answer without one is still wrong.
	if h < stampNo && store.Synced() {
		for id := range seen {
			seen[id] = 1
		}
	}
	if f < stampNo {
		favs := store.LoadFavs().Items
		for id := range lib {
			seen[id] = 1
			if len(favsOf(favs, id)) == 0 { // one still here may have been taken off there
				delete(lib, id)
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	stampNo = 0
	if err := saveSeen(); err != nil {
		return err
	}
	return store.Stamp(0)
}

// errMissing is an item the account had at the last sync and didn't answer
// with now. It never loses items, so writing a new one would drop its ticks.
var errMissing = errors.New("the account didn't answer with a title it has")

var errEmpty = errors.New("the account answered with an empty library")

// listRows is metaRows, but an empty list from an account that had titles is
// a bad answer.
func listRows(key string) (map[string]int64, error) {
	rows, err := metaRows(key)
	if err != nil || len(rows) > 0 {
		return rows, err
	}
	seenMu.Lock()
	defer seenMu.Unlock()
	loadSeen()
	if len(seen) > 0 {
		return nil, errEmpty
	}
	return rows, nil
}

// checkNew makes sure the account really has no item for id before a new one
// is written, or a delete is dropped as having nothing to delete: its list has
// to say so too.
func checkNew(key, id string) error {
	if hasTitle(key, id) {
		return errMissing
	}
	rows, err := listRows(key)
	if err != nil {
		return err
	}
	if _, has := rows[id]; has {
		return errMissing
	}
	return nil
}

var errOld = errors.New("the account answered with an old copy of a title")

// checkOld turns down a copy of id from before the last sync, as what was sent
// since would go missing from it. Another device whose clock is behind can
// really put an older time on it: then the account's list has that time too.
func checkOld(key, id string, raw []byte) error {
	if !olderThan(raw, seenAt(id)) {
		return nil
	}
	rows, err := listRows(key)
	if err == nil && oldCopy(id, raw, rows) {
		err = errOld
	}
	return err
}

// oldCopy reports a copy from before the time the account's list has for id, or,
// left out there, from before the last sync.
func oldCopy(id string, raw []byte, rows map[string]int64) bool {
	return olderThan(raw, cmp.Or(rows[id], seenAt(id)))
}

// olderThan reports an item last changed before ms.
func olderThan(raw []byte, ms int64) bool {
	var h itemHead
	json.Unmarshal(raw, &h)
	t, err := time.Parse(time.RFC3339, h.MTime)
	return err == nil && t.UnixMilli() < ms
}

// setBare notes whether a title has nothing there but a place in the Library.
// was is its time in seen before. Callers hold seenMu.
func setBare(id string, on bool, was int64) {
	if !on {
		delete(bare, id)
		delete(cleared, id)
		return
	}
	if was != 0 && !bare[id] {
		cleared[id] = true
	}
	bare[id] = true
}

// playedThere reports a title the account has more of than a place in the
// Library.
func playedThere(id string) bool {
	seenMu.Lock()
	defer seenMu.Unlock()
	loadSeen()
	return seen[id] != 0 && !bare[id]
}

// clearedThere reports a title the account had more of before. With no other
// copy played, it is still the one to use, or sync now would send what is
// left here to another.
func clearedThere(id string) bool {
	seenMu.Lock()
	defer seenMu.Unlock()
	loadSeen()
	return seen[id] != 0 && cleared[id]
}

func known(id string) bool { return seenAt(id) != 0 }

// met has "key id" of titles read before a change to them, which count as seen
// only once one has gone up.
var met sync.Map

// hasTitle reports a title the account is known to have.
func hasTitle(key, id string) bool {
	_, ok := met.Load(key + " " + id)
	return ok || known(id)
}

// seenAt is the item's _mtime in ms when last read or sent, 0 for never.
func seenAt(id string) int64 {
	seenMu.Lock()
	defer seenMu.Unlock()
	loadSeen()
	return seen[id]
}

// favsOf lists the favourites kept here for the account's id. An anime played
// by two of its parts is two titles, and either may have the favourite.
func favsOf(favs []store.Favourite, acc string) (out []string) {
	for _, f := range favs {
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
	swapMu.RLock()
	key, sign := Current().Key, signs
	swapMu.RUnlock()
	hold := func() bool { // holdKey, for the same sign-in
		if !holdKey(key) {
			return false
		}
		if signs != sign {
			swapMu.RUnlock()
			return false
		}
		return true
	}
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

	rows, err := listRows(key)
	if err != nil {
		return 0, pullErr(key, err)
	}
	if !hold() {
		return 0, nil
	}
	seenMu.Lock()
	loadSeen()
	if err := readLost(); err != nil {
		seen = nil
		seenMu.Unlock()
		swapMu.RUnlock()
		return 0, err
	}
	if !store.Synced() {
		// An older version saved history since. Titles deleted there stay
		// deleted; the rest are read again.
		for id := range seen {
			if store.Has(id) {
				seen[id] = 1 // still known, or a cut short list would let a new item replace it
			}
		}
	}
	var ids []string
	was := map[string]int64{}
	for id, ms := range rows {
		if ms != 0 && (seen[id] != ms || unread[id]) {
			ids = append(ids, id)
			was[id] = seen[id]
		}
	}
	seenMu.Unlock()
	swapMu.RUnlock()
	slices.Sort(ids)
	read := len(ids) > 0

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
		var kacc, shows []string
		owner := map[string]string{} // imdb id: the title its kitsu entries go to
		got := map[string]bool{}     // read, and not waiting to be sent: seen
		none := map[string]bool{}    // no addon claims it
		idle := map[string]bool{}    // never played there
		for _, raw := range raws {
			r, ok := toRemote(raw)
			// One older than the list says is an old copy: read again next time.
			if r.ID != "" && r.At != 0 && r.At >= rows[r.ID]/1000 && !pending(r.ID) {
				got[r.ID] = true
				idle[r.ID] = r.LastWatched == 0 && r.VideoID == "" && r.Bits == ""
				none[r.ID] = !Syncable(r.ID) && r.Base == "" || r.Type == "series" && imdbOf(cmp.Or(r.VideoID, r.Bits)) != "" && addonID(r.ID) && !claimed(r.Type, r.ID)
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
			k, tt, ok := kitsuEp(r)
			if ok {
				// Every part of a long anime is one title here, as when played.
				if tt != "" {
					if owner[tt] == "" {
						if id := store.LocalID(tt, k.VideoID); id != tt {
							owner[tt] = id
						} else {
							owner[tt] = k.ID
						}
					}
					k.ID = owner[tt]
				}
				kitsu, kacc, shows = append(kitsu, k), append(kacc, r.ID), append(shows, tt)
				continue
			}
			r.Part = k.Part
			acc = append(acc, r.ID)
			// An anime here plays under the imdb id the account has.
			if id := store.LocalID(r.ID, r.VideoID); id != r.ID {
				r.ID, r.Source = id, source(id, r.Type)
			}
			rs = append(rs, r)
		}
		if !hold() {
			return n, nil // signed out, or on another profile, meanwhile
		}
		n += store.ApplyRemote(rs)
		// After its imdb twin, which it then takes in.
		n += store.ApplyRemote(kitsu)
		rs, acc = append(rs, kitsu...), append(acc, kacc...)
		var add []store.Favourite
		var drop []string
		for _, id := range acc {
			if pending(id) {
				delete(got, id) // changed here since it was read: read again next time
			}
		}
		kept := store.LoadFavs().Items // once: a big Library made this slow
		seenMu.Lock()
		for i, r := range rs {
			if r.Type != "movie" && r.Type != "series" && r.Type != "other" || !got[acc[i]] || seen[acc[i]] != was[acc[i]] {
				continue // changed since this was read: older than what is here
			}
			switch {
			case r.Library && !lib[acc[i]]:
				if len(favsOf(kept, acc[i])) > 0 {
					break // kept as another part of the same anime
				}
				add = append(add, store.Favourite{Name: r.Name, ID: r.ID, Type: r.Type, Source: r.Source, Base: r.Base})
			case !r.Library && lib[acc[i]]:
				drop = append(append(drop, r.ID), favsOf(kept, acc[i])...)
			}
			setLib(acc[i], r.Library)
		}
		for _, id := range chunk {
			if got[id] && seen[id] == was[id] {
				seen[id] = rows[id]
				delete(passed, id)
				delete(unread, id)
				setBare(id, idle[id], was[id])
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
			seenMu.Lock()
			seen = nil // back to what the file has: these are still to be read
			seenMu.Unlock()
			swapMu.RUnlock()
			return n, err
		}
		for i, r := range rs {
			store.NoteAlias(r.ID, acc[i])
			if strings.HasPrefix(acc[i], "tmdb:") {
				v := r.VideoID
				if v == "" && claimed(r.Type, acc[i]) {
					v = r.Bits // only ticked
				}
				if tt := imdbOf(v); tt != "" && (r.Known || r.VideoID == "") {
					store.Fold(r.ID, v)       // there under its imdb id too
					store.NoteAlias(r.ID, tt) // its history row, if it has one, won't always say so
				}
			}
		}
		for i, r := range kitsu {
			store.Fold(r.ID, shows[i]+":")
			if shows[i] != "" {
				store.NoteAlias(r.ID, shows[i]) // or one only ticked isn't found by it
			}
		}
		swapMu.RUnlock()
	}

	if !hold() {
		return n, nil
	}
	defer swapMu.RUnlock()
	store.Settle(func(id string) int64 { return rows[id] / 1000 })
	// Saved before what was read is: a kill in between would leave these
	// titles marked as read but not in history.
	if err := store.SaveSynced(); err != nil {
		return n, err
	}

	seenMu.Lock()
	defer seenMu.Unlock()
	// A title not in rows stays in seen: the account never loses items, so the
	// list was cut short, and forgetting it would let a new item replace it.
	pulled = true
	if unsynced || read || stampNo == 0 {
		h, f := store.Stamps()
		at := max(t.Unix(), stampNo+1, h+1, f+1)
		if err := store.Stamp(at); err != nil {
			return n, err
		}
		stampNo, unsynced = at, false
	}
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
	if it.unplayed() {
		r.LastWatched = 0
	}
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
	show := h.ID
	if h.Type == "movie" {
		r.Watched = s.TimesWatched > 0 // stremio leaves flaggedWatched when it's unticked
	} else {
		if tt := imdbOf(r.VideoID); tt != "" && r.Type == "series" && addonID(h.ID) && claimed(h.Type, h.ID) {
			show = tt // an addon's title with imdb episodes
		}
		r.Season, r.Episode, r.Known = episodeOf(show, r.VideoID)
		if show != h.ID && !Syncable(h.ID) && r.Known {
			// It may number them its own way, as a watch order does.
			var videos []stremio.Video
			if Episodes != nil {
				videos = Episodes(h.ID)
			}
			i := slices.IndexFunc(videos, func(v stremio.Video) bool { return v.ID == r.VideoID })
			if r.Known = i >= 0; r.Known {
				r.Season, r.Episode = videos[i].Season, videos[i].Episode
			}
		}
	}
	if imdbOf(r.Bits) != "" && addonID(h.ID) {
		r.Item = h.ID
	}
	r.NoTicks = noTicks(r.Bits)
	// 1 ms is core's "up next" marker, not a place to resume from, and
	// anything shorter than minLen is an addon's status clip.
	if (!h.Removed || h.Temp) && s.TimeOffset > 1000 && s.Duration >= minLen*1000 {
		r.Pos, r.Dur = s.TimeOffset/1000, s.Duration/1000
	} else if s.TimeOffset > 1000 && s.Duration >= minLen*1000 {
		r.OldPos, r.OldDur = s.TimeOffset/1000, s.Duration/1000
	}
	r.Played = s.TimesWatched > 0 || r.Pos > 0 ||
		r.Type == "other" && r.LastWatched > 0 && r.VideoID != "" && r.VideoID != r.ID // a library file opened there
	// Only films get timesWatched from here, so for a show it can be 0.
	r.Start = r.Type == "series" && s.TimeOffset == 1
	r.Next = !r.Played && r.Start && (!h.Removed || h.Temp)
	if r.Type == "series" && r.Known && s.TimeOffset == 0 {
		// Finished with nothing after it, as a season's last: still the current
		// one there, but not one to go on with. The last one ticked stands for
		// it, as after ticking a season here.
		if v, ep, ok := tickedFrom(r.Bits, show, r.Season, r.Episode); ok {
			r.VideoID, r.Episode, r.Watched = v, ep, true
			r.Played = r.Played || s.FlaggedWatched > 0 // else only ticked
		}
	}
	r.Idle = r.Type != "other" && r.VideoID != "" && s.TimeOffset == 0 && !r.Watched
	r.Left = r.Type == "series" && h.Removed && !h.Temp && !r.Watched
	return r, true
}

// kitsuEp reads an account's kitsu episode as the episode here, which
// carries an imdb id when the anime addon has one for it. show is that id.
func kitsuEp(r store.Remote) (_ store.Remote, show string, ok bool) {
	ticked := r.VideoID == "" && !r.NoTicks && strings.HasPrefix(r.ID, "kitsu:")
	if r.Type != "series" || Episodes == nil || !ticked && !strings.HasPrefix(r.VideoID, "kitsu:") {
		return r, "", false
	}
	videos := Episodes(r.ID)
	v, ok := fromKitsu(videos, r.VideoID)
	if !ok && r.Pos == 0 && (ticked || r.Start) {
		// Only ticked, or next is one the whole show leaves out: any of its
		// episodes says which show it is.
		v, show = laterPart(videos, r)
		if show != "" && v.ID == "" {
			store.Whole(r.ID, videos)
			r.VideoID, r.Known, r.Start, r.Next = "", false, false, false
			return r, show, true
		}
		ok = show != ""
	}
	if !ok {
		r.Part = len(videos) == 0 || videos[0].Part
		return r, "", false
	}
	store.Whole(r.ID, videos)
	r.VideoID, r.Season, r.Episode, r.Known = v.ID, v.Season, v.Episode, true
	return r, imdbOf(v.ID), true
}

// laterPart is the imdb show r's kitsu entry is in, and the first episode it
// has of that entry after r's, if any.
func laterPart(videos []stremio.Video, r store.Remote) (next stremio.Video, show string) {
	n, err := strconv.Atoi(strings.TrimPrefix(r.VideoID, r.ID+":"))
	for _, v := range videos {
		if v.KitsuID == "" || "kitsu:"+v.KitsuID != r.ID || imdbOf(v.ID) == "" {
			continue
		}
		show = imdbOf(v.ID)
		if err == nil && v.KitsuEpisode > n && (next.ID == "" || v.KitsuEpisode < next.KitsuEpisode) {
			next = v
		}
	}
	return next, show
}

// claimed reports whether an installed addon can open an addon's title.
func claimed(typ, id string) bool {
	if Claimed == nil {
		return false
	}
	base, _ := Claimed(typ, id)
	return base != ""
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
// "<show>:<episode>", which has one season, or its "<show>" alone.
func episodeOf(show, video string) (season, episode int, ok bool) {
	if video == show && Syncable(show) && source(show, "series") == "anime" {
		return 1, 1, true // the only episode of a short one
	}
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
	id = store.Whole(id, videos)
	if !noteOrder(id, videos) {
		noteSame(id, videos)
	}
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
	store.NoteNext(id, videos)
}

// noteSame has history know an addon's title whose episodes are all of one
// imdb show, as what was watched on another device came in under that.
func noteSame(id string, videos []stremio.Video) {
	if len(videos) == 0 || strings.HasPrefix(id, "tt") || Syncable(id) && source(id, "series") == "anime" {
		return
	}
	tt := imdbOf(videos[0].ID)
	if tt != "" && !slices.ContainsFunc(videos, func(v stremio.Video) bool { return imdbOf(v.ID) != tt }) {
		store.NoteSame(id, tt)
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
		seen[id] = 1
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
	who := Current()
	key := who.Key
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
	if Current().Key != key {
		mu.Unlock()
		return 0, sent, ErrSession // someone else's now, and so is what waits
	}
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
	out, err = upload(who, titles, videos, before, whole)
	return in, out + sent, err
}
