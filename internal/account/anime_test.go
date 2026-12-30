package account

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// partsThere is an anime the account has played as two kitsu items: all of
// the first entry, and the first episode of the second.
func partsThere(t *testing.T) (f *fakeAPI, tt, a, b string, tr Track) {
	t.Helper()
	f = setup(t)
	runs++
	tt, a, b = fmt.Sprintf("tt76%d", runs), fmt.Sprintf("76%d", runs), fmt.Sprintf("77%d", runs)
	vs := cours(tt, a, b)
	Episodes = func(string) []stremio.Video { return vs }
	t.Cleanup(func() { Episodes = nil })
	for k, w := range map[string][]bool{a: {true, true, true}, b: {true, false, false, false}} {
		ks, _ := asKitsu(vs, k)
		field := encodeWatched(w, episodeIDs(ks))
		f.items["kitsu:"+k] = accItem("kitsu:"+k, "series", "2026-12-16T10:00:00.000Z",
			`{"lastWatched":"2026-12-16T10:00:00.000Z","timesWatched":1,"video_id":"kitsu:`+k+`:1","watched":"`+field+`"}`)
	}
	if _, err := Pull(true); err != nil {
		t.Fatal(err)
	}
	id := store.LocalID(tt, "")
	ApplyBits(id, vs)
	return f, tt, a, b, Track{ShowID: id, VideoID: tt + ":2:2", Name: "AoT", Type: "series", Videos: vs, Next: tt + ":2:3"}
}

// With the setting on imdb, an anime the account has under kitsu ids goes on
// there: no second copy.
func TestAnimeStaysOnItsKitsuItems(t *testing.T) {
	animeStays(t, false)
}

// The same opened from the anime catalog: the addon answers with the whole
// show, under its imdb id.
func TestWholeAnimeStaysOnItsKitsuItems(t *testing.T) {
	animeStays(t, true)
}

func animeStays(t *testing.T, whole bool) {
	f, tt, a, b, tr := partsThere(t)
	if whole {
		tr.ShowID = tt
	}
	if _, _, err := SyncNow(store.LocalTitles(), func(store.Local) []stremio.Video { return tr.Videos }); err != nil {
		t.Fatal(err)
	}
	if f.items[tt] != nil {
		t.Error("sync now made an imdb copy")
	}
	Progress(tr, 300, 1440, true)
	Mark(tr, []string{tt + ":2:2"}, true)
	Mark(tr, []string{tt + ":1:2"}, false)
	Flush(2 * time.Second)
	if f.items[tt] != nil {
		t.Error("playing made an imdb copy")
	}
	if w := bitsOf(t, f, "kitsu:"+a, 3); !w[0] || w[1] || !w[2] {
		t.Errorf("first entry = %v", w)
	}
	if w := bitsOf(t, f, "kitsu:"+b, 4); !w[0] || !w[1] {
		t.Errorf("second entry = %v", w)
	}
	forgetSeen(false) // as after a restart
	if got := forAccount(tr).ShowID; got != "kitsu:"+b {
		t.Errorf("after a restart it goes to %s", got)
	}
}

// Only in the Library there under its kitsu id, it still goes by the setting.
func TestAnimeOnlyInLibraryGoesByImdb(t *testing.T) {
	f := setup(t)
	runs++
	tt, a := fmt.Sprintf("tt78%d", runs), fmt.Sprintf("78%d", runs)
	f.items["kitsu:"+a] = json.RawMessage(`{"_id":"kitsu:` + a + `","name":"AoT","type":"series","removed":false,"temp":false,"_ctime":"2026-12-16T10:00:00.000Z","_mtime":"2026-12-16T10:00:00.000Z","state":{"lastWatched":"2026-12-16T10:00:00.000Z"}}`)
	if _, err := Pull(true); err != nil {
		t.Fatal(err)
	}
	tr := Track{ShowID: "kitsu:" + a, VideoID: tt + ":1:1", Name: "AoT", Type: "series", Videos: cours(tt, a, a+"0")}
	for range 2 {
		if got := forAccount(tr).ShowID; got != tt {
			t.Errorf("goes to %s", got)
		}
		forgetSeen(false)
	}
}

// An untick or a delete reaches both copies of an anime the account has twice,
// whichever the setting. Left on one, it would come back.
func TestUntickReachesBothCopies(t *testing.T) {
	for i := range 4 {
		kitsu := i%2 == 1
		f, tt, a, b, tr := partsThere(t)
		if i > 1 {
			tr.ShowID = tt // as the addon names the whole show
		}
		ids := episodeIDs(tr.Videos)
		f.mu.Lock()
		f.items[tt] = accItem(tt, "series", "2026-12-16T11:00:00.000Z", `{"lastWatched":"2026-12-16T11:00:00.000Z","timesWatched":1,"video_id":"`+tt+`:2:2","timeOffset":1,"watched":"`+
			encodeWatched([]bool{true, true, true, true, false, false}, ids)+`"}`)
		f.mu.Unlock()
		if _, err := Pull(true); err != nil {
			t.Fatal(err)
		}
		Kitsu.Store(kitsu)
		t.Cleanup(func() { Kitsu.Store(false) })
		Mark(tr, []string{tt + ":1:2"}, false)
		Forget(tr, []string{tt + ":2:1"})
		Flush(2 * time.Second)
		if w := bitsOf(t, f, "kitsu:"+a, 3); !w[0] || w[1] || !w[2] {
			t.Errorf("%d, kitsu %v: first entry = %v", i, kitsu, w)
		}
		if w := bitsOf(t, f, "kitsu:"+b, 4); w[0] {
			t.Errorf("%d, kitsu %v: second entry = %v", i, kitsu, w)
		}
		w, _ := decodeWatched(deref(f.state(tt).Watched), ids)
		if len(w) != 6 || !w[0] || w[1] || !w[2] || w[3] {
			t.Errorf("%d, kitsu %v: imdb item = %v", i, kitsu, w)
		}
		n := f.putCount()
		Mark(tr, []string{tt + ":2:3"}, false)
		Flush(2 * time.Second)
		if n = f.putCount() - n; n > 1 {
			t.Errorf("%d, kitsu %v: %d writes to untick what no copy has", i, kitsu, n)
		}
	}
}

