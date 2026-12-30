package account

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

func TestUpload(t *testing.T) {
	f := setup(t)
	tr := show()
	field := encodeWatched([]bool{false, false, true, false, false, false}, episodeIDs(tr.Videos))
	old := time.Unix(1000, 0).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items["tt1"] = accItem("tt1", "series", old, `{"watched":"`+field+`","video_id":"tt1:1:2","timeOffset":5000,"timeWatched":7000}`)
	newer := time.Unix(1<<40/1000, 0).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items["tt3"] = json.RawMessage(`{"_id":"tt3","name":"x","type":"movie","removed":true,"temp":true,"_mtime":"` + newer + `","state":{"timeOffset":42000}}`)

	titles := []store.Local{
		{ID: "tt1", Name: "Show", Type: "series", At: 2000, LastWatched: 2000,
			Watched: [][2]int{{1, 1}}, Season: 1, Episode: 2, Pos: 100, Dur: 1400},
		{ID: "tt2", Name: "Film", Type: "movie", At: 3000, LastWatched: 3000, MovieWatched: true},
		{ID: "tt3", Name: "Liked", Type: "movie", At: 10, Fav: true, Pos: 1, Dur: 2},
		{ID: "tt4", Name: "Old", Type: "movie", At: 5},
		{ID: "tt5", Name: "Liked show", Type: "series", Fav: true},
		{ID: "local:x", Name: "Mine", Type: "movie", At: 9, MovieWatched: true},
	}
	asked := 0
	n, err := Upload(titles, func(l store.Local) []stremio.Video { asked++; return tr.Videos })
	if err != nil || n != 4 {
		t.Fatalf("Upload = %d, %v; want 4", n, err)
	}
	if asked != 1 {
		t.Errorf("episode list read %d times, want 1", asked)
	}
	got := map[string]map[string]any{}
	for _, p := range f.puts {
		got[p["_id"].(string)] = p
	}
	sh := state(got["tt1"])
	w, _ := decodeWatched(sh["watched"].(string), episodeIDs(tr.Videos))
	if !w[0] || w[1] || !w[2] {
		t.Errorf("watched = %v, want 1:1 added to the account's 1:3", w)
	}
	if sh["video_id"] != "tt1:1:2" || sh["timeOffset"] != 100000.0 || sh["duration"] != 1400000.0 || sh["timeWatched"] != 7000.0 {
		t.Errorf("series resume = %v", sh)
	}
	if mt := got["tt2"]["_mtime"]; mt != "1970-01-01T00:50:00.000Z" {
		t.Errorf("film stamped %v, want when it was watched here", mt)
	}
	if fm := state(got["tt2"]); fm["timesWatched"] != 1.0 || fm["flaggedWatched"] != 1.0 || got["tt2"]["removed"] != true {
		t.Errorf("film = %v", got["tt2"])
	}
	if l := got["tt3"]; l["removed"] != false || l["temp"] != false || state(l)["timeOffset"] != 42000.0 {
		t.Errorf("favourite = %v, want in the Library, account's progress kept", l)
	}
	if _, ok := got["tt4"]; ok {
		t.Error("title with nothing to send went up")
	}
}

// The item as read decides, not the list read before it.
func TestUploadGoesByTheItem(t *testing.T) {
	f := setup(t)
	newer := time.Unix(1<<40/1000, 0).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items["tt6"] = accItem("tt6", "movie", newer, `{"timeOffset":42000,"duration":5400000,"video_id":"tt6"}`)
	f.noMeta = true
	Upload([]store.Local{{ID: "tt6", Name: "Film", Type: "movie", At: 3000, Pos: 100, Dur: 5400}}, nil)
	for _, p := range f.puts {
		if p["_id"] == "tt6" && state(p)["timeOffset"] != 42000.0 {
			t.Errorf("an older resume point went over the account's: %v", state(p))
		}
	}
}

