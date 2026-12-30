package account

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Upload sends this device's history and favourites to the account, for a
// first sign-in. Nothing there is taken away: watched episodes are added to,
// favourites join the Library, and a title watched later there keeps its
// resume point. videos gives a series' episode list.
// It reports how many titles went up. One whose episode list didn't load
// stays for the next time, as it would look sent without its ticks.
func Upload(titles []store.Local, videos func(store.Local) []stremio.Video) (int, error) {
	return upload(Current(), titles, videos, nil, false)
}

// upload is Upload, sending too what changed here since before, the account
// as last synced, where the account has changed later still. whole is before
// being all of the account, so a title not in it was new to it. who is the
// account it is for, whoever signs in meanwhile.
func upload(who Session, titles []store.Local, videos func(store.Local) []stremio.Video, before map[string]int64, whole bool) (int, error) {
	key := who.Key
	if key == "" || Current().Key != key {
		return 0, nil
	}
	if expired.Load() {
		return 0, ErrSession
	}
	rows, err := listRows(key)
	if err != nil {
		return 0, pullErr(key, err)
	}
	kitsu := Kitsu.Load()
	var parts, todo []part
	for _, l := range titles {
		if !who.mine(l) || l.Type == "other" && !l.Fav { // another account's, or a library's files: they go up as played
			continue
		}
		for _, p := range partsOf(l, videos) {
			if Handles(l.Type, p.acc) {
				parts = append(parts, p)
			}
		}
	}
	seenMu.Lock()
	loadSeen()
	for _, l := range parts {
		id := l.acc
		ms, has := rows[id]
		if l.Fav && !lib[id] && slices.ContainsFunc(l.also, func(x string) bool { return lib[x] }) {
			l.Fav = false // there under another of its items: once is enough
		}
		ticks := (l.MovieWatched || len(l.Watched) > 0) && (!l.Synced || len(l.Unsent) > 0)
		pos := l.Pos > 0 && !l.Synced // the account's may never have been played
		l.wiped = !has && l.Synced && before != nil && slices.ContainsFunc(l.also, func(x string) bool { return seen[x] != 0 && cleared[x] })
		if !l.wiped && (!has || ms < l.At*1000) || l.Synced && len(l.Unsent) > 0 || l.Fav && !lib[id] || before == nil && (ticks || pos) || (whole || l.wiped || before[id] != 0) && l.At*1000 > l.synced(before) {
			todo = append(todo, l)
		}
	}
	seenMu.Unlock()

	n, left := 0, 0
	built := map[string]bool{}
	send := func(chunk []part) error {
		// Read before the items: slow lists would leave time for another
		// device's change to be written over.
		lists := map[string][]stremio.Video{}
		for _, l := range chunk {
			if _, ok := lists[l.ID]; !ok && l.Type == "series" && (len(l.Watched) > 0 || l.Pos > 0) {
				lists[l.ID] = videos(l.Local)
			}
		}
		videos := func(l store.Local) []stremio.Video { return lists[l.ID] }
		writeMu.Lock()
		defer writeMu.Unlock()
		ids := make([]string, len(chunk))
		for i, l := range chunk {
			ids[i] = l.acc
		}
		raws, err := getItems(key, ids)
		if err != nil {
			return pullErr(key, err)
		}
		if Kitsu.Load() != kitsu {
			return errAnimeSet // the ids are the other kind's
		}
		have := map[string][]byte{}
		for _, raw := range raws {
			var h itemHead
			if json.Unmarshal(raw, &h) == nil {
				have[h.ID] = raw
			}
		}
		put := map[string]json.RawMessage{}
		var up []part // with signed-out changes, and since when each went
		var sinces []int64
		at := now()
		still := map[string]store.Local{}
		for _, l := range store.LocalTitles() {
			still[l.ID] = l
		}
		for _, l := range chunk {
			if l.Listed && !l.keep(still) {
				continue
			}
			id := l.acc
			out := l.Synced && (before == nil && l.Out > 0 || before[id] != 0 && len(l.Unsent) > 0)
			if out {
				after := rows[id]
				if before != nil {
					after = l.synced(before)
				}
				l.unsent(after / 1000)
			}
			since := int64(math.MaxInt64) // not synced since signing in: the account's newer copy wins
			switch {
			case out:
				since = 1 // all that is left of it
			case before[id] != 0 || l.wiped:
				since = l.synced(before)
			case built[id] || before == nil && !l.Synced || whole:
				since = 0 // never synced, or another part of the same anime went first
			case before == nil && rows[id] != 0 && rows[id] < l.At*1000:
				since = l.synced(rows) // what went up before that may be unticked there
			}
			if _, has := rows[id]; have[id] == nil && (has || hasTitle(key, id)) {
				left++ // a new item would replace the account's
				continue
			}
			if !built[id] && oldCopy(id, have[id], rows) {
				left++ // so would an old copy
				continue
			}
			if l.rest && have[id] == nil {
				l.LastWatched = l.At
			}
			b, err := uploadItem(have[id], id, l.Local, videos, at, since)
			switch {
			case err != nil:
				left++
			case b != nil:
				have[id], put[id], built[id] = b, b, true
				if l.Fav {
					store.NoteFav(l.ID, id)
				}
			}
			if err == nil && len(l.Unsent) > 0 {
				up, sinces = append(up, l), append(sinces, since)
			}
		}
		if len(put) == 0 {
			noteSent(key, up, sinces)
			return nil
		}
		out := make([]json.RawMessage, 0, len(put))
		for _, b := range put {
			out = append(out, b)
		}
		if err := putItems(key, out, raws); err != nil {
			return pullErr(key, err)
		}
		noteSent(key, up, sinces)
		n += len(out)
		return nil
	}
	for len(todo) > 0 {
		chunk := todo[:min(batch, len(todo))]
		todo = todo[len(chunk):]
		if err := send(chunk); err != nil {
			return n, err
		}
	}
	if left > 0 {
		return n, fmt.Errorf("sent %d titles, %d not: their episodes or stremio's copy didn't load", n, left)
	}
	return n, nil
}