// Two entries of one season, the first only ticked: on another device both
// show in the one title, whichever comes first and whatever opens it.
func TestTickedPartShowsOnAnotherDevice(t *testing.T) {
	for i := range 2 {
		f := setup(t)
		runs++
		// The account answers in the order of the ids.
		tt, a, b := fmt.Sprintf("tt79%d", runs), fmt.Sprintf("79%d%d", i, runs), fmt.Sprintf("79%d%d", 1-i, runs)
		vs := cours(tt, a, b)
		Episodes = func(string) []stremio.Video { return vs }
		t.Cleanup(func() { Episodes = nil })
		field := func(k string, w ...bool) string {
			ks, _ := asKitsu(vs, k)
			return encodeWatched(w, episodeIDs(ks))
		}
		f.items["kitsu:"+a] = accItem("kitsu:"+a, "series", "2026-12-16T10:00:00.000Z",
			`{"lastWatched":"2021-12-16T10:00:00.000Z","video_id":null,"watched":"`+field(a, true, true, true)+`"}`)
		f.items["kitsu:"+b] = accItem("kitsu:"+b, "series", "2026-12-16T10:00:00.000Z",
			`{"lastWatched":"2026-12-16T10:00:00.000Z","video_id":"kitsu:`+b+`:3","timeOffset":1,"watched":"`+field(b, true, true, false, false)+`"}`)
		if _, err := Pull(true); err != nil {
			t.Fatal(err)
		}
		ApplyBits(tt, vs)
		st := store.EpisodeStates(tt)
		for _, se := range [][2]int{{1, 1}, {1, 2}, {1, 3}, {2, 1}, {2, 2}} {
			if !st[se].Watched {
				t.Errorf("%d: %v isn't ticked", i, se)
			}
		}
		if st[[2]int{2, 3}].Watched || len(st) > 6 {
			t.Errorf("%d: %v", i, st)
		}
		n := 0
		for _, l := range store.LocalTitles() {
			if l.ID == tt || l.ID == "kitsu:"+a || l.ID == "kitsu:"+b {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%d: %d titles", i, n)
		}
	}
}

// An anime the account has twice, ticked under the imdb id and played under a
// kitsu one, its history cleared on another device: sync now doesn't send the
// old ticks to a new item, only one made since.
func TestClearedAnimeStaysClearedOnSyncNow(t *testing.T) {
	f := setup(t)
	store.SetOwner(Current().Tag())
	t.Cleanup(func() { store.SetOwner("") })
	runs++
	tt, a, b := fmt.Sprintf("tt73%d", runs), fmt.Sprintf("73%d", runs), fmt.Sprintf("74%d", runs)
	vs := cours(tt, a, b)
	Episodes = func(string) []stremio.Video { return vs }
	t.Cleanup(func() { Episodes = nil })
	var ids []string
	ticks := []bool{}
	for _, v := range vs {
		if imdbOf(v.ID) != "" {
			ids, ticks = append(ids, v.ID), append(ticks, v.Season == 2)
		}
	}
	f.items[tt] = accItem(tt, "series", "2026-12-16T10:00:00.000Z", `{"watched":"`+encodeWatched(ticks, ids)+`"}`)
	played := `{"lastWatched":"2026-12-16T10:00:01.000Z","timesWatched":%d,"timeOffset":%d,"duration":1440000,"video_id":"kitsu:` + a + `:2"}`
	f.items["kitsu:"+a] = accItem("kitsu:"+a, "series", "2026-12-16T10:00:01.000Z", fmt.Sprintf(played, 1, 1))
	pullAll(t)
	id := store.KeptAs(tt)
	ApplyBits(id, vs)
	if !store.EpisodeStates(id)[[2]int{2, 1}].Watched {
		t.Fatal("not ticked")
	}
	f.items[tt] = accItem(tt, "series", "2026-12-16T11:00:00.000Z", `{}`)
	f.items["kitsu:"+a] = accItem("kitsu:"+a, "series", "2026-12-16T11:00:00.000Z", fmt.Sprintf(played, 0, 0))
	sync := func() {
		t.Helper()
		if _, _, err := SyncNow(store.LocalTitles(), func(store.Local) []stremio.Video { return vs }); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	sync()
	if f.items["kitsu:"+b] != nil {
		t.Errorf("sent again: %s", f.items["kitsu:"+b])
	}
	store.SetWatchedByEpisode(store.HistoryEntry{ID: id, Type: "series", Season: 2, Episode: 2, VideoID: tt + ":2:2"}, true)
	sync()
	if f.items["kitsu:"+b] == nil {
		t.Fatal("a new tick didn't go up")
	}
	if w := bitsOf(t, f, "kitsu:"+b, 4); w[0] || !w[1] || w[2] {
		t.Errorf("ticks there = %v", w)
	}
}
