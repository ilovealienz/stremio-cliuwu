package account

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// cours is an imdb show of two kitsu entries, a and b. b skips its third
// episode here.
func cours(tt, a, b string) []stremio.Video {
	var vs []stremio.Video
	for e := 1; e <= 3; e++ {
		vs = append(vs, stremio.Video{ID: fmt.Sprintf("%s:1:%d", tt, e), Season: 1, Episode: e, KitsuID: a, KitsuEpisode: e})
	}
	for i, ke := range []int{1, 2, 4} {
		vs = append(vs, stremio.Video{ID: fmt.Sprintf("%s:2:%d", tt, i+1), Season: 2, Episode: i + 1, KitsuID: b, KitsuEpisode: ke})
	}
	return vs
}

func bitsOf(t *testing.T, f *fakeAPI, id string, n int) []bool {
	t.Helper()
	f.mu.Lock()
	raw := f.items[id]
	f.mu.Unlock()
	it, err := parseItem(raw, Track{}, time.Time{})
	if err != nil {
		t.Fatalf("%s: %v", id, err)
	}
	vs, _ := asKitsu([]stremio.Video{{ID: "x", KitsuID: id[6:], KitsuEpisode: n}}, id[6:])
	w, ok := decodeWatched(deref(it.st.Watched), episodeIDs(vs))
	if !ok {
		t.Fatalf("%s: watched %q", id, deref(it.st.Watched))
	}
	return w
}

func TestKitsuMode(t *testing.T) {
	f := setup(t)
	Kitsu.Store(true)
	t.Cleanup(func() { Kitsu.Store(false) })
	runs++
	tt, a, b := fmt.Sprintf("tt88%d", runs), fmt.Sprintf("81%d", runs), fmt.Sprintf("82%d", runs)
	vs := cours(tt, a, b)
	Episodes = func(string) []stremio.Video { return vs }
	t.Cleanup(func() { Episodes = nil })

	tr := Track{ShowID: "kitsu:" + b, VideoID: tt + ":2:3", Name: "AoT", Type: "series", Videos: vs, Next: tt + ":1:1"}
	store.AddHistory(store.HistoryEntry{ID: tr.ShowID, Type: "series", Name: "AoT", Source: "anime", VideoID: tr.VideoID, Season: 2, Episode: 3}, 100)
	Progress(tr, 300, 1440, true)
	Flush(2 * time.Second)
	if it := f.last(t); it["_id"] != "kitsu:"+b || state(it)["video_id"] != "kitsu:"+b+":4" {
		t.Fatalf("pushed %v %v", it["_id"], state(it)["video_id"])
	}
	if it := f.last(t); it["poster"] != "https://media.kitsu.app/anime/poster_images/"+b+"/medium.jpg" {
		t.Errorf("poster %v", it["poster"])
	}

	// One mark over both entries goes to each.
	Mark(tr, []string{tt + ":1:3", tt + ":2:1"}, true)
	Flush(2 * time.Second)
	if w := bitsOf(t, f, "kitsu:"+a, 3); !w[2] || w[0] || w[1] {
		t.Errorf("entry a = %v", w)
	}
	if w := bitsOf(t, f, "kitsu:"+b, 4); !w[0] || w[1] || w[3] {
		t.Errorf("entry b = %v", w)
	}
	// Marks go by their episodes, whatever is playing.
	Mark(tr, []string{tt + ":1:1"}, true)
	Flush(2 * time.Second)
	if w := bitsOf(t, f, "kitsu:"+a, 3); !w[0] {
		t.Errorf("entry a after a mark from b = %v", w)
	}
	if _, ok := f.items[tt]; ok {
		t.Error("made an imdb item")
	}

	// A special has no kitsu entry: it goes to the imdb show.
	sp := append(append([]stremio.Video(nil), vs...), stremio.Video{ID: tt + ":0:1", Season: 0, Episode: 1})
	Mark(Track{ShowID: tr.ShowID, VideoID: tt + ":0:1", Name: "AoT", Type: "series", Videos: sp}, []string{tt + ":0:1"}, true)
	Flush(2 * time.Second)
	if it := f.last(t); it["_id"] != tt {
		t.Errorf("special went to %v", it["_id"])
	}
	// The whole title, as a favourite, stays under the kitsu entry.
	Library(Track{ShowID: "kitsu:" + a, VideoID: "kitsu:" + a, Name: "AoT", Type: "series"}, true)
	Flush(2 * time.Second)
	if it := f.last(t); it["_id"] != "kitsu:"+a || it["removed"] != false {
		t.Errorf("library went to %v", it["_id"])
	}

	// The end of an episode moves on to the next one, in kitsu numbering.
	done := Track{ShowID: tr.ShowID, VideoID: tt + ":2:1", Name: "AoT", Type: "series", Videos: vs, Next: tt + ":2:2"}
	Progress(done, 100, 1440, false)
	Finished(done, 1440)
	Flush(2 * time.Second)
	if it := f.last(t); state(it)["video_id"] != "kitsu:"+b+":2" {
		t.Errorf("after the end: %v", state(it)["video_id"])
	}

	// Moved on the website: kitsu episode 2 is S2E2 here.
	mt := time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	f.mu.Lock()
	it, _ := parseItem(f.items["kitsu:"+b], Track{}, time.Time{})
	f.items["kitsu:"+b] = accItem("kitsu:"+b, "series", mt, `{"video_id":"kitsu:`+b+`:2","timeOffset":60000,"duration":1440000,"lastWatched":"`+mt+`","watched":"`+deref(it.st.Watched)+`"}`)
	f.items["kitsu:"+a] = accItem("kitsu:"+a, "series", mt, `{"video_id":"kitsu:`+a+`:2","timeOffset":45000,"duration":1440000,"lastWatched":"`+mt+`"}`)
	f.mu.Unlock()
	Pull(true)
	if p, _, _ := store.GetPositionByEpisode("kitsu:"+b, 2, 2); p != 60 {
		t.Errorf("S2E2 = %v", p)
	}
	// The other part joins the title played here.
	if p, _, _ := store.GetPositionByEpisode("kitsu:"+b, 1, 2); p != 45 {
		t.Errorf("other part's S1E2 = %v", p)
	}
	ApplyBits("kitsu:"+b, vs)
	if _, _, w := store.GetPositionByEpisode("kitsu:"+b, 2, 1); !w {
		t.Error("S2E1 not watched from the kitsu field")
	}
	// An item with no poster, as the website showed blank, gets one.
	Mark(tr, []string{tt + ":2:3"}, true)
	Flush(2 * time.Second)
	if it := f.last(t); it["poster"] == "" {
		t.Error("still no poster")
	}

	// The first sign-in upload, kitsu numbered too.
	n, _ := Upload([]store.Local{{ID: "kitsu:" + a, Name: "AoT", Type: "series", At: time.Now().Add(2 * time.Hour).Unix(),
		Watched: [][2]int{{1, 2}, {2, 2}}}}, func(store.Local) []stremio.Video { return vs })
	if w := bitsOf(t, f, "kitsu:"+a, 3); n != 1 || !w[1] {
		t.Errorf("upload %d: entry a = %v", n, w)
	}
}

