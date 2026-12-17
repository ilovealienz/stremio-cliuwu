package account

import (
	"encoding/json"
	"errors"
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
	pullMu   sync.Mutex // one pull at a time
	lastPull time.Time

	seenMu sync.Mutex
	seen   map[string]int64 // item id: _mtime in ms when last read or sent
	lib    map[string]bool  // ids in the account's Library, as last known
)

func seenFile() string { return filepath.Join(store.StateDir(), "account-sync.json") }

type syncState struct {
	Seen map[string]int64 `json:"seen"`
	Lib  []string         `json:"lib,omitempty"`
}

func loadSeen() {
	if seen != nil {
		return
	}
	var st syncState
	if b, err := os.ReadFile(seenFile()); err == nil {
		json.Unmarshal(b, &st)
	}
	seen = st.Seen
	if seen == nil {
		seen = map[string]int64{}
	}
	lib = map[string]bool{}
	for _, id := range st.Lib {
		lib[id] = true
	}
}

func saveSeen() error {
	st := syncState{Seen: seen}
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

// forgetSeen starts over, for a new sign-in.
func forgetSeen() {
	seenMu.Lock()
	seen = nil
	os.Remove(seenFile())
	seenMu.Unlock()
	pullMu.Lock()
	lastPull = time.Time{}
	pullMu.Unlock()
}

// sent notes our own pushes, so the next pull doesn't read them back.
func sent(items []json.RawMessage) {
	seenMu.Lock()
	defer seenMu.Unlock()
	loadSeen()
	for _, raw := range items {
		var h itemHead
		if json.Unmarshal(raw, &h) != nil {
			continue
		}
		if t, err := time.Parse(time.RFC3339, h.MTime); err == nil {
			seen[h.ID] = t.UnixMilli()
		}
		setLib(h.ID, !h.Removed)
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
	return pull(force)
}

func pull(force bool) (int, error) {
	if !signedIn() || playing() {
		return 0, nil
	}
	pullMu.Lock()
	defer pullMu.Unlock()
	t := now()
	if !force && t.Sub(lastPull) < pullEvery {
		return 0, nil
	}
	lastPull = t

	key := Current().Key
	rows, err := metaRows(key)
	if err != nil {
		return 0, pullErr(err)
	}
	seenMu.Lock()
	loadSeen()
	var ids []string
	for id, ms := range rows {
		if seen[id] != ms {
			ids = append(ids, id)
		}
	}
	seenMu.Unlock()
	slices.Sort(ids)

	n := 0
	for len(ids) > 0 {
		chunk := ids[:min(batch, len(ids))]
		ids = ids[len(chunk):]
		raws, err := getItems(key, chunk)
		if err != nil {
			return n, pullErr(err)
		}
		rs := make([]store.Remote, 0, len(raws))
		var acc []string // the account's id for each of rs
		var kitsu []store.Remote
		var kacc []string
		owner := map[string]string{} // imdb id: the title its kitsu entries go to
		for _, raw := range raws {
			r, ok := toRemote(raw)
			if !ok || pending(r.ID) {
				continue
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
		n += store.ApplyRemote(rs)
		// After its imdb twin, which it then takes in.
		n += store.ApplyRemote(kitsu)
		rs, acc = append(rs, kitsu...), append(acc, kacc...)
		var add []store.Favourite
		var drop []string
		seenMu.Lock()
		for i, r := range rs {
			if r.Type != "movie" && r.Type != "series" {
				continue
			}
			switch {
			case r.Library && !lib[acc[i]]:
				add = append(add, store.Favourite{Name: r.Name, ID: r.ID, Type: r.Type, Source: r.Source})
			case !r.Library && lib[acc[i]]:
				drop = append(drop, r.ID)
			}
			setLib(acc[i], r.Library)
		}
		for _, id := range chunk {
			seen[id] = rows[id]
		}
		seenMu.Unlock()
		// A title here kept as two account items stays a favourite while
		// either is in the Library.
		drop = slices.DeleteFunc(drop, func(id string) bool {
			seenMu.Lock()
			defer seenMu.Unlock()
			return lib[id] || slices.ContainsFunc(store.Aliases(id), func(a string) bool { return lib[a] })
		})
		n += store.SyncFavs(add, drop)
		for i, r := range rs {
			store.NoteAlias(r.ID, acc[i])
		}
		for _, r := range kitsu {
			store.Fold(r.ID, r.VideoID)
		}
	}

	seenMu.Lock()
	defer seenMu.Unlock()
	for id := range seen {
		if _, ok := rows[id]; !ok {
			delete(seen, id)
			delete(lib, id)
		}
	}
	return n, saveSeen()
}

// pullErr says once that the sign-in has expired. Other failures stay
// quiet: the next pull tries again.
func pullErr(err error) error {
	if errors.Is(err, ErrSession) && !expired.Swap(true) {
		report(err)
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
	r := store.Remote{ID: h.ID, Name: h.Name, Type: h.Type, At: unix(h.MTime), Library: !h.Removed,
		LastWatched: unix(deref(s.LastWatched)), VideoID: it.video(), Bits: deref(s.Watched)}
	if h.ID == "" || r.At == 0 {
		return r, false
	}
	r.Source = source(h.ID, h.Type)
	if h.Type == "movie" {
		r.Watched = s.TimesWatched > 0 || s.FlaggedWatched > 0
	} else {
		r.Season, r.Episode, r.Known = episodeOf(h.ID, r.VideoID)
	}
	// 1 ms is core's "up next" marker, not a place to resume from, and
	// anything shorter than minLen is an addon's status clip.
	if (!h.Removed || h.Temp) && s.TimeOffset > 1000 && s.Duration >= minLen*1000 {
		r.Pos, r.Dur = s.TimeOffset/1000, s.Duration/1000
	}
	r.Played = s.TimesWatched > 0 || r.Pos > 0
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
	if found && !two && source(show, "series") == "anime" {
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
		if v := byID[vid]; v.Episode > 0 {
			out[[2]int{v.Season, v.Episode}] = w[i]
		}
	}
	return out
}

// PullNow pulls whatever the setting, for a fresh sign-in.
func PullNow() (int, error) { return pull(true) }

// SyncNow sends up marks made since, pulls the account in, then sends up
// what is newer here. It is the only sync there is with Manual on. It
// reports titles in and out.
func SyncNow(titles []store.Local, videos func(store.Local) []stremio.Video) (in, out int, err error) {
	mu.Lock()
	for i := range marks {
		marks[i].at = time.Time{} // a failed try's wait is over: asked again
	}
	queued := len(marks)
	mu.Unlock()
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
	out, err = Upload(titles, videos)
	return in, out + sent, err
}
