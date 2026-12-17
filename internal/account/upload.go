package account

import (
	"encoding/json"
	"strings"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Upload sends this device's history and favourites to the account, for a
// first sign-in. A title goes up only where the account has it older or
// not at all, and nothing there is taken away: watched episodes are added
// to, favourites join the Library. videos gives a series' episode list.
// It reports how many titles went up.
func Upload(titles []store.Local, videos func(store.Local) []stremio.Video) (int, error) {
	key := Current().Key
	if !signedIn() {
		return 0, nil
	}
	rows, err := metaRows(key)
	if err != nil {
		return 0, pullErr(err)
	}
	seenMu.Lock()
	loadSeen()
	var todo []store.Local
	acc := map[string]string{} // local id: the account's
	for _, l := range titles {
		if !Mine(l) {
			continue // another account's
		}
		id := forAccount(Track{ShowID: l.ID, VideoID: l.ID}).ShowID
		if !Syncable(id) {
			continue
		}
		acc[l.ID] = id
		ms, has := rows[id]
		if !has || ms < l.At*1000 || l.Fav && !lib[id] {
			todo = append(todo, l)
		}
	}
	seenMu.Unlock()

	n := 0
	for len(todo) > 0 {
		chunk := todo[:min(batch, len(todo))]
		todo = todo[len(chunk):]
		ids := make([]string, len(chunk))
		for i, l := range chunk {
			ids[i] = acc[l.ID]
		}
		raws, err := getItems(key, ids)
		if err != nil {
			return n, pullErr(err)
		}
		have := map[string][]byte{}
		for _, raw := range raws {
			var h itemHead
			if json.Unmarshal(raw, &h) == nil {
				have[h.ID] = raw
			}
		}
		var out []json.RawMessage
		at := now()
		for _, l := range chunk {
			b, err := uploadItem(have[acc[l.ID]], rows[acc[l.ID]], acc[l.ID], l, videos, at)
			if err == nil && b != nil {
				out = append(out, b)
			}
		}
		if len(out) == 0 {
			continue
		}
		if err := putItems(key, out); err != nil {
			return n, pullErr(err)
		}
		n += len(out)
	}
	return n, nil
}

func uploadItem(raw []byte, ms int64, id string, l store.Local, videos func(store.Local) []stremio.Video, at time.Time) ([]byte, error) {
	if raw == nil && !l.Fav && !l.MovieWatched && len(l.Watched) == 0 && l.Pos == 0 {
		return nil, nil // nothing worth sending
	}
	t := Track{ShowID: id, VideoID: id, Name: l.Name, Type: l.Type}
	it, err := parseItem(raw, t, at)
	if err != nil {
		return nil, err
	}
	if l.Fav {
		it.head.Removed, it.head.Temp = false, false
	}
	if raw != nil && ms >= l.At*1000 {
		return it.encode(at) // only the Library changes
	}
	// Stamped when it happened here: Continue Watching is ordered by it.
	if l.At > 0 && l.At < at.Unix() {
		at = time.Unix(l.At, 0)
	}
	s := &it.st
	if lw := time.Unix(l.LastWatched, 0); l.LastWatched > 0 {
		if old, err := time.Parse(time.RFC3339, deref(s.LastWatched)); err != nil || lw.After(old) {
			s.LastWatched = str(stamp(lw))
		}
	}
	if l.Type == "movie" {
		if l.MovieWatched && s.TimesWatched == 0 {
			s.TimesWatched, s.FlaggedWatched = 1, 1
		}
		if l.Pos > 0 {
			if it.video() != id {
				it.moveTo(id)
			}
			s.TimeOffset, s.Duration = l.Pos*1000, l.Dur*1000
			it.head.Temp = it.head.Temp || it.head.Removed
		}
		return it.encode(at)
	}

	if len(l.Watched) > 0 || l.Pos > 0 {
		t.Videos = videos(l)
	}
	byEp := map[[2]int]string{}
	for _, v := range t.Videos {
		byEp[[2]int{v.Season, v.Episode}] = v.ID
	}
	if k, ok := strings.CutPrefix(id, "kitsu:"); ok && Kitsu.Load() {
		if vs, m := asKitsu(t.Videos, k); len(vs) > 0 {
			for se, v := range byEp {
				byEp[se] = m[v] // "" for another kitsu entry's episodes
			}
			t.Videos = vs
		}
	}
	var ids []string
	for _, se := range l.Watched {
		if id := byEp[se]; id != "" {
			ids = append(ids, id)
		}
	}
	it.setBits(t, ids, true) // adds to what the account has: never unmarks
	if cur := byEp[[2]int{l.Season, l.Episode}]; cur != "" && l.Pos > 0 {
		if it.video() != cur {
			it.moveTo(cur)
		}
		s.TimeOffset, s.Duration = l.Pos*1000, l.Dur*1000
		it.head.Temp = it.head.Temp || it.head.Removed
	}
	return it.encode(at)
}