// part is a title, or what it has of one of its account items.
type part struct {
	store.Local
	acc   string   // the account's id
	rest  bool     // another of the title's items was played last
	also  []string // the title's other items there
	wiped bool     // new there, after another item was cleared: what is older stays off
}

// keep leaves out what was deleted or unticked here since l was listed. It
// reports whether anything is left.
func (l *part) keep(still map[string]store.Local) bool {
	now, ok := still[l.ID]
	if !ok {
		now = still[store.LocalID(l.ID, "")] // taken in by its anime, or gone
	}
	l.Fav = l.Fav && now.Fav
	l.MovieWatched = l.MovieWatched && now.MovieWatched
	if now.Pos == 0 {
		l.Pos = 0
	}
	var eps [][2]int
	var at []int64
	for i, se := range l.Watched {
		if slices.Contains(now.Watched, se) {
			eps, at = append(eps, se), append(at, l.WatchedAt[i])
		}
	}
	l.Watched, l.WatchedAt = eps, at
	return now.ID != "" && (l.Fav || l.MovieWatched || l.Pos > 0 || l.Done || len(eps) > 0)
}

// unsent leaves only what changed here signed out of the account and never
// went up, and what changed after the given time, in seconds.
func (l *part) unsent(after int64) {
	var eps [][2]int
	var at []int64
	var last int64
	for i, se := range l.Watched {
		t, ok := l.Unsent[se]
		if !ok && l.WatchedAt[i] > after {
			t, ok = l.WatchedAt[i], true
		}
		if ok {
			eps, at = append(eps, se), append(at, l.WatchedAt[i])
			last = max(last, t)
		}
	}
	l.Watched, l.WatchedAt = eps, at
	t, ok := l.Unsent[[2]int{l.Season, l.Episode}]
	l.MovieWatched = l.MovieWatched && (ok || l.MovieAt > after)
	switch {
	case ok:
		last = max(last, t)
	case l.At > after:
		last = l.At
	default:
		l.LastWatched, l.Pos, l.Done = 0, 0, false
	}
	l.At = cmp.Or(last, l.At)
}