// Watched here before signing in, then on the TV: the ticks from here go up
// too, and the TV's resume point stays.
func TestUploadAddsTicksToNewer(t *testing.T) {
	f := setup(t)
	tr := show()
	ids := episodeIDs(tr.Videos)
	at := iso(time.Unix(5000, 0))
	f.items["tt1"] = accItem("tt1", "series", at, `{"watched":"`+encodeWatched([]bool{false, false, true, false, false, false}, ids)+
		`","video_id":"`+ids[3]+`","timeOffset":600000,"duration":1440000,"lastWatched":"`+at+`"}`)
	f.items["tt67"] = accItem("tt67", "movie", at, `{"video_id":"tt67","timeOffset":600000,"duration":5400000}`)
	l := []store.Local{
		{ID: "tt1", Name: "S", Type: "series", At: 2000, Watched: [][2]int{{1, 1}}, WatchedAt: []int64{2000}, Season: 1, Episode: 2, Pos: 100, Dur: 1440},
		{ID: "tt67", Name: "F", Type: "movie", At: 2000, MovieWatched: true, Done: true},
	}
	vids := func(store.Local) []stremio.Video { return tr.Videos }
	if n, err := Upload(l, vids); n != 2 || err != nil {
		t.Fatalf("Upload = %d, %v; want 2", n, err)
	}
	var m map[string]any
	json.Unmarshal(f.items["tt1"], &m)
	st := state(m)
	if w, _ := decodeWatched(st["watched"].(string), ids); !w[0] || w[1] || !w[2] {
		t.Errorf("watched = %v, want 1:1 added to the account's 1:3", w)
	}
	if st["video_id"] != ids[3] || st["timeOffset"] != 600000.0 {
		t.Errorf("resume point = %v, want the account's", st)
	}
	m = nil
	json.Unmarshal(f.items["tt67"], &m)
	if st := state(m); st["timesWatched"] != 1.0 || st["timeOffset"] != 600000.0 {
		t.Errorf("film = %v, want it watched with the account's resume point", st)
	}
	n := f.putCount()
	if Upload(l, vids); f.putCount() != n {
		t.Error("sent again with nothing new")
	}
}

// Synced here before and unticked on the TV since: uploading again after
// signing in leaves the account as it is.
func TestUploadKeepsNewerOfSynced(t *testing.T) {
	f := setup(t)
	tr := show()
	ids := episodeIDs(tr.Videos)
	at := iso(time.Unix(5000, 0))
	f.items["tt1"] = accItem("tt1", "series", at, `{"watched":"`+encodeWatched([]bool{false, false, true, false, false, false}, ids)+
		`","video_id":"`+ids[3]+`","timeOffset":600000,"duration":1440000,"lastWatched":"`+at+`"}`)
	l := []store.Local{{ID: "tt1", Name: "S", Type: "series", At: 2000, Watched: [][2]int{{1, 1}}, WatchedAt: []int64{2000},
		Season: 1, Episode: 2, Pos: 100, Dur: 1440, Acc: Current().Tag(), Synced: true}}
	n := f.putCount()
	Upload(l, func(store.Local) []stremio.Video { return tr.Videos })
	if f.putCount() != n {
		t.Error("sent a title the account has newer")
	}
}

// Sync now leaves alone a title it would send up unchanged: each write moves
// the item's time.
func TestSyncNowSkipsUnchanged(t *testing.T) {
	f := setup(t)
	newer := time.Unix(1<<40/1000, 0).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items["tt66"] = accItem("tt66", "movie", newer, `{"timeOffset":42000,"duration":5400000,"video_id":"tt66","timesWatched":1}`)
	upload(Current(), []store.Local{{ID: "tt66", Name: "Film", Type: "movie", At: 3000, MovieWatched: true}}, nil, map[string]int64{"tt66": 1000}, false)
	if f.putCount() != 0 {
		t.Error("an unchanged title was written")
	}
}

