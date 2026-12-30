package account

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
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
	srv := startServer()
	code := m.Run()
	srv.Close()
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
	putItem("k", accItem(film, "movie", "2030-01-01T00:00:00.000Z", `{}`), nil)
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
	f.items["tt1"] = accItem("tt1", "series", iso(now().Add(-time.Hour)), `{}`)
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
		{"film watched", "movie", `{"timesWatched":1,"video_id":"tt1"}`, 0, true, true},
		{"film unticked on stremio", "movie", `{"flaggedWatched":1,"video_id":"tt1"}`, 0, false, false},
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
	if r, _ := toRemote(gone); r.Pos != 0 || r.Played || r.OldPos != 600 || r.OldDur != 5400 {
		t.Errorf("removed title = %+v", r)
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
	// Other apps save an addon's texts as they came.
	raw := strings.Replace(string(accItem("tt1", "movie", mt, `{}`)), `"N tt1"`, `"\u001b]0;x\u0007Film\nTwo"`, 1)
	if r, ok := toRemote(json.RawMessage(raw)); !ok || r.Name != "]0;xFilm Two" {
		t.Errorf("name %q", r.Name)
	}
	if _, ok := toRemote(accItem("tt1", "series", mt, `{"video_id":"tt1\u001b[2J:1:1"}`)); ok {
		t.Error("an id with an escape code used")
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
	mu.Lock()
	marks = nil // given up on
	mu.Unlock()
	Pull(true)
	if favsFor(id) != 1 {
		t.Fatal("an item skipped while its change waited is never read again")
	}
}

// An empty list from the server is a bad answer, not an emptied account.
func TestEmptyListKeepsSeen(t *testing.T) {
	f := setup(t)
	runs++
	id := fmt.Sprintf("tt74%d", runs)
	f.items[id] = accItem(id, "movie", time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z"), `{}`)
	Pull(true)
	gets := f.count("datastoreGet")
	f.noMeta = true
	if _, err := Pull(true); err == nil {
		t.Error("an empty list was taken")
	}
	f.noMeta = false
	Pull(true)
	if f.count("datastoreGet") != gets {
		t.Error("everything was read again after an empty list")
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
	f.items[old] = accItem(old, "movie", mt, `{"timeOffset":600000,"duration":5400000,"lastWatched":"`+iso(now().Add(-time.Hour))+`"}`)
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
	if err != nil || in != 3 || out != 3 { // in: other, and both Library favourites; out: the upload, Library and the delete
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

	a := Session{Key: "ka", ID: "ua", Email: "A@x"}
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
	SignOut(false)
	store.AddHistory(store.HistoryEntry{ID: mine, Type: "movie", Name: "Mine", VideoID: mine}, 100)
	if acc, _ := localAcc(mine); acc != "" {
		t.Errorf("played signed out, tagged %q", acc)
	}
	store.AddHistory(store.HistoryEntry{ID: both, Type: "movie", Name: "Both", VideoID: both}, 200)
	b := Session{Key: "kb", ID: "ub", Email: "b@x"}
	SignIn(b)
	f.mu.Lock()
	delete(f.items, fromA)
	delete(f.items, old)
	f.mu.Unlock()
	ls := store.LocalTitles()
	for i := range ls {
		ls[i].MovieWatched, ls[i].Listed = true, false // something worth sending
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

	if n := store.AccountTitles(a.Tag(), Syncable); n != 1 {
		t.Errorf("%d titles tagged A", n)
	}
	store.DropAccount(a.Tag(), Syncable)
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
	mt := iso(now())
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
	old := now().Add(-time.Hour + 500*time.Millisecond).UTC() // core compares whole seconds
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
		want := old.Truncate(time.Second).Add(time.Duration(i+1) * time.Second).Format("2006-01-02T15:04:05.000Z")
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

// Another device's clock running ahead mustn't make its older copy win.
func TestStampPastAClockAhead(t *testing.T) {
	f := setup(t)
	runs++
	id := fmt.Sprintf("tt48%d", runs)
	ahead := now().Add(time.Hour + 300*time.Millisecond).UTC()
	f.items[id] = accItem(id, "movie", ahead.Format("2006-01-02T15:04:05.000Z"), `{}`)
	Progress(Track{ShowID: id, VideoID: id, Name: "Film", Type: "movie"}, 600, 5400, true)
	Flush(2 * time.Second)
	want := ahead.Truncate(time.Second).Add(time.Second).Format("2006-01-02T15:04:05.000Z")
	if got := f.last(t)["_mtime"]; got != want {
		t.Errorf("_mtime %v, want %v", got, want)
	}
}

// A title only an installed addon knows syncs both ways while that addon
// claims it, and is read again once one does.
func TestAddonTitles(t *testing.T) {
	f := setup(t)
	runs++
	id := fmt.Sprintf("aio:dn%d", runs)
	mt := time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items[id] = accItem(id, "series", mt, `{"timeOffset":600000,"duration":1440000,"video_id":"`+id+`:1:3"}`)
	t.Cleanup(func() { Claimed = nil })

	Claimed = nil
	Pull(true)
	if _, ok := localAcc(id); ok {
		t.Fatal("pulled with no addon to open it")
	}
	Claimed = func(typ, i string) (string, string) {
		if strings.HasPrefix(i, "aio:") {
			return "https://aio.example", "series"
		}
		return "", ""
	}
	AddonsChanged()
	Pull(true)
	if p, _, _ := store.GetPositionByEpisode(id, 1, 3); p != 600 {
		t.Fatalf("addon title not pulled: at %v", p)
	}
	for _, l := range store.LocalTitles() {
		if l.ID == id && l.Base != "https://aio.example" {
			t.Errorf("base = %q", l.Base)
		}
	}
	for _, fv := range store.LoadFavs().Items {
		if fv.ID == id && fv.Base != "https://aio.example" {
			t.Errorf("favourite's base = %q", fv.Base)
		}
	}

	tr := Track{ShowID: id, VideoID: id + ":1:4", Name: "DN", Type: "series"}
	Progress(tr, 30, 1440, true)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["video_id"] != id+":1:4" {
		t.Errorf("addon title not pushed: %v", st)
	}
	n := f.putCount()
	Progress(Track{ShowID: "yt:x", VideoID: "yt:x", Name: "Clip", Type: "movie"}, 300, 1440, true)
	Flush(time.Second)
	if f.putCount() != n {
		t.Error("an id no addon claims went up")
	}
}

// A debrid library entry comes in as a list of files, by its place in it, and
// its files go up under the type its addon gives.
func TestLibraryEntries(t *testing.T) {
	f := setup(t)
	runs++
	id := fmt.Sprintf("aiostreams::library.torbox.%d", runs)
	files := []string{id + ":3", id + ":9", id + ":15"}
	Claimed = func(typ, i string) (string, string) {
		if strings.HasPrefix(i, "aiostreams::library") && (typ == "library" || typ == "other") {
			return "https://aio.example", "library"
		}
		return "", ""
	}
	Files = func(i, base string) ([]string, error) {
		if i == id && base == "https://aio.example" {
			return files, nil
		}
		return nil, nil
	}
	t.Cleanup(func() { Claimed, Files = nil, nil })
	mt := time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items[id] = json.RawMessage(fmt.Sprintf(`{"_id":%q,"name":"Death Note","type":"library","removed":true,"temp":true,"_mtime":%q,"state":{"timeOffset":600000,"duration":1440000,"video_id":%q}}`, id, mt, id+":15"))
	Pull(true)
	if p, _, _ := store.GetPositionByEpisode(id, 0, 3); p != 600 {
		t.Fatalf("third file at %v, want 600", p)
	}
	for _, l := range store.LocalTitles() {
		if l.ID == id {
			t.Fatalf("library entry offered for upload: %+v", l)
		}
	}

	nid := id + "x"
	Finished(Track{ShowID: nid, VideoID: nid + ":1", Name: "Pack", Type: "other"}, 1440)
	Flush(2 * time.Second)
	it := f.last(t)
	if it["_id"] != nid || it["type"] != "library" || state(it)["timesWatched"] != 0.0 {
		t.Errorf("file pushed as %v %v, timesWatched %v", it["_id"], it["type"], state(it)["timesWatched"])
	}
}

// Back to a version from before accounts and forward again: saving history
// there dropped the ticks still to be read.
func TestPullAfterOlderVersion(t *testing.T) {
	f := setup(t)
	tr := show()
	ids := episodeIDs(tr.Videos)
	at := time.Now().Add(time.Hour).Truncate(time.Second)
	f.items["tt1"] = accItem("tt1", "series", iso(at), `{"watched":"`+encodeWatched([]bool{true, true, false, false, false, false}, ids)+`","video_id":"`+ids[2]+`"}`)
	f.items["tt894"] = accItem("tt894", "movie", iso(at), `{"timesWatched":1,"video_id":"tt894","lastWatched":"`+iso(at)+`"}`)
	store.ClearAllHistory() // no longer marked as synced, as such a version leaves it
	store.AddHistory(store.HistoryEntry{ID: "tt1", Name: "Show", Type: "series", Season: 1, Episode: 3, VideoID: ids[2]}, 0)
	setSeen("tt1", at)
	setSeen("tt894", at) // deleted there

	Pull(true)
	if len(store.RemoteBits("tt1")) != 1 {
		t.Error("the account's ticks are gone for good")
	}
	if _, _, w := store.GetPosition("tt894"); w {
		t.Error("a title deleted there came back")
	}
	n := f.count("datastoreGet")
	if Pull(true); n != 1 || f.count("datastoreGet") != n {
		t.Errorf("%d reads, then %d; want one", n, f.count("datastoreGet"))
	}
}

// Each library entry's file list is asked for once, not at every launch, and
// one that didn't load is asked for again without going through them all.
func TestLibraryFilesAskedOnce(t *testing.T) {
	f := setup(t)
	runs++
	pre := fmt.Sprintf("lib%d:", runs)
	asked, down := 0, true
	Claimed = func(typ, id string) (string, string) {
		if strings.HasPrefix(id, pre) {
			return "https://lib.example", "other"
		}
		return "", ""
	}
	Files = func(id, base string) ([]string, error) {
		if asked++; down {
			return nil, &stremio.HTTPError{Code: 503}
		}
		return []string{id + ":a", id + ":b"}, nil
	}
	t.Cleanup(func() { Claimed, Files = nil, nil })
	mt := iso(time.Now().Add(time.Hour))
	for i := range 20 {
		id := fmt.Sprint(pre, i)
		f.items[id] = accItem(id, "other", mt, `{"timeOffset":600000,"duration":1440000,"video_id":"`+id+`:b"}`)
	}
	f.items[pre+"new"] = accItem(pre+"new", "other", mt, `{"video_id":"x"}`) // only in the Library

	Pull(true)
	if asked != downAfter {
		t.Errorf("asked an addon that's down %d times, want %d", asked, downAfter)
	}
	asked, down = 0, false
	Pull(true)
	if p, _, _ := store.GetPositionByEpisode(pre+"19", 0, 2); asked != 20 || p != 600 {
		t.Errorf("asked %d times, want 20; second file at %v", asked, p)
	}

	seenMu.Lock()
	seen = nil // started again
	seenMu.Unlock()
	AddonsChanged()
	reads := f.count("datastoreGet")
	if Pull(true); asked != 20 || f.count("datastoreGet") != reads {
		t.Errorf("asked again at the next launch: %d file lists, %d reads", asked-20, f.count("datastoreGet")-reads)
	}
	f.mu.Lock()
	f.items[pre+"1"] = accItem(pre+"1", "other", iso(time.Now().Add(2*time.Hour)), `{"timeOffset":900000,"duration":1440000,"video_id":"`+pre+`1:b"}`)
	f.mu.Unlock()
	Pull(true)
	if p, _, _ := store.GetPositionByEpisode(pre+"1", 0, 2); asked != 20 || p != 900 {
		t.Errorf("a file known here: asked %d more times, at %v", asked-20, p)
	}
}

// A library file opened on the account, with no play counted and nothing to
// resume, shows in history; one never opened doesn't.
func TestLibraryOpenedOnly(t *testing.T) {
	f := setup(t)
	runs++
	id := fmt.Sprintf("aiostreams::library.torbox.%d", runs)
	Claimed = func(typ, i string) (string, string) {
		if strings.HasPrefix(i, "aiostreams::library") {
			return "https://aio.example", "library"
		}
		return "", ""
	}
	Files = func(i, base string) ([]string, error) { return []string{i + ":1", i + ":2"}, nil }
	t.Cleanup(func() { Claimed, Files = nil, nil })
	mt := time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	lw := time.Now().Add(-time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items[id] = json.RawMessage(fmt.Sprintf(`{"_id":%q,"name":"Opened","type":"library","removed":false,"temp":false,"_mtime":%q,"state":{"timeOffset":0,"duration":1377,"timesWatched":0,"lastWatched":%q,"video_id":%q}}`, id, mt, lw, id+":2"))
	f.items[id+"n"] = json.RawMessage(fmt.Sprintf(`{"_id":%q,"name":"Never","type":"library","removed":false,"temp":false,"_mtime":%q,"state":{"timeOffset":0,"duration":0,"timesWatched":0,"lastWatched":%q,"video_id":%q}}`, id+"n", mt, lw, id+"n"))
	Pull(true)
	rows := map[string]int{}
	for _, e := range store.LoadHistory().Items {
		rows[e.ID] = e.Episode
	}
	if ep, ok := rows[id]; !ok || ep != 2 {
		t.Errorf("opened entry: row %v, file %d", ok, ep)
	}
	if _, ok := rows[id+"n"]; ok {
		t.Error("entry never opened has a row")
	}
}

// Marking a season on Stremio sets lastWatched to its last air date, even one
// to come: the show would stay on top of history until then.
func TestLastWatchedToCome(t *testing.T) {
	mt := now().Add(-time.Hour)
	r, _ := toRemote(accItem("tt1", "series", iso(mt), `{"lastWatched":"`+iso(mt.AddDate(1, 0, 0))+`","timesWatched":1,"video_id":"tt1:1:2"}`))
	if r.LastWatched != mt.Unix() {
		t.Errorf("last watched %v, changed %v", r.LastWatched, mt.Unix())
	}
}

// An episode finished on one device puts the next in continue watching on
// another.
func TestNextUpReachesOtherDevice(t *testing.T) {
	f := setup(t)
	runs++
	id := fmt.Sprintf("tt72%d", runs)
	Progress(Track{ShowID: id, VideoID: id + ":1:1", Name: "Show", Type: "series", Next: id + ":1:2"}, 1430, 1440, true)
	Flush(2 * time.Second)
	it := f.last(t)
	if s := state(it); s["timeOffset"] != 1.0 || s["video_id"] != id+":1:2" {
		t.Fatalf("sent %v", s)
	}
	raw, _ := json.Marshal(it)
	r, ok := toRemote(raw)
	if !ok || !r.Next {
		t.Fatalf("read back as %+v", r)
	}
	r.At = time.Now().Unix() + 60 // after other tests' deletes
	r.LastWatched = r.At
	store.ApplyRemote([]store.Remote{r})
	for _, c := range store.ContinueList(50) {
		if c.Entry.ID == id && c.Entry.Season == 1 && c.Entry.Episode == 2 && c.Position == 0 {
			return
		}
	}
	t.Error("the next episode isn't in continue watching")
}

// A show whose episodes were all unticked there isn't listed as ticked, and
// ticks read earlier but not opened yet go too.
func TestPullShowWithNothingTicked(t *testing.T) {
	f := setup(t)
	runs++
	id := fmt.Sprintf("tt89%d", runs)
	vs := []stremio.Video{{ID: id + ":1:1", Season: 1, Episode: 1}, {ID: id + ":1:2", Season: 1, Episode: 2}}
	at := time.Now().Add(time.Hour).Truncate(time.Second)
	listed := func() bool {
		return slices.ContainsFunc(store.HistoryShows(), func(s store.ShowSummary) bool { return s.ID == id })
	}
	pull := func(ticked bool) {
		at = at.Add(time.Minute)
		f.items[id] = accItem(id, "series", iso(at), `{"watched":"`+encodeWatched([]bool{ticked, false}, episodeIDs(vs))+`","timesWatched":2}`)
		if _, err := Pull(true); err != nil {
			t.Fatal(err)
		}
	}
	pull(false)
	if listed() {
		t.Error("listed with nothing ticked")
	}
	pull(true)
	if !listed() {
		t.Error("a ticked one isn't listed")
	}
	pull(false)
	if listed() || store.RemoteBits(id) != nil {
		t.Error("old ticks kept after they were taken off")
	}
}

// Taking a title out of the Library there leaves the place in it here, or the
// one another device got to. A device without the title doesn't get it.
func TestLibraryRemovalKeepsThePlace(t *testing.T) {
	f := alone(t)
	item := func(mt string, ms int, removed bool) {
		f.set(func() {
			f.items["tt9"] = json.RawMessage(fmt.Sprintf(`{"_id":"tt9","name":"F","type":"movie","removed":%v,"temp":false,"_ctime":"2026-01-01T00:00:00.000Z","_mtime":"%s","state":{"lastWatched":"%s","timeOffset":%d,"duration":5400000,"timesWatched":0,"flaggedWatched":0,"video_id":"tt9"}}`, removed, mt, mt, ms))
		})
		if _, err := Pull(true); err != nil {
			t.Fatal(err)
		}
	}
	at := func(want float64, rows int) {
		t.Helper()
		if p, _, _ := store.GetPositionByEpisode("tt9", 0, 0); p != want || len(store.ContinueList(5)) != rows {
			t.Errorf("at %v with %d rows, want %v with %d", p, len(store.ContinueList(5)), want, rows)
		}
	}
	item("2026-12-01T10:00:00.000Z", 1800000, true)
	at(0, 0)
	item("2026-12-02T10:00:00.000Z", 1800000, false)
	at(1800, 1)
	item("2026-12-03T10:00:00.000Z", 1800000, true)
	at(1800, 1)
	item("2026-12-04T10:00:00.000Z", 2400000, true)
	at(2400, 1)
	item("2026-12-05T10:00:00.000Z", 0, true) // cleared there: home doesn't offer it from 0:00
	at(0, 0)

	f.set(func() { // seen once and started again, before this device knew it
		f.items["tt8"] = json.RawMessage(`{"_id":"tt8","name":"G","type":"movie","removed":true,"temp":false,"_ctime":"2026-01-01T00:00:00.000Z","_mtime":"2026-12-05T10:00:00.000Z","state":{"lastWatched":"2026-12-05T10:00:00.000Z","timeOffset":1800000,"duration":5400000,"timesWatched":1,"flaggedWatched":1,"video_id":"tt8"}}`)
	})
	Pull(true)
	if p, _, seen := store.GetPositionByEpisode("tt8", 0, 0); p != 0 || !seen {
		t.Errorf("new here: at %v, watched %v", p, seen)
	}
}

// What another device did shows on home here at the next pull, before the show
// is opened and its ticks are read.
func TestHomeFollowsOtherDevices(t *testing.T) {
	id, at := "tt91", time.Now().Add(-time.Hour)
	vid := func(e int) string { return fmt.Sprintf("%s:1:%d", id, e) }
	var vs []stremio.Video
	for e := 1; e <= 4; e++ {
		vs = append(vs, stremio.Video{ID: vid(e), Season: 1, Episode: e, Released: "2020-01-01T00:00:00.000Z"})
	}
	// Ticks don't move lastWatched, playing does.
	item := func(f *fakeAPI, mins, watched, ep int, offset float64, flagged int, ticks ...int) {
		w := make([]bool, len(vs))
		for _, e := range ticks {
			w[e-1] = true
		}
		mt, lw := stamp(at.Add(time.Duration(mins)*time.Minute)), stamp(at.Add(time.Duration(watched)*time.Minute))
		f.set(func() {
			f.items[id] = json.RawMessage(fmt.Sprintf(`{"_id":%q,"name":"S","type":"series","removed":true,"temp":true,"_ctime":%q,"_mtime":%q,"state":{"lastWatched":%q,"timeOffset":%v,"duration":1440000,"timesWatched":0,"flaggedWatched":%d,"video_id":%q,"watched":%q}}`,
				id, mt, mt, lw, offset, flagged, vid(ep), encodeWatched(w, episodeIDs(vs))))
		})
		if _, err := Pull(true); err != nil {
			t.Fatal(err)
		}
	}
	home := func() string {
		out := ""
		for _, c := range store.ContinueList(5) {
			out += fmt.Sprintf("%s@%.0f", c.Entry.VideoID, c.Position)
		}
		return out
	}
	for _, c := range []struct {
		name, want, opened string
		then               func(f *fakeAPI)
	}{
		{"the last one finished", "", "", func(f *fakeAPI) { item(f, 5, 5, 4, 0, 1, 1, 2, 4) }},
		{"the current one ticked", vid(4) + "@0", vid(4) + "@0", func(f *fakeAPI) { item(f, 5, 1, 4, 1, 0, 1, 2, 3) }},
		{"the season ticked", "", "", func(f *fakeAPI) { item(f, 5, 1, 3, 0, 0, 1, 2, 3, 4) }},
		{"an episode ticked after a gap", vid(3) + "@600", vid(3) + "@600", func(f *fakeAPI) { item(f, 5, 1, 3, 600000, 0, 1, 2, 4) }},
		{"deleted", "", "", func(f *fakeAPI) { item(f, 5, 1, 3, 0, 0) }},
		{"deleted, then watched again", vid(2) + "@0", vid(2) + "@0", func(f *fakeAPI) {
			item(f, 5, 1, 3, 0, 0)
			item(f, 9, 9, 2, 1, 0, 1)
		}},
		{"finished with one skipped", "", vid(4) + "@0", func(f *fakeAPI) { item(f, 5, 5, 3, 0, 1, 1, 2, 3) }},
	} {
		f := alone(t)
		item(f, 1, 1, 3, 600000, 0, 1, 2)
		if got := home(); got != vid(3)+"@600" {
			t.Fatalf("%s: starts at %q", c.name, got)
		}
		c.then(f)
		if got := home(); got != c.want {
			t.Errorf("%s: home offers %q, want %q", c.name, got, c.want)
		}
		ApplyBits(id, vs)
		if got := home(); got != c.opened {
			t.Errorf("%s, once opened: home offers %q, want %q", c.name, got, c.opened)
		}
	}
}

// The rest of a season ticked on another device, after an episode played here:
// home doesn't go on with one of those. A season's last finished there is in
// history on a device that never had the show.
func TestSeasonDoneElsewhere(t *testing.T) {
	id := "tt92"
	var vs []stremio.Video
	for e := 1; e <= 4; e++ {
		vs = append(vs, stremio.Video{ID: fmt.Sprintf("%s:1:%d", id, e), Season: 1, Episode: e})
	}
	item := func(f *fakeAPI, at time.Time, ep, offset, flagged int, watched time.Duration, w ...bool) {
		mt, lw := stamp(at), stamp(at.Add(watched))
		f.set(func() {
			f.items[id] = json.RawMessage(fmt.Sprintf(`{"_id":%q,"name":"S","type":"series","removed":true,"temp":true,"_ctime":%q,"_mtime":%q,"state":{"lastWatched":%q,"timeOffset":%d,"duration":1440000,"timesWatched":0,"flaggedWatched":%d,"video_id":"%s:1:%d","watched":%q}}`,
				id, mt, mt, lw, offset, flagged, id, ep, encodeWatched(w, episodeIDs(vs))))
		})
		if _, err := Pull(true); err != nil {
			t.Fatal(err)
		}
	}
	play := func(pos float64) *fakeAPI {
		f := alone(t)
		if _, err := Pull(true); err != nil {
			t.Fatal(err)
		}
		store.AddHistory(store.HistoryEntry{ID: id, Name: "S", Type: "series", Source: "show", Season: 1, Episode: 2, EpisodeTotal: 4,
			VideoID: id + ":1:2", NextVideoID: id + ":1:3", NextSeason: 1, NextEpisode: 3}, 100)
		store.UpdatePosition(id+":1:2", pos, 1440)
		seenMu.Lock()
		loadSeen()
		seen[id] = time.Now().UnixMilli() // as this device sent it
		seenMu.Unlock()
		return f
	}
	f := play(1440)
	if c := store.ContinueTarget(); c == nil || c.Entry.Episode != 3 {
		t.Fatalf("starts at %+v", c)
	}
	item(f, time.Now().Add(5*time.Second), 2, 0, 0, 0, true, true, true, true)
	if c := store.ContinueTarget(); c != nil {
		t.Errorf("home offers %+v, all ticked there", c.Entry)
	}

	// Deleted there, then the same one watched again there.
	f = play(1440)
	item(f, time.Now().Add(5*time.Second), 2, 0, 0, 0)
	if c := store.ContinueTarget(); c != nil {
		t.Errorf("home offers %+v, deleted there", c.Entry)
	}
	item(f, time.Now().Add(9*time.Second), 3, 1, 0, 0, false, true)
	if c := store.ContinueTarget(); c == nil || c.Entry.Episode != 3 {
		t.Errorf("home offers %+v, want the episode after the one watched again", c)
	}

	// Left part way here, ticked there.
	f = play(600)
	item(f, time.Now().Add(5*time.Second), 3, 1, 0, -time.Hour, true, true)
	if c := store.ContinueTarget(); c == nil || c.Entry.Episode != 3 {
		t.Errorf("home offers %+v, want the episode after the one ticked", c)
	}

	f = alone(t)
	item(f, time.Now(), 4, 0, 1, 0, true, true, true, true)
	if h := store.LoadHistory().Items; len(h) != 1 || h[0].Episode != 4 || !h[0].Watched {
		t.Errorf("history has %+v, want the last episode", h)
	}
}

func TestTickedFrom(t *testing.T) {
	vs := []stremio.Video{}
	for _, se := range [][2]int{{1, 1}, {1, 2}, {2, 1}, {2, 2}, {2, 4}, {2, 5}} {
		vs = append(vs, stremio.Video{ID: fmt.Sprintf("tt5:%d:%d", se[0], se[1]), Season: se[0], Episode: se[1]})
	}
	ids := episodeIDs(vs)
	field := func(w ...bool) string { return encodeWatched(w, ids) }
	for _, c := range []struct {
		field string
		s, e  int
		to    int // 0 for not known to be watched
	}{
		{field(true, true, false, false, false, false), 1, 2, 2},
		{field(true, true, false, false, false, false), 1, 1, 2},
		{field(true, true, false, false, false, false), 1, 3, 0},
		{field(true, true, false, false, false, false), 2, 1, 0},
		{field(true, false, true, true, true, true), 2, 2, 5},  // no episode 3: the bits between are all set
		{field(true, false, false, true, true, true), 2, 2, 0}, // so can't be told here
		{field(false, false, true, false, false, true), 2, 1, 0},
		{field(true, true, true, false, false, false), 1, 1, 0}, // the anchor is in season 2
		{field(false, false, false, false, false, false), 1, 1, 0},
		{"undefined:1:eJxiAAQAAP//AAEAAQ==", 1, 1, 0},
		{"tt5:1:1:9:x", 1, 1, 0},
		{"", 1, 1, 0},
	} {
		if v, to, ok := tickedFrom(c.field, "tt5", c.s, c.e); ok != (c.to > 0) || ok && (to != c.to || v != fmt.Sprintf("tt5:%d:%d", c.s, to)) {
			t.Errorf("%s %d:%d: got %q %d %v, want to %d", c.field, c.s, c.e, v, to, ok, c.to)
		}
	}
}