// noteSent has history know which signed-out changes went up.
func noteSent(key string, ps []part, since []int64) {
	if !holdKey(key) {
		return
	}
	defer swapMu.RUnlock()
	n := 0
	for i, l := range ps {
		eps := map[[2]int]int64{}
		for _, se := range append(slices.Clip(l.Watched), [2]int{l.Season, l.Episode}) {
			if t, ok := l.Unsent[se]; ok && t*1000 > since[i] {
				eps[se] = t
			}
		}
		if len(eps) > 0 {
			store.Sent(l.ID, eps)
			n++
		}
	}
	if n > 0 {
		store.FlushHistory() // or a crash would have them go again
	}
}

// synced is when any of the title's items was last synced: a tick read from
// one carries that item's time.
func (p part) synced(before map[string]int64) int64 {
	ms := before[p.acc]
	for _, id := range p.also {
		ms = max(ms, before[id])
	}
	return ms
}

// partsOf splits an anime that goes under kitsu ids: each kitsu entry is an item of
// its own there, and what has none goes to the imdb one.
func partsOf(l store.Local, videos func(store.Local) []stremio.Video) []part {
	own := part{Local: l, acc: forAccount(Track{ShowID: l.ID, VideoID: l.ID}).ShowID, also: append(store.Aliases(l.ID), l.ID)}
	isKitsu := func(id string) bool { return strings.HasPrefix(id, "kitsu:") }
	if l.Type != "series" || l.Own || !isKitsu(l.ID) && l.Source != "anime" && !slices.ContainsFunc(own.also, isKitsu) || !onKitsu(Track{ShowID: l.ID, VideoID: l.ID}) {
		return []part{own}
	}
	accOf := map[[2]int]string{}
	for _, v := range videos(l) {
		switch {
		case v.KitsuID != "" && v.KitsuEpisode > 0:
			accOf[[2]int{v.Season, v.Episode}] = "kitsu:" + v.KitsuID
		case imdbOf(v.ID) != "":
			accOf[[2]int{v.Season, v.Episode}] = imdbOf(v.ID)
		}
	}
	cur := cmp.Or(accOf[[2]int{l.Season, l.Episode}], own.acc)
	ids := []string{own.acc}
	by := map[string]*part{}
	get := func(id string) *part {
		if by[id] == nil {
			p := &part{Local: l, acc: id, rest: id != cur, also: own.also}
			p.Fav = l.Fav && id == own.acc
			p.Watched, p.WatchedAt = nil, nil
			if p.rest {
				p.At, p.LastWatched, p.Season, p.Episode, p.Pos, p.Dur, p.Done = 0, 0, 0, 0, 0, 0, false
			}
			if by[id] = p; id != own.acc {
				ids = append(ids, id)
			}
		}
		return by[id]
	}
	get(own.acc)
	get(cur)
	for i, se := range l.Watched {
		var at int64
		if i < len(l.WatchedAt) {
			at = l.WatchedAt[i]
		}
		p := get(cmp.Or(accOf[se], own.acc))
		p.Watched, p.WatchedAt = append(p.Watched, se), append(p.WatchedAt, at)
		p.At = max(p.At, at)
	}
	out := make([]part, len(ids))
	for i, id := range ids {
		out[i] = *by[id]
		for _, x := range ids {
			if x != id {
				out[i].also = append(slices.Clip(out[i].also), x)
			}
		}
	}
	return out
}

// watchedAfter is l's episodes watched here after t.
func watchedAfter(l store.Local, t int64) (out [][2]int) {
	for i, se := range l.Watched {
		if i < len(l.WatchedAt) && l.WatchedAt[i] > t {
			out = append(out, se)
		}
	}
	return out
}

var errAnimeSet = errors.New("the anime setting changed, sync again")

var errNoEpisodes = errors.New("no episode list")