// A tick or untick made by hand is on the account once it went up. Sync now
// doesn't send the title again only for its date. It does for what is newer
// here than there: without its time on the item, an untick made elsewhere since
// would look older than the tick.
func TestSyncNowSkipsTicksSent(t *testing.T) {
	vs := []stremio.Video{{ID: "tt67:1:1", Season: 1, Episode: 1}, {ID: "tt67:1:2", Season: 1, Episode: 2}, {ID: "tt67:1:3", Season: 1, Episode: 3}}
	ep := func(n int) store.HistoryEntry {
		return store.HistoryEntry{ID: "tt67", Name: "Show", Type: "series", Season: 1, Episode: n, VideoID: vs[n-1].ID}
	}
	for _, c := range []struct {
		name string
		do   func()
		w    []bool // on the account
		want int
	}{
		{"one unticked", func() { store.SetWatchedByEpisode(ep(1), false) }, []bool{false, true, true}, 0},
		{"ticked again", func() { store.SetWatchedByEpisode(ep(1), true) }, []bool{true, true, true}, 1},
		{"played again", func() {
			store.AddHistory(ep(3), 0)
			store.UpdatePosition("tt67:1:3", 1430, 1440)
		}, []bool{true, true, true}, 1},
		{"opened again", func() { store.AddHistory(ep(3), 0) }, []bool{true, true, true}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := setup(t)
			store.ClearAllHistory()
			t.Cleanup(store.ClearAllHistory)
			store.SetSeasonWatched(stremio.Meta{ID: "tt67", Name: "Show", Type: "series"}, 1, vs, vs, true)
			mt := time.Now() // the season went up
			f.items["tt67"] = accItem("tt67", "series", iso(mt), `{"lastWatched":"`+iso(mt.Add(-time.Hour))+`","video_id":"tt67:1:3","watched":"`+encodeWatched(c.w, episodeIDs(vs))+`"}`)
			time.Sleep(1100 * time.Millisecond) // history counts in seconds
			c.do()
			mine := slices.DeleteFunc(store.LocalTitles(), func(l store.Local) bool { return l.ID != "tt67" })
			upload(Current(), mine, func(store.Local) []stremio.Video { return vs }, map[string]int64{"tt67": mt.UnixMilli()}, false)
			if n := f.putCount(); n != c.want {
				t.Errorf("sent %d times, want %d", n, c.want)
			}
		})
	}
}

// An anime the account has twice, played on another device: what came in from
// one item isn't sent on to the other.
func TestSyncNowLeavesOtherCopy(t *testing.T) {
	vs := []stremio.Video{{ID: "tt68:1:1", Season: 1, Episode: 1}, {ID: "tt68:1:2", Season: 1, Episode: 2}}
	raw := accItem("tt68", "series", "2026-12-01T10:00:00.000Z", `{"lastWatched":"2026-12-01T10:00:00.000Z","video_id":"tt68:1:1"}`)
	at := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	l := store.Local{ID: "tt68", Type: "series", At: at.Unix(), LastWatched: at.Unix(), Season: 1, Episode: 2, Pos: 300, Dur: 1440}
	for _, c := range []struct {
		synced time.Time
		sent   bool
	}{{at, false}, {at.Add(-time.Hour), true}} {
		b, err := uploadItem(raw, "tt68", l, func(store.Local) []stremio.Video { return vs }, at.Add(time.Hour), c.synced.UnixMilli())
		if err != nil || (b != nil) != c.sent {
			t.Errorf("synced at %v: sent %s, %v; want sent %v", c.synced, b, err, c.sent)
		}
	}
}

// A tick taken off on the website stays off after signing in again: with no
// sync since, the account's newer copy wins.
func TestUntickSurvivesSignInAgain(t *testing.T) {
	f := setup(t)
	tr := show()
	field := encodeWatched([]bool{false, true, false, false, false, false}, episodeIDs(tr.Videos))
	mt := now().Add(time.Hour).Format("2006-01-02T15:04:05.000Z")
	f.items["tt1"] = accItem("tt1", "series", mt, `{"watched":"`+field+`","video_id":"tt1:1:3"}`)
	at := now().Add(-24 * time.Hour).Unix()
	SyncNow([]store.Local{{ID: "tt1", Name: "Show", Type: "series", At: at, Watched: [][2]int{{1, 1}, {1, 2}}, WatchedAt: []int64{at, at}}},
		func(store.Local) []stremio.Video { return tr.Videos })
	var it map[string]any
	json.Unmarshal(f.items["tt1"], &it)
	w, _ := decodeWatched(state(it)["watched"].(string), episodeIDs(tr.Videos))
	if w[0] {
		t.Errorf("unticked episode came back: %v", w)
	}
}