// A kitsu item from Stremio's own anime catalog joins the imdb title pulled
// with it, numbered as this app shows the anime.
func TestKitsuItemJoinsImdbTwin(t *testing.T) {
	f := setup(t)
	runs++
	tt, a, b := fmt.Sprintf("tt89%d", runs), fmt.Sprintf("83%d", runs), fmt.Sprintf("84%d", runs)
	vs := cours(tt, a, b)
	Episodes = func(string) []stremio.Video { return vs }
	t.Cleanup(func() { Episodes = nil })
	mt := time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	old := time.Now().Add(-time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	ttIDs := episodeIDs(vs)
	ttBits := encodeWatched([]bool{true, false, false, false, false, false}, ttIDs) // S1E1
	kv, _ := asKitsu(vs, b)
	kBits := encodeWatched([]bool{false, true, false, false}, episodeIDs(kv)) // kitsu ep 2 = S2E2
	f.items[tt] = accItem(tt, "series", mt, `{"video_id":"`+tt+`:1:2","timeOffset":60000,"duration":1440000,"lastWatched":"`+mt+`","watched":"`+ttBits+`"}`)
	f.items["kitsu:"+a] = accItem("kitsu:"+a, "series", old, `{"video_id":"kitsu:`+a+`:3","timeOffset":30000,"duration":1440000,"lastWatched":"`+old+`"}`)
	f.items["kitsu:"+b] = accItem("kitsu:"+b, "series", old, `{"video_id":"kitsu:`+b+`:4","timeOffset":90000,"duration":1440000,"lastWatched":"`+old+`","watched":"`+kBits+`"}`)
	Pull(true)
	own := "kitsu:" + a // the first part pulled
	for _, l := range store.LocalTitles() {
		if l.ID == tt || l.ID == "kitsu:"+b {
			t.Fatalf("a part kept apart: %+v", store.LocalTitles())
		}
	}
	if p, _, _ := store.GetPositionByEpisode(own, 2, 3); p != 90 {
		t.Errorf("kitsu ep 4 = S2E3 at %v", p)
	}
	if p, _, _ := store.GetPositionByEpisode(own, 1, 3); p != 30 {
		t.Errorf("the other part's S1E3 = %v", p)
	}
	if p, _, _ := store.GetPositionByEpisode(own, 1, 2); p != 60 {
		t.Errorf("imdb S1E2 = %v", p)
	}
	// Both items' ticks, each read with its own numbering.
	ApplyBits(own, vs)
	st := store.EpisodeStates(own)
	if !st[[2]int{1, 1}].Watched || !st[[2]int{2, 2}].Watched || st[[2]int{2, 1}].Watched {
		t.Errorf("ticks = %v", st)
	}
	if store.RemoteBits(own) != nil {
		t.Error("fields left to read")
	}

	// Deleting it here deletes it from every item it took in.
	Wipe(Track{ShowID: own, VideoID: own, Name: "AoT", Type: "series"})
	Flush(2 * time.Second)
	for _, id := range []string{tt, "kitsu:" + a, "kitsu:" + b} {
		it, _ := parseItem(f.items[id], Track{}, time.Time{})
		if it.st.TimeOffset != 0 || it.st.Watched != nil {
			t.Errorf("%s not wiped: %v", id, string(f.items[id]))
		}
	}
}

// One title here, two account items: it stays a favourite while either is
// in the Library.
func TestFavouriteKeptWhileATwinIsInLibrary(t *testing.T) {
	f := setup(t)
	runs++
	tt, a, b := fmt.Sprintf("tt88%d", runs), fmt.Sprintf("85%d", runs), fmt.Sprintf("86%d", runs)
	vs := cours(tt, a, b)
	Episodes = func(string) []stremio.Video { return vs }
	t.Cleanup(func() { Episodes = nil })
	mt := time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items[tt] = accItem(tt, "series", mt, `{"video_id":"`+tt+`:1:2","timeOffset":60000,"duration":1440000,"lastWatched":"`+mt+`"}`)
	f.items["kitsu:"+a] = accItem("kitsu:"+a, "series", mt, `{"video_id":"kitsu:`+a+`:3","timeOffset":30000,"duration":1440000,"lastWatched":"`+mt+`"}`)
	Pull(true)
	own := ""
	for _, l := range store.LocalTitles() {
		if l.ID == tt || l.ID == "kitsu:"+a {
			own = l.ID
		}
	}
	if own == "" || favsFor(own) != 1 {
		t.Fatalf("not a favourite: %+v", store.LocalTitles())
	}
	later := time.Now().Add(2 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	for _, id := range []string{"kitsu:" + a, tt} {
		f.items[id] = json.RawMessage(strings.Replace(strings.Replace(string(f.items[id]),
			`"removed":false`, `"removed":true`, 1), mt, later, 1))
		Pull(true)
		if want := map[bool]int{true: 0, false: 1}[id == tt]; favsFor(own) != want {
			t.Errorf("%s out of the Library: %d favourites, want %d", id, favsFor(own), want)
		}
	}
}

// Watched on another device, an anime comes in under its imdb id: opened here
// from the anime catalogue it shows its ticks before anything is played.
func TestAnimeOpenedByItsKitsuID(t *testing.T) {
	f := setup(t)
	runs++
	tt, a, b := fmt.Sprintf("tt86%d", runs), fmt.Sprintf("91%d", runs), fmt.Sprintf("92%d", runs)
	vs := cours(tt, a, b)
	mt := time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	bits := encodeWatched([]bool{true, false, false, false, false, false}, episodeIDs(vs))
	f.items[tt] = accItem(tt, "series", mt, `{"video_id":"`+tt+`:1:2","timeOffset":60000,"duration":1440000,"lastWatched":"`+mt+`","watched":"`+bits+`"}`)
	Pull(true)
	acc := ""
	for _, l := range store.LocalTitles() {
		if l.ID == tt {
			acc = l.Acc
		}
	}
	store.AnimeApart.Store(true)
	ApplyBits("kitsu:"+a, vs)
	store.AnimeApart.Store(false)
	if !store.Has(tt) || len(store.EpisodeStates("kitsu:"+a)) > 0 {
		t.Error("joined with anime kept apart")
	}
	ApplyBits("kitsu:"+a, vs)
	if st := store.EpisodeStates("kitsu:" + a); !st[[2]int{1, 1}].Watched || st[[2]int{1, 2}].Position != 60 {
		t.Errorf("opened by its kitsu id: %v", st)
	}
	n := 0
	for _, l := range store.LocalTitles() {
		if l.ID == tt {
			t.Error("still there under its imdb id too")
		}
		if l.ID == "kitsu:"+a {
			if n++; l.Source != "anime" || l.Type != "series" || l.Acc != acc {
				t.Errorf("title = %+v", l)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d titles", n)
	}
}

// Added to the Library before it was played, an anime is there under its
// kitsu id; played, it goes by the imdb one. Taking it off reaches the first.
func TestUnfavouriteAnimeAfterPlay(t *testing.T) {
	f := setup(t)
	runs++
	tt, a := fmt.Sprintf("tt85%d", runs), fmt.Sprintf("93%d", runs)
	id, vs := "kitsu:"+a, cours(tt, a, a+"0")
	Library(Track{ShowID: id, VideoID: id, Name: "AoT", Type: "series"}, true)
	Flush(2 * time.Second)
	store.AddHistory(store.HistoryEntry{ID: id, Type: "series", Name: "AoT", Source: "anime", VideoID: tt + ":1:1", Season: 1, Episode: 1}, 100)
	Progress(Track{ShowID: id, VideoID: tt + ":1:1", Name: "AoT", Type: "series", Videos: vs}, 300, 1440, true)
	Flush(2 * time.Second)
	Library(Track{ShowID: id, VideoID: id, Name: "AoT", Type: "series"}, false)
	Flush(2 * time.Second)
	for _, x := range []string{id, tt} {
		var it map[string]any
		json.Unmarshal(f.items[x], &it)
		if it["removed"] != true {
			t.Errorf("%s removed = %v", x, it["removed"])
		}
	}
}

// An anime played by two of its parts is two titles here: taken off the
// Library elsewhere, the favourite goes from the one that has it.
func TestFavouriteOffWithTwoParts(t *testing.T) {
	f := setup(t)
	runs++
	tt, a, b := fmt.Sprintf("tt84%d", runs), fmt.Sprintf("94%d", runs), fmt.Sprintf("95%d", runs)
	play := func(id string, s int) {
		store.AddHistory(store.HistoryEntry{ID: "kitsu:" + id, Type: "series", Name: "AoT", Source: "anime",
			VideoID: fmt.Sprintf("%s:%d:1", tt, s), Season: s, Episode: 1}, 100)
	}
	item := func(removed bool, after time.Duration, s int) {
		mt := time.Now().Add(after).UTC().Format("2006-01-02T15:04:05.000Z")
		raw := accItem(tt, "series", mt, fmt.Sprintf(`{"video_id":"%s:%d:1","timeOffset":60000,"duration":1440000,"lastWatched":"%s"}`, tt, s, mt))
		f.items[tt] = json.RawMessage(strings.Replace(string(raw), `"removed":false`, fmt.Sprintf(`"removed":%v`, removed), 1))
	}
	play(a, 1)
	item(false, time.Hour, 1)
	Pull(true)
	if favsFor("kitsu:"+a) != 1 {
		t.Fatal("no favourite")
	}
	play(b, 2)
	item(true, 2*time.Hour, 2) // the other part's episode now
	Pull(true)
	if favsFor("kitsu:"+a) != 0 || favsFor("kitsu:"+b) != 0 {
		t.Error("still a favourite")
	}
}

// Deleting an anime's history reaches every kitsu entry played from it.
func TestWipeEveryKitsuPart(t *testing.T) {
	f := setup(t)
	Kitsu.Store(true)
	t.Cleanup(func() { Kitsu.Store(false) })
	runs++
	tt, a, b := fmt.Sprintf("tt82%d", runs), fmt.Sprintf("98%d", runs), fmt.Sprintf("99%d", runs)
	vs := cours(tt, a, b)
	id := "kitsu:" + a
	store.AddHistory(store.HistoryEntry{ID: id, Type: "series", Name: "AoT", Source: "anime", VideoID: tt + ":2:1", Season: 2, Episode: 1}, 100)
	tr := Track{ShowID: id, VideoID: tt + ":2:1", Name: "AoT", Type: "series", Videos: vs}
	Progress(tr, 300, 1440, true)
	Mark(tr, []string{tt + ":2:2"}, true)
	Flush(2 * time.Second)
	Wipe(Track{ShowID: id, VideoID: id, Name: "AoT", Type: "series"})
	Flush(2 * time.Second)
	if it, _ := parseItem(f.items["kitsu:"+b], Track{}, time.Time{}); it.st.TimeOffset != 0 || it.st.Watched != nil {
		t.Errorf("not wiped: %s", f.items["kitsu:"+b])
	}
}

// With kitsu ids on, one title here goes up as every kitsu entry it has.
func TestUploadSplitsKitsuParts(t *testing.T) {
	f := setup(t)
	Kitsu.Store(true)
	t.Cleanup(func() { Kitsu.Store(false) })
	runs++
	tt, a, b := fmt.Sprintf("tt87%d", runs), fmt.Sprintf("87%d", runs), fmt.Sprintf("88%d", runs)
	vs := append(cours(tt, a, b), stremio.Video{ID: tt + ":0:1", Episode: 1})
	l := store.Local{ID: "kitsu:" + a, Name: "AoT", Type: "series", At: 3000, LastWatched: 3000,
		Watched: [][2]int{{1, 2}, {2, 2}, {0, 1}}, WatchedAt: []int64{1000, 2000, 1500}, Season: 2, Episode: 3, Pos: 300, Dur: 1440}
	n, err := Upload([]store.Local{l}, func(store.Local) []stremio.Video { return vs })
	if n != 3 || err != nil {
		t.Fatalf("sent %d, %v", n, err)
	}
	if w := bitsOf(t, f, "kitsu:"+a, 3); !w[1] || w[0] {
		t.Errorf("first part = %v", w)
	}
	if w := bitsOf(t, f, "kitsu:"+b, 4); !w[1] || w[0] {
		t.Errorf("second part = %v", w)
	}
	for id, want := range map[string][2]any{"kitsu:" + a: {0.0, stamp(time.Unix(1000, 0))}, "kitsu:" + b: {300000.0, stamp(time.Unix(3000, 0))}} {
		var it map[string]any
		json.Unmarshal(f.items[id], &it)
		if state(it)["timeOffset"] != want[0] || state(it)["lastWatched"] != want[1] {
			t.Errorf("%s resumes at %v, watched %v", id, state(it)["timeOffset"], state(it)["lastWatched"])
		}
	}
	if f.items[tt] == nil {
		t.Error("the special didn't go up")
	}
}

// A tick read from one part carries that part's time. Sync now doesn't take
// it for one made here since the other part changed.
func TestSyncNowKeepsUntickOfAPart(t *testing.T) {
	f := setup(t)
	Kitsu.Store(true)
	t.Cleanup(func() { Kitsu.Store(false) })
	runs++
	tt, a, b := fmt.Sprintf("tt83%d", runs), fmt.Sprintf("96%d", runs), fmt.Sprintf("97%d", runs)
	vs := cours(tt, a, b)
	base := now().Add(-3 * time.Hour)
	ka, _ := asKitsu(vs, a)
	kb, _ := asKitsu(vs, b)
	f.items["kitsu:"+a] = accItem("kitsu:"+a, "series", iso(base), `{"watched":"`+encodeWatched([]bool{false, true, false}, episodeIDs(ka))+`","video_id":"kitsu:`+a+`:3"}`)
	f.items["kitsu:"+b] = accItem("kitsu:"+b, "series", iso(base.Add(time.Hour)), `{"watched":"`+encodeWatched([]bool{true, false, false, false}, episodeIDs(kb))+`","video_id":"kitsu:`+b+`:2"}`)
	setSeen("kitsu:"+a, base)
	setSeen("kitsu:"+b, base.Add(time.Hour))
	at := base.Add(time.Hour).Unix()
	store.AddHistory(store.HistoryEntry{ID: "kitsu:" + a, Type: "series", Name: "AoT", Source: "anime", VideoID: tt + ":2:1", Season: 2, Episode: 1}, 100)
	l := store.Local{ID: "kitsu:" + a, Name: "AoT", Type: "series", At: at, LastWatched: at, Season: 2, Episode: 1, Done: true,
		Watched: [][2]int{{1, 1}, {1, 2}, {2, 1}}, WatchedAt: []int64{at, base.Unix(), at}}
	was := string(f.items["kitsu:"+a])
	if _, _, err := SyncNow([]store.Local{l}, func(store.Local) []stremio.Video { return vs }); err != nil {
		t.Fatal(err)
	}
	if string(f.items["kitsu:"+a]) != was {
		t.Errorf("sent %s", f.items["kitsu:"+a])
	}
}

// An addon's made-up episode number doesn't take all the memory.
func TestHugeKitsuEpisode(t *testing.T) {
	vs := []stremio.Video{{ID: "tt1:1:1", KitsuID: "9", KitsuEpisode: 1}, {ID: "tt1:1:2", KitsuID: "9", KitsuEpisode: 1 << 24}}
	out, ids := asKitsu(vs, "9")
	if len(out) != 1 || ids["tt1:1:1"] == "" || ids["tt1:1:2"] != "" {
		t.Fatalf("%d episodes, ids %v", len(out), ids)
	}
}

// The whole show's list didn't load, so an anime has only the episodes of the
// part opened. Its imdb show on the account keeps matching its own episodes.
func TestPartOfAnAnimeLeavesTheShow(t *testing.T) {
	f := setup(t)
	runs++
	tt, kit := fmt.Sprintf("tt84%d", runs), fmt.Sprintf("kitsu:98%d", runs)
	all := cours(tt, "1", "2")
	part := []stremio.Video{{ID: kit + ":1", Season: 1, Episode: 1}, {ID: kit + ":2", Season: 1, Episode: 2}}
	tr := Track{ShowID: kit, VideoID: tt + ":2:1", Name: "A", Type: "series", Videos: all}
	Progress(tr, 300, 1440, true)
	Flush(2 * time.Second)

	tr.VideoID, tr.Videos = kit+":2", part
	Progress(tr, 300, 1440, false)
	Finished(tr, 1440)
	Flush(2 * time.Second)
	if s := f.state(tt); deref(s.VideoID) != tt+":2:1" || !blank(deref(s.Watched)) {
		t.Errorf("the show's place is %s, ticks %q", deref(s.VideoID), deref(s.Watched))
	}
	if s := f.state(kit); deref(s.Watched) == "" {
		t.Error("the tick didn't go to the part")
	}

	l := store.Local{ID: kit, Name: "A", Type: "series", At: now().Add(time.Hour).Unix(), Watched: [][2]int{{1, 2}}}
	videos := part
	Upload([]store.Local{l}, func(store.Local) []stremio.Video { return videos })
	if s := f.state(tt); !blank(deref(s.Watched)) {
		t.Errorf("uploaded ticks %q", deref(s.Watched))
	}
	videos = all
	if _, err := Upload([]store.Local{l}, func(store.Local) []stremio.Video { return videos }); err != nil {
		t.Fatal(err)
	}
	w, ok := decodeWatched(deref(f.state(tt).Watched), episodeIDs(all))
	if !ok || !slices.Contains(w, true) {
		t.Errorf("ticks don't match the show: %q", deref(f.state(tt).Watched))
	}
}

// Another addon answers for an anime with ids of its own: none of them go on
// the imdb show.
func TestForeignIDsLeaveTheShow(t *testing.T) {
	f := setup(t)
	runs++
	tt, kit := fmt.Sprintf("tt83%d", runs), fmt.Sprintf("kitsu:97%d", runs)
	tr := Track{ShowID: kit, VideoID: tt + ":2:1", Name: "A", Type: "series", Videos: cours(tt, "1", "2")}
	Progress(tr, 300, 1440, true)
	Flush(2 * time.Second)
	tr.VideoID, tr.Videos = "mal:5:1", []stremio.Video{{ID: "mal:5:1", Season: 1, Episode: 1}}
	Progress(tr, 400, 1440, true)
	Flush(2 * time.Second)
	tr.VideoID, tr.Videos = "mal:5:2", nil
	Progress(tr, 400, 1440, true)
	Flush(2 * time.Second)
	if s := f.state(tt); deref(s.VideoID) != tt+":2:1" {
		t.Errorf("the show's place is %s", deref(s.VideoID))
	}
}

// Ticks sent to a kitsu item keep its episodes' kitsu ids, whichever ids
// anime are kept under.
func TestUploadToAKitsuItem(t *testing.T) {
	f := setup(t)
	runs++
	kit := fmt.Sprintf("kitsu:94%d", runs)
	all := cours(fmt.Sprintf("tt81%d", runs), "1", kit[6:])
	l := store.Local{ID: kit, Type: "series", At: now().Unix(), Watched: [][2]int{{2, 2}}}
	raw, err := uploadItem(nil, kit, l, func(store.Local) []stremio.Video { return all }, now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	f.items[kit] = raw
	if w := bitsOf(t, f, kit, 4); !w[1] || w[0] {
		t.Errorf("ticks = %v", w)
	}
}

// Season 2 of an anime reached here as a kitsu item, or was watched here,
// while the whole show's list failed. It is numbered as season 2 once that
// loads, and isn't sent before.
func TestPartNumbersWait(t *testing.T) {
	f := setup(t)
	runs++
	tt, a, b := fmt.Sprintf("tt82%d", runs), fmt.Sprintf("95%d", runs), fmt.Sprintf("96%d", runs)
	kit := "kitsu:" + b
	all := cours(tt, a, b)
	part := []stremio.Video{{ID: kit + ":1", Season: 1, Episode: 1, Part: true}, {ID: kit + ":2", Season: 1, Episode: 2, Part: true}}
	videos := part
	Episodes = func(string) []stremio.Video { return videos }
	t.Cleanup(func() { Episodes = nil })
	mt := time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items[kit] = accItem(kit, "series", mt, `{"video_id":"`+kit+`:2","timeOffset":60000,"duration":1440000,"lastWatched":"`+mt+`"}`)
	Pull(true)
	if ids := store.PartIDs(); !slices.Contains(ids, kit) {
		t.Fatalf("parts = %v", ids)
	}
	ApplyBits(kit, all)
	if st := store.EpisodeStates(kit); st[[2]int{2, 2}].Position != 60 || len(st) != 1 {
		t.Errorf("episodes = %v", st)
	}

	// Pulled again, it takes the show's number at once.
	store.SetWatchedByEpisode(store.HistoryEntry{ID: kit, Type: "series", VideoID: kit + ":1", Season: 1, Episode: 1, Part: true}, true)
	videos = all
	if _, _, ok := kitsuEp(store.Remote{ID: kit, Type: "series", VideoID: kit + ":2"}); !ok || len(store.PartIDs()) != 0 {
		t.Errorf("found %v, parts %v", ok, store.PartIDs())
	}

	l := store.Local{ID: kit, Name: "A", Type: "series", At: now().Add(2 * time.Hour).Unix(), Watched: [][2]int{{1, 2}}, Part: true}
	Upload([]store.Local{l}, func(store.Local) []stremio.Video { return all })
	f.mu.Lock()
	defer f.mu.Unlock()
	if raw := f.items[tt]; raw != nil {
		t.Errorf("season 1 was sent: %s", raw)
	}
}

// A one episode anime with no imdb id has the title's own id for its episode.
func TestPullSingleEpisodeAnime(t *testing.T) {
	f := setup(t)
	runs++
	kit := fmt.Sprintf("kitsu:97%d", runs)
	videos := []stremio.Video{{ID: kit, Season: 1, Episode: 1}}
	Episodes = func(string) []stremio.Video { return videos }
	t.Cleanup(func() { Episodes = nil })
	mt := now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items[kit] = accItem(kit, "series", mt, `{"video_id":"`+kit+`","timeOffset":600000,"duration":1440000,"lastWatched":"`+mt+`"}`)
	Pull(true)
	if st := store.EpisodeStates(kit); st[[2]int{1, 1}].Position != 600 {
		t.Errorf("episodes = %v", st)
	}
	if h := store.LoadHistory().Items; !slices.ContainsFunc(h, func(e store.HistoryEntry) bool {
		return e.ID == kit && e.VideoID == kit && e.Season == 1 && e.Episode == 1 && e.Position == 600
	}) {
		t.Error("not in history")
	}
}

// Season 2 watched by its own list, numbered from 1, isn't sent as season 1
// when the show has grown to have both.
func TestUploadOwnNumbers(t *testing.T) {
	for _, kitsu := range []bool{false, true} {
		f := setup(t)
		Kitsu.Store(kitsu)
		t.Cleanup(func() { Kitsu.Store(false) })
		runs++
		tt, a, b := fmt.Sprintf("tt83%d", runs), fmt.Sprintf("98%d", runs), fmt.Sprintf("99%d", runs)
		l := store.Local{ID: "kitsu:" + b, Name: "A", Type: "series", At: now().Unix(), Season: 1, Episode: 2, Watched: [][2]int{{1, 2}}, WatchedAt: []int64{now().Unix()}, Own: true}
		if _, err := Upload([]store.Local{l}, func(store.Local) []stremio.Video { return cours(tt, a, b) }); err != nil {
			t.Error(err)
		}
		if f.items["kitsu:"+a] != nil || f.items[tt] != nil {
			t.Errorf("kitsu %v: sent as season 1", kitsu)
		}
		if f.items["kitsu:"+b] == nil {
			t.Errorf("kitsu %v: not sent", kitsu)
		} else if w := bitsOf(t, f, "kitsu:"+b, 4); !slices.Equal(w, []bool{false, true, false, false}) {
			t.Errorf("kitsu %v: ticks = %v", kitsu, w)
		}
	}
}

// The kitsu addon gives a lone episode, such as an OVA, its entry's id.
// Another device reads its place and tick.
func TestLoneEpisode(t *testing.T) {
	setup(t)
	runs++
	id := fmt.Sprintf("kitsu:77%d", runs)
	vs := []stremio.Video{{ID: id, Season: 1, Episode: 1}}
	Progress(Track{ShowID: id, VideoID: id, Name: "OVA", Type: "series", Videos: vs}, 600, 1440, true)
	Flush(2 * time.Second)
	forgetSeen(true)
	if _, err := Pull(true); err != nil {
		t.Fatal(err)
	}
	if e := store.EpisodeStates(id)[[2]int{1, 1}]; e.Position != 600 {
		t.Errorf("place = %+v", e)
	}
	if c := store.ContinueList(100); !slices.ContainsFunc(c, func(c store.ContinueItem) bool { return c.Entry.VideoID == id && c.Position == 600 }) {
		t.Error("not on home")
	}
}

// One that is an episode of the whole show goes up by that id too, with
// kitsu ids on.
func TestLoneEpisodeOfAShow(t *testing.T) {
	f := setup(t)
	Kitsu.Store(true)
	t.Cleanup(func() { Kitsu.Store(false) })
	runs++
	tt, a, b := fmt.Sprintf("tt78%d", runs), fmt.Sprintf("78%d", runs), fmt.Sprintf("79%d", runs)
	vs := append(cours(tt, a, a+"0"), stremio.Video{ID: tt + ":3:1", Season: 3, Episode: 1, KitsuID: b, KitsuEpisode: 1})
	tr := Track{ShowID: "kitsu:" + b, VideoID: tt + ":3:1", Name: "AoT", Type: "series", Videos: vs}
	Mark(tr, []string{tt + ":3:1"}, true)
	Progress(tr, 300, 1440, true)
	Flush(2 * time.Second)
	it, err := parseItem(f.items["kitsu:"+b], Track{}, time.Time{})
	if err != nil || it.video() != "kitsu:"+b || !strings.HasPrefix(deref(it.st.Watched), "kitsu:"+b+":1:e") {
		t.Fatalf("%v, sent %s", err, f.items["kitsu:"+b])
	}
	if v, ok := fromKitsu(vs, it.video()); !ok || v.ID != tt+":3:1" {
		t.Errorf("read back as %+v", v)
	}
	if w := readField(deref(it.st.Watched), vs); !w[[2]int{3, 1}] {
		t.Errorf("ticks read back: %v", w)
	}
}

// The account has an anime's first part, and the next one is played from the
// whole show's screen, which goes by the imdb id: it is still known to be the
// title's, so deleting that reaches its item too.
func TestWipeReachesPartPlayedFromWholeShow(t *testing.T) {
	f := setup(t)
	runs++
	tt, a, b := fmt.Sprintf("tt91%d", runs), fmt.Sprintf("91%d", runs), fmt.Sprintf("92%d", runs)
	vs := cours(tt, a, b)
	Episodes = func(string) []stremio.Video { return vs }
	t.Cleanup(func() { Episodes = nil })
	ks, _ := asKitsu(vs, a)
	f.items["kitsu:"+a] = accItem("kitsu:"+a, "series", "2026-12-16T10:00:00.000Z",
		`{"lastWatched":"2026-12-16T10:00:00.000Z","timesWatched":1,"video_id":"kitsu:`+a+`:3","watched":"`+encodeWatched([]bool{true, true, true}, episodeIDs(ks))+`"}`)
	if _, err := Pull(true); err != nil {
		t.Fatal(err)
	}
	ApplyBits("kitsu:"+a, vs)
	id := tt + ":2:1"
	store.AddHistory(store.HistoryEntry{ID: tt, Type: "series", Name: "AoT", Source: "anime", VideoID: id, Season: 2, Episode: 1}, 100)
	store.UpdatePosition(id, 1440, 1440)
	Finished(Track{ShowID: tt, VideoID: id, Name: "AoT", Type: "series", Videos: vs}, 1440)
	Flush(2 * time.Second)
	if w := bitsOf(t, f, "kitsu:"+b, 4); !w[0] {
		t.Fatal("the second part didn't go to its kitsu item")
	}
	Mark(Track{ShowID: tt, VideoID: tt + ":1:1", Name: "AoT", Type: "series", Videos: vs}, []string{tt + ":1:1"}, true)
	home := store.LocalID(tt, "")
	Wipe(Track{ShowID: home, VideoID: home, Name: "AoT", Type: "series"})
	Flush(2 * time.Second)
	for _, k := range []string{a, b} {
		if s := f.state("kitsu:" + k); !noTicks(deref(s.Watched)) {
			t.Errorf("kitsu:%s keeps its ticks, title %s has %v", k, home, store.Aliases(home))
		}
	}
	if store.IsOrder(home) {
		t.Error("the title counts as a watch order")
	}
}