// uploadItem is the account's item with what l has put on top, nil when that
// changes nothing. On an item newer than l only what changed here after
// since, in milliseconds, is added.
func uploadItem(raw []byte, id string, l store.Local, videos func(store.Local) []stremio.Video, at time.Time, since int64) (b []byte, err error) {
	if raw == nil && !l.Fav && !l.MovieWatched && len(l.Watched) == 0 && l.Pos == 0 {
		return nil, nil // nothing worth sending
	}
	t := Track{ShowID: id, VideoID: id, Name: l.Name, Type: l.Type}
	if l.Type == "other" && Claimed != nil {
		if _, kind := Claimed(l.Type, id); kind != "" {
			t.Type = kind
		}
	}
	it, err := parseItem(raw, t, at)
	if err != nil {
		return nil, err
	}
	head, st := it.head, it.st
	if l.Fav {
		it.head.Removed, it.head.Temp = false, false
	}
	if since > 0 && since < math.MaxInt64 {
		// Synced before: older ticks went up then, and may be unticked there since.
		l.Watched = watchedAfter(l, since/1000)
		l.MovieWatched = l.MovieWatched && (l.MovieAt == 0 || l.MovieAt > since/1000)
	}
	if raw != nil { // nothing changed, such as another part of the same anime: not sent
		defer func() {
			h := it.head
			h.MTime, h.Hints = head.MTime, head.Hints // encode fills these
			if l.ByHand && l.Type == "series" && len(l.Watched) == 0 {
				st.LastWatched = it.st.LastWatched // a tick or untick sent before: its date alone isn't worth sending
			}
			if reflect.DeepEqual(head, h) && reflect.DeepEqual(st, it.st) {
				b = nil
			}
		}()
	}
	// The item as read, not the list before it: it may have changed since.
	resume := true
	// As last synced, from another of the title's items: that one has it.
	same := since > 0 && since < math.MaxInt64 && l.At <= since/1000
	if m, err := time.Parse(time.RFC3339, it.head.MTime); raw != nil && err == nil && (same || m.Unix() >= l.At) {
		if l.At > since/1000 {
			// Changed on both sides: ticks add up, the last one played resumes.
			// Never synced and no telling when it was watched: the account's stays.
			lw := unix(deref(it.st.LastWatched))
			resume = l.At > lw && (lw > 0 || since > 0) || it.unplayed()
		} else {
			resume = false
			l.Watched, l.MovieWatched = nil, false
		}
		if !resume {
			l.Pos, l.Done, l.LastWatched = 0, false, 0
		}
	}
	today := at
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
		if l.Done {
			s.TimeOffset = 0
		}
		if l.Pos > 0 {
			it.resume(id, l.Pos, l.Dur)
		}
		return it.encode(at)
	}

	if len(l.Watched) > 0 || l.Pos > 0 {
		if t.Videos = videos(l); len(t.Videos) == 0 || l.ID != id && strings.HasPrefix(id, "tt") && partOnly("", id, t.Videos) {
			return nil, errNoEpisodes
		}
		if l.Part && !t.Videos[0].Part {
			return nil, errNoEpisodes // numbered as another list: see store.Whole
		}
	}
	byEp := map[[2]int]string{}
	for _, v := range t.Videos {
		byEp[[2]int{v.Season, v.Episode}] = v.ID
	}
	if k := stremio.KitsuIDOf(l.ID); l.Own && slices.ContainsFunc(t.Videos, func(v stremio.Video) bool { return v.KitsuID == k }) {
		clear(byEp) // the list is the whole show's
		for _, v := range t.Videos {
			if v.KitsuID == k && v.KitsuEpisode > 0 {
				byEp[[2]int{1, v.KitsuEpisode}] = v.ID
			}
		}
	}
	if k, ok := strings.CutPrefix(id, "kitsu:"); ok {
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
	cur := byEp[[2]int{l.Season, l.Episode}]
	if l.Done && cur != "" && it.video() == cur && s.TimeOffset > 1 {
		// Finished here: the account still had it part way through.
		s.TimeOffset = 0
		if next := it.firstUnwatched(t, cur, today); next != "" {
			it.moveTo(next)
			s.TimeOffset = 1
		}
	}
	if cur != "" && l.Pos > 0 {
		it.resume(cur, l.Pos, l.Dur)
	}
	return it.encode(at)
}

// resume puts the place at pos of dur seconds in video. One it has already
// doesn't bring back a title taken out of the Library since.
func (it *item) resume(video string, pos, dur float64) {
	s := &it.st
	if it.video() != video {
		it.moveTo(video)
	} else if math.Abs(s.TimeOffset-pos*1000) < 1000 {
		return
	}
	s.TimeOffset, s.Duration = pos*1000, dur*1000
	it.head.Temp = it.head.Temp || it.head.Removed
}
