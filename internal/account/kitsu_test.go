package account

import (
	"encoding/json"
	"fmt"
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
