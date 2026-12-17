package account

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// TestMain keeps history and sync state out of the real folders.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "account-test")
	if err != nil {
		panic(err)
	}
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "APPDATA"} {
		os.Setenv(v, dir)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func accItem(id, typ, mtime, state string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"_id":%q,"name":"N %s","type":%q,"removed":false,"temp":false,"_mtime":%q,"state":%s}`,
		id, id, typ, mtime, state))
}

func (f *fakeAPI) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == method {
			n++
		}
	}
	return n
}

var runs int // -count reruns share the history folder

func TestPull(t *testing.T) {
	f := setup(t)
	runs++
	film, series := fmt.Sprintf("tt70%d1", runs), fmt.Sprintf("tt70%d2", runs)
	mt := time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items[film] = accItem(film, "movie", mt,
		`{"timeOffset":0,"timesWatched":1,"duration":5400000,"video_id":"`+film+`","lastWatched":"2026-12-01T20:00:00.000Z"}`)
	f.items[series] = accItem(series, "series", mt,
		`{"timeOffset":600000,"duration":1440000,"video_id":"`+series+`:2:3","lastWatched":"2026-12-02T20:00:00.000Z"}`)
	f.items["file"] = accItem("file", "other", mt, `{"timeOffset":5000}`)

	n, err := Pull(true)
	if err != nil || n != 4 {
		t.Fatalf("Pull = %d, %v; want 4: two titles, and both are favourites", n, err)
	}
	if _, _, w := store.GetPosition(film); !w {
		t.Error("watched film not pulled")
	}
	if p, d, _ := store.GetPositionByEpisode(series, 2, 3); p != 600 || d != 1440 {
		t.Errorf("episode = %v of %v, want 600 of 1440", p, d)
	}

	gets := f.count("datastoreGet")
	if n, _ := Pull(false); n != 0 || f.count("datastoreMeta") != 1 {
		t.Error("pulled again before pullEvery")
	}
	advance(pullEvery)
	Pull(false)
	if f.count("datastoreMeta") != 2 || f.count("datastoreGet") != gets {
		t.Error("unchanged items read again")
	}

	// Our own push isn't read back; someone else's change is.
	putItem("k", accItem(film, "movie", "2030-01-01T00:00:00.000Z", `{}`))
	Pull(true)
	if f.count("datastoreGet") != gets {
		t.Fatal("our own push read back")
	}
	f.items[series] = accItem(series, "series", "2030-01-01T00:00:00.000Z", `{"timeOffset":700000,"duration":1440000,"video_id":"`+series+`:2:3"}`)
	Pull(true)
	if got := f.count("datastoreGet") - gets; got != 1 {
		t.Fatalf("%d reads, want 1", got)
	}
	if p, _, _ := store.GetPositionByEpisode(series, 2, 3); p != 700 {
		t.Errorf("episode at %v, want 700", p)
	}
}

func TestNoPullWhilePlaying(t *testing.T) {
	f := setup(t)
	Progress(show(), 10, 1000, false)
	Pull(true)
	if f.count("datastoreMeta") != 0 {
		t.Error("pulled during playback")
	}
}

func TestPullNeedsSignIn(t *testing.T) {
	f := setup(t)
	cur.Store(nil)
	Pull(true)
	if f.count("datastoreMeta") != 0 {
		t.Error("pulled while signed out")
	}
}

func TestToRemote(t *testing.T) {
	mt := "2026-12-17T06:00:00.000Z"
	cases := []struct {
		name, typ, state string
		pos              float64
		played, watched  bool
	}{
		{"resume", "series", `{"timeOffset":600000,"duration":1440000,"video_id":"tt1:1:2"}`, 600, true, false},
		{"up next marker", "series", `{"timeOffset":1,"timesWatched":1,"duration":1440000,"video_id":"tt1:1:3"}`, 0, true, false},
		{"film watched", "movie", `{"flaggedWatched":1,"video_id":"tt1"}`, 0, false, true},
		{"never played", "movie", `{"timeOffset":0}`, 0, false, false},
		{"status clip", "series", `{"timeOffset":4000,"duration":30000,"video_id":"tt1:1:2"}`, 0, false, false},
	}
	for _, c := range cases {
		r, ok := toRemote(accItem("tt1", c.typ, mt, c.state))
		if !ok || r.Source != map[string]string{"movie": "movie", "series": "show"}[c.typ] || r.Pos != c.pos || r.Played != c.played || r.Watched != c.watched {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
	gone := json.RawMessage(`{"_id":"tt1","type":"movie","removed":true,"temp":false,"_mtime":"` + mt + `","state":{"timeOffset":600000,"duration":5400000}}`)
	if r, _ := toRemote(gone); r.Pos != 0 {
		t.Error("removed title kept its resume point")
	}
	if r, _ := toRemote(accItem("tt1", "series", mt, `{"video_id":"tt1:0:4"}`)); !r.Known || r.Season != 0 || r.Episode != 4 {
		t.Errorf("special = %+v", r)
	}
	if s, e, ok := episodeOf("kitsu:1", "kitsu:1:5"); !ok || s != 1 || e != 5 {
		t.Errorf("anime episode = %d %d %v", s, e, ok)
	}
	if _, _, ok := episodeOf("kitsu:1", "kitsu:1:x"); ok {
		t.Error("kitsu:1:x read as an episode")
	}
	for _, v := range []string{"kitsu:1:5", "tt1:5", "kitsu:1:x", "tt1:x:2", "tt12:1:2", "tt1:1", "tt1:1:0", "tt1:-1:2"} {
		if _, _, ok := episodeOf("tt1", v); ok {
			t.Errorf("%s read as an episode", v)
		}
	}
	if _, ok := toRemote(accItem("tt1", "movie", "", `{}`)); ok {
		t.Error("item with no change time used")
	}
}

func TestApplyBits(t *testing.T) {
	f := setup(t)
	runs++
	id := fmt.Sprintf("tt71%d", runs)
	var vs []stremio.Video
	for e := 1; e <= 4; e++ {
		vs = append(vs, stremio.Video{ID: fmt.Sprintf("%s:1:%d", id, e), Season: 1, Episode: e})
	}
	field := encodeWatched([]bool{true, false, true, false}, episodeIDs(vs))
	mt := time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items[id] = accItem(id, "series", mt, `{"watched":"`+field+`"}`)
	if _, err := Pull(true); err != nil {
		t.Fatal(err)
	}
	ApplyBits(id, vs)
	st := store.EpisodeStates(id)
	if !st[[2]int{1, 1}].Watched || st[[2]int{1, 2}].Watched || !st[[2]int{1, 3}].Watched {
		t.Errorf("states = %v", st)
	}
	if store.RemoteBits(id) != nil {
		t.Error("bits left to read again")
	}
}

func TestLibraryPush(t *testing.T) {
	f := setup(t)
	movie := Track{ShowID: "tt2", VideoID: "tt2", Name: "Film", Type: "movie"}
	Library(movie, false)
	Flush(time.Second)
	if f.putCount() != 0 {
		t.Fatal("removing a title the account doesn't have created it")
	}
	Library(movie, true)
	Flush(2 * time.Second)
	if it := f.last(t); it["removed"] != false || it["temp"] != false {
		t.Errorf("added = removed %v temp %v", it["removed"], it["temp"])
	}
	// Played after: still in the Library.
	Progress(movie, 600, 5400, true)
	Flush(2 * time.Second)
	if it := f.last(t); it["removed"] != false || it["temp"] != false {
		t.Errorf("played = removed %v temp %v", it["removed"], it["temp"])
	}
	Library(movie, false)
	Flush(2 * time.Second)
	if it := f.last(t); it["removed"] != true || it["temp"] != true || state(it)["timeOffset"] != 600000.0 {
		t.Errorf("removed = %v", it) // history is the delete setting's call, not the Library's
	}
	// Played again: still in Continue Watching, not the Library.
	Progress(movie, 700, 5400, true)
	Flush(2 * time.Second)
	if it := f.last(t); it["removed"] != true || it["temp"] != true {
		t.Errorf("played after removal = removed %v temp %v", it["removed"], it["temp"])
	}
}

func favsFor(id string) (n int) {
	for _, f := range store.LoadFavs().Items {
		if f.ID == id && f.Season == 0 {
			n++
		}
	}
	return n
}

func TestPullFavourites(t *testing.T) {
	f := setup(t)
	runs++
	in, cw, mine := fmt.Sprintf("tt72%d1", runs), fmt.Sprintf("tt72%d2", runs), fmt.Sprintf("tt72%d3", runs)
	stamp := func(d time.Duration) string { return time.Now().Add(d).UTC().Format("2006-01-02T15:04:05.000Z") }
	removed := func(id, mt string) json.RawMessage {
		return json.RawMessage(`{"_id":"` + id + `","name":"x","type":"movie","removed":true,"temp":true,"_mtime":"` + mt + `","state":{"timeOffset":5000}}`)
	}
	store.ToggleFav(store.Favourite{ID: mine, Name: "Mine", Type: "movie"})
	f.items[in] = accItem(in, "series", stamp(time.Hour), `{}`)
	f.items[cw] = removed(cw, stamp(time.Hour))
	f.items[mine] = removed(mine, stamp(time.Hour))
	Pull(true)
	if favsFor(in) != 1 || favsFor(cw) != 0 || favsFor(mine) != 1 {
		t.Fatalf("favs after first pull: in %d, cw %d, mine %d", favsFor(in), favsFor(cw), favsFor(mine))
	}
	for _, fv := range store.LoadFavs().Items {
		if fv.ID == in && fv.Source != "show" {
			t.Errorf("source = %q", fv.Source)
		}
	}

	// Taken out on the website: no longer a favourite.
	f.items[in] = removed(in, stamp(2*time.Hour))
	Pull(true)
	if favsFor(in) != 0 {
		t.Fatal("favourite kept after leaving the Library")
	}

	// Added here, then taken out on the website, then put back there.
	tr := Track{ShowID: mine, VideoID: mine, Name: "Mine", Type: "movie"}
	Library(tr, true)
	Flush(2 * time.Second)
	f.items[mine] = removed(mine, stamp(3*time.Hour))
	Pull(true)
	if favsFor(mine) != 0 {
		t.Fatal("favourite kept after leaving the Library")
	}
	f.items[mine] = accItem(mine, "movie", stamp(4*time.Hour), `{}`)
	Pull(true)
	if favsFor(mine) != 1 {
		t.Fatal("re-added on the website but not here")
	}

	// Unfavourited here while the push didn't go: a later change elsewhere
	// doesn't bring it back.
	store.SyncFavs(nil, []string{mine})
	f.items[mine] = accItem(mine, "movie", stamp(5*time.Hour), `{"timeOffset":9000}`)
	Pull(true)
	if favsFor(mine) != 0 {
		t.Fatal("favourite came back with an unrelated change")
	}
}

func TestSource(t *testing.T) {
	for _, c := range [][3]string{{"tt1", "movie", "movie"}, {"tmdb:1", "series", "show"}, {"kitsu:1", "series", "anime"}, {"mal:1", "movie", "anime"}} {
		if got := source(c[0], c[1]); got != c[2] {
			t.Errorf("source(%s, %s) = %s", c[0], c[1], got)
		}
	}
}

func TestPullSkipsPending(t *testing.T) {
	f := setup(t)
	runs++
	id := fmt.Sprintf("tt73%d", runs)
	f.items[id] = accItem(id, "movie", time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z"), `{}`)
	f.fail(500)
	Library(Track{ShowID: id, VideoID: id, Name: "x", Type: "movie"}, false)
	Flush(time.Second)
	f.fail(0)
	Pull(true)
	if favsFor(id) != 0 {
		t.Fatal("pulled over a change still to go up")
	}
}

// What we push reads back the same way when pulled on another device.
func TestPushThenPullAgree(t *testing.T) {
	f := setup(t)
	tr := show()
	Library(Track{ShowID: "tt1", VideoID: "tt1", Name: "Show", Type: "series"}, true)
	Mark(tr, []string{"tt1:1:1"}, true)
	Progress(tr, 600, 1440, true)
	movie := Track{ShowID: "tt2", VideoID: "tt2", Name: "Film", Type: "movie"}
	Mark(movie, nil, true)
	Flush(3 * time.Second)

	f.mu.Lock()
	show, film := f.items["tt1"], f.items["tt2"]
	f.mu.Unlock()
	r, ok := toRemote(show)
	if !ok || !r.Library || !r.Known || r.Season != 1 || r.Episode != 2 || r.Pos != 600 || r.Dur != 1440 || !r.Played {
		t.Errorf("show = %+v", r)
	}
	w, ok := decodeWatched(r.Bits, episodeIDs(tr.Videos))
	if !ok || !w[0] || w[1] {
		t.Errorf("watched = %v", w)
	}
	m, ok := toRemote(film)
	if !ok || m.Library || !m.Watched || m.Pos != 0 {
		t.Errorf("film = %+v", m)
	}
}

func TestMarkWhilePlaying(t *testing.T) {
	f := setup(t)
	sh := show()
	sh.VideoID = "tt1:1:2"
	Progress(sh, 60, 1800, false)
	Flush(2 * time.Second)
	// Ticked off and added to the Library mid-play: the next push keeps both.
	Mark(sh, []string{"tt1:1:1"}, true)
	Library(sh, true)
	Flush(2 * time.Second)
	advance(pushEvery)
	Progress(sh, 300, 1800, false)
	Flush(2 * time.Second)
	it := f.last(t)
	if it["removed"] != false || it["temp"] != false {
		t.Errorf("Library add lost: removed %v temp %v", it["removed"], it["temp"])
	}
	field, _ := state(it)["watched"].(string)
	w, ok := decodeWatched(field, episodeIDs(sh.Videos))
	if !ok || !w[0] {
		t.Errorf("episode mark lost: %v", state(it)["watched"])
	}
	if state(it)["timeOffset"] != 300000.0 {
		t.Errorf("timeOffset = %v", state(it)["timeOffset"])
	}
}

func TestPullSaysExpiredOnce(t *testing.T) {
	f := setup(t)
	var got []string
	Notify = func(s string) { got = append(got, s) }
	t.Cleanup(func() { Notify = nil })
	f.errCode = 1
	Pull(true)
	Pull(true)
	if len(got) != 1 || !Expired() {
		t.Errorf("toasts %q, expired %v", got, Expired())
	}
	f.errCode = 2
	expired.Store(false)
	lastErr = ""
	Pull(true)
	if len(got) != 1 {
		t.Errorf("other failure toasted: %q", got)
	}
}

// An anime shown here with imdb episodes is kept under that imdb id on the
// account, where Cinemeta can look it up, and comes back to the kitsu title.
func TestAnimeUnderImdb(t *testing.T) {
	f := setup(t)
	runs++
	kit, tt := fmt.Sprintf("kitsu:9%d", runs), fmt.Sprintf("tt99%d", runs)
	var vs []stremio.Video
	for e := 1; e <= 3; e++ {
		vs = append(vs, stremio.Video{ID: fmt.Sprintf("%s:1:%d", tt, e), Season: 1, Episode: e})
	}
	tr := Track{ShowID: kit, VideoID: tt + ":1:2", Name: "Anime", Type: "series", Videos: vs}
	store.AddHistory(store.HistoryEntry{ID: kit, Type: "series", Name: "Anime", VideoID: tr.VideoID, Season: 1, Episode: 2}, 100)
	Progress(tr, 300, 1440, true)
	Flush(2 * time.Second)
	it := f.last(t)
	if it["_id"] != tt || state(it)["video_id"] != tt+":1:2" || !strings.Contains(it["poster"].(string), tt) {
		t.Fatalf("pushed %v", it)
	}
	// A favourite of the kitsu title, with no episode list, goes to the same item.
	Library(Track{ShowID: kit, VideoID: kit, Name: "Anime", Type: "series"}, true)
	Flush(2 * time.Second)
	if it := f.last(t); it["_id"] != tt || it["removed"] != false {
		t.Fatalf("library = %v", it)
	}
	if _, ok := f.items[kit]; ok {
		t.Fatal("made an item under the kitsu id")
	}
	// Changed on the website: back to the kitsu title here.
	mt := time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items[tt] = accItem(tt, "series", mt, `{"video_id":"`+tt+`:1:3","timeOffset":60000,"duration":1440000,"lastWatched":"`+mt+`"}`)
	Pull(true)
	if p, _, _ := store.GetPositionByEpisode(kit, 1, 3); p != 60 {
		t.Errorf("kitsu title S1E3 = %v", p)
	}
	if store.LocalID(tt, "") != kit || favsFor(tt) != 0 {
		t.Error("pulled into a second title")
	}
	// The first sign-in upload goes under the imdb id too.
	n, _ := Upload([]store.Local{{ID: kit, Name: "Anime", Type: "series", At: time.Now().Add(2 * time.Hour).Unix(),
		Watched: [][2]int{{1, 1}}}}, func(store.Local) []stremio.Video { return vs })
	if it := f.last(t); n != 1 || it["_id"] != tt {
		t.Errorf("upload %d = %v", n, it)
	}
}

// Looked up before it was ever played, then played: later marks with no
// episode list still find the imdb id.
func TestImdbLearnedFromPlay(t *testing.T) {
	f := setup(t)
	runs++
	kit, tt := fmt.Sprintf("kitsu:8%d", runs), fmt.Sprintf("tt88%d", runs)
	bare := Track{ShowID: kit, VideoID: kit, Name: "A", Type: "series"}
	if forAccount(bare).ShowID != kit {
		t.Fatal("mapped with nothing to go by")
	}
	Progress(Track{ShowID: kit, VideoID: tt + ":1:1", Name: "A", Type: "series"}, 300, 1440, true)
	Flush(2 * time.Second)
	Library(bare, true)
	Flush(2 * time.Second)
	if it := f.last(t); it["_id"] != tt {
		t.Errorf("library went to %v", it["_id"])
	}
}

func TestManualSync(t *testing.T) {
	f := setup(t)
	Manual.Store(true)
	t.Cleanup(func() { Manual.Store(false) })
	runs++
	id, old, other := fmt.Sprintf("tt66%d", runs), fmt.Sprintf("tt67%d", runs), fmt.Sprintf("tt68%d", runs)
	mt := time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items[old] = accItem(old, "movie", mt, `{"timeOffset":600000,"duration":5400000,"lastWatched":"`+mt+`"}`)
	f.items[other] = accItem(other, "movie", mt, `{"timeOffset":700000,"duration":5400000,"lastWatched":"`+mt+`"}`)
	movie := Track{ShowID: id, VideoID: id, Name: "Film", Type: "movie"}
	Progress(movie, 600, 5400, true)
	Library(movie, true)
	Wipe(Track{ShowID: old, VideoID: old, Name: "Old", Type: "movie"})
	wake()
	time.Sleep(100 * time.Millisecond) // the worker would have sent them by now
	if n, _ := Pull(true); n != 0 || f.putCount() != 0 || f.count("datastoreMeta") != 0 {
		t.Fatalf("talked to the account with auto sync off: %v", f.calls)
	}
	in, out, err := SyncNow([]store.Local{{ID: id, Name: "Film", Type: "movie", At: time.Now().Unix(), MovieWatched: true}},
		func(store.Local) []stremio.Video { return nil })
	if err != nil || in != 2 || out != 3 { // in: other and its Library favourite; out: the upload, Library and the delete
		t.Errorf("SyncNow = %d in, %d out, %v", in, out, err)
	}
	if it := state(f.last(t)); f.putCount() != 3 {
		t.Errorf("%d puts, last %v", f.putCount(), it)
	}
	if !strings.Contains(string(f.items[old]), `"timeOffset":0`) {
		t.Errorf("delete made with sync off not sent: %s", f.items[old])
	}
	// Turned back on: what waited goes up by itself.
	Library(movie, false)
	SetManual(false)
	time.Sleep(100 * time.Millisecond)
	if it := f.last(t); it["_id"] != id || it["removed"] != true {
		t.Errorf("after auto sync came back: %v", it)
	}
}

func localAcc(id string) (string, bool) {
	for _, l := range store.LocalTitles() {
		if l.ID == id {
			return l.Acc, true
		}
	}
	return "", false
}

// One device, two accounts: neither gets the other's history.
func TestAccountsKeptApart(t *testing.T) {
	f := setup(t)
	runs++
	fromA, mine, old := fmt.Sprintf("tt51%d", runs), fmt.Sprintf("tt52%d", runs), fmt.Sprintf("tt53%d", runs)
	cur.Store(nil)
	store.SetOwner("")
	store.AddHistory(store.HistoryEntry{ID: mine, Type: "movie", Name: "Mine", VideoID: mine}, 100)
	store.AddHistory(store.HistoryEntry{ID: old, Type: "movie", Name: "Old", VideoID: old}, 100)

	a := Session{Key: "ka", Email: "A@x"}
	SignIn(a)
	t.Cleanup(func() { store.SetOwner("") })
	// Watched here signed out, then played with A: still not A's alone.
	store.AddHistory(store.HistoryEntry{ID: old, Type: "movie", Name: "Old", VideoID: old}, 200)
	mt := time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items[fromA] = accItem(fromA, "movie", mt, `{"timeOffset":600000,"duration":5400000,"lastWatched":"`+mt+`"}`)
	Pull(true)
	if acc, ok := localAcc(fromA); !ok || acc != a.Tag() {
		t.Fatalf("pulled title tagged %q", acc)
	}
	if acc, _ := localAcc(mine); acc != "" {
		t.Errorf("signed-out title tagged %q", acc)
	}

	if acc, _ := localAcc(old); acc != "" {
		t.Errorf("signed-out title played with A, tagged %q", acc)
	}

	both := fromA + "0" // A's, then played signed out too
	store.AddHistory(store.HistoryEntry{ID: both, Type: "movie", Name: "Both", VideoID: both}, 100)
	SignOut()
	store.AddHistory(store.HistoryEntry{ID: mine, Type: "movie", Name: "Mine", VideoID: mine}, 100)
	if acc, _ := localAcc(mine); acc != "" {
		t.Errorf("played signed out, tagged %q", acc)
	}
	store.AddHistory(store.HistoryEntry{ID: both, Type: "movie", Name: "Both", VideoID: both}, 200)
	b := Session{Key: "kb", Email: "b@x"}
	SignIn(b)
	f.mu.Lock()
	delete(f.items, fromA)
	delete(f.items, old)
	f.mu.Unlock()
	ls := store.LocalTitles()
	for i := range ls {
		ls[i].MovieWatched = true // something worth sending
	}
	Upload(ls, func(store.Local) []stremio.Video { return nil })
	f.mu.Lock()
	_, leakA := f.items[fromA]
	_, leakBoth := f.items[both]
	_, up := f.items[mine]
	f.mu.Unlock()
	if leakA || leakBoth || !up {
		t.Errorf("to B: A's %v %v, signed-out title %v", leakA, leakBoth, up)
	}

	if n := store.AccountTitles(a.Tag()); n != 1 {
		t.Errorf("%d titles tagged A", n)
	}
	store.DropAccount(a.Tag())
	if _, ok := localAcc(fromA); ok {
		t.Error("A's title still here")
	}
	for _, id := range []string{mine, old, both} {
		if _, ok := localAcc(id); !ok {
			t.Errorf("%s, watched signed out, removed", id)
		}
	}
}

func TestTagWithoutEmail(t *testing.T) {
	a, b := Session{Key: "k1", Email: "your account"}, Session{Key: "k2", Email: "your account"}
	if a.Tag() == b.Tag() {
		t.Error("two accounts with no email share a tag")
	}
	if (Session{Key: "k1", Email: "A@x"}).Tag() != (Session{Key: "k2", Email: "a@x"}).Tag() {
		t.Error("one account, two tags")
	}
}

// With auto sync off, a change waits through a restart and a failed sync.
func TestManualPendingKept(t *testing.T) {
	f := setup(t)
	SetManual(true)
	t.Cleanup(func() { SetManual(false) })
	runs++
	id := fmt.Sprintf("tt54%d", runs)
	mt := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	f.items[id] = accItem(id, "movie", mt, `{"timeOffset":600000,"duration":5400000}`)
	Wipe(Track{ShowID: id, VideoID: id, Name: "Film", Type: "movie"})

	mu.Lock()
	marks = nil // quit and start again
	mu.Unlock()
	loadPending()

	f.fail(2)
	if _, out, _ := SyncNow(nil, nil); out != 0 || f.putCount() != 0 {
		t.Fatalf("sent %d through a failing server", out)
	}
	f.fail(0)
	if _, out, _ := SyncNow(nil, nil); out != 1 { // straight after: no waiting out the retry
		t.Errorf("out = %d, want the delete counted", out)
	}
	if !strings.Contains(string(f.items[id]), `"timeOffset":0`) {
		t.Errorf("delete not sent: %s", f.items[id])
	}
	if _, err := os.Stat(pendingFile()); err == nil {
		t.Error("sent changes still saved")
	}
}

// Stremio orders Continue Watching by _mtime: changes that aren't watching
// go just past the item's own, so the title doesn't jump to the front.
func TestQuietChangesKeepTheirPlace(t *testing.T) {
	f := setup(t)
	runs++
	id := fmt.Sprintf("tt49%d", runs)
	old := now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	f.items[id] = accItem(id, "series", old.Format("2006-01-02T15:04:05.000Z"),
		`{"video_id":"`+id+`:1:2","timeOffset":60000,"duration":1440000}`)
	tr := Track{ShowID: id, VideoID: id, Name: "Show", Type: "series", Videos: show().Videos}
	for i, step := range []func(){
		func() { Library(tr, true) },
		func() { Library(tr, false) },
		func() { Mark(tr, []string{"tt1:1:1"}, false) },
	} {
		step()
		Flush(2 * time.Second)
		it := f.last(t)
		want := old.Add(time.Duration(i+1) * time.Millisecond).Format("2006-01-02T15:04:05.000Z")
		if it["_mtime"] != want || state(it)["timeOffset"] != 60000.0 {
			t.Errorf("step %d: _mtime %v, want %v; %v", i, it["_mtime"], want, state(it))
		}
	}
	Mark(tr, []string{"tt1:1:1"}, true) // a tick is watching: to the front, as core does
	Flush(2 * time.Second)
	if mt, _ := time.Parse(time.RFC3339, f.last(t)["_mtime"].(string)); now().Sub(mt) > time.Minute {
		t.Errorf("tick stamped %v", mt)
	}
}