// Watched before signing in, and in the account's Library: having pulled it
// as a favourite doesn't make the tick from here one the account has.
func TestUploadTicksOfPulledFavourite(t *testing.T) {
	f := setup(t)
	id := "tt7001"
	store.SetOwner("")
	store.ClearShow(id)
	store.SetWatchedByEpisode(store.HistoryEntry{ID: id, Name: "F", Type: "movie", Source: "movie", VideoID: id}, true)
	store.SetOwner(Current().Tag())
	t.Cleanup(func() { store.SetOwner("") })
	f.items[id] = accItem(id, "movie", iso(time.Now().Add(time.Minute)), `{}`)
	if _, err := PullNow(); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(store.LocalTitles(), func(l store.Local) bool { return l.ID == id && l.Fav })
	if i < 0 {
		t.Fatal("the favourite wasn't pulled")
	}
	if n, err := Upload(store.LocalTitles()[i:i+1], nil); n != 1 || err != nil {
		t.Fatalf("Upload = %d, %v; want 1", n, err)
	}
	var m map[string]any
	json.Unmarshal(f.items[id], &m)
	if state(m)["timesWatched"] != 1.0 || m["removed"] != false {
		t.Errorf("film = %v, want it watched and still in the Library", m)
	}
}

// Stremio dates a title's lastWatched when it's added to the Library, played
// or not. One part watched here before that keeps its place, and sends it up.
func TestAddedToLibraryIsNotWatched(t *testing.T) {
	f := setup(t)
	store.ClearAllHistory()
	t.Cleanup(store.ClearAllHistory)
	store.AddHistory(store.HistoryEntry{ID: "tt91", Name: "Film", Type: "movie", Source: "movie", VideoID: "tt91"}, 100)
	store.UpdatePosition("tt91", 900, 6000)
	added := time.Now().Add(time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
	clock.Store(time.Now().Add(time.Hour).UnixNano())
	b := accItem("tt91", "movie", added, `{"lastWatched":"`+added+`","timeOffset":0,"timesWatched":0,"duration":0,"video_id":null,"watched":null}`)
	f.items["tt91"] = json.RawMessage(strings.Replace(string(b), `"removed":true`, `"removed":false`, 1))
	if _, err := PullNow(); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := store.GetPosition("tt91"); p != 900 {
		t.Errorf("at %v after signing in, want 900", p)
	}
	here := slices.DeleteFunc(store.LocalTitles(), func(l store.Local) bool { return l.ID != "tt91" })
	if n, err := Upload(here, nil); n != 1 || err != nil {
		t.Fatalf("Upload = %d, %v; want 1", n, err)
	}
	if st := state(f.puts[len(f.puts)-1]); st["timeOffset"] != 900000.0 || st["duration"] != 6000000.0 || st["video_id"] != "tt91" {
		t.Errorf("sent %v, want the place here", st)
	}
}

// Stremio counts a show as played with each episode, and still says 1 ms for
// the next one.
func TestNextUpKeepsPlace(t *testing.T) {
	setup(t)
	store.ClearAllHistory()
	t.Cleanup(store.ClearAllHistory)
	store.AddHistory(store.HistoryEntry{ID: "tt92", Name: "Show", Type: "series", Source: "show", Season: 1, Episode: 3, VideoID: "tt92:1:3"}, 100)
	store.UpdatePosition("tt92:1:3", 600, 2400)
	at := time.Now().Add(time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
	r, ok := toRemote(accItem("tt92", "series", at, `{"lastWatched":"`+at+`","timeOffset":1,"timesWatched":3,"duration":2400000,"video_id":"tt92:1:3"}`))
	if !ok {
		t.Fatal("not read")
	}
	store.ApplyRemote([]store.Remote{r})
	if p, _, _ := store.GetPosition("tt92:1:3"); p != 600 {
		t.Errorf("at %v, want 600", p)
	}
}
