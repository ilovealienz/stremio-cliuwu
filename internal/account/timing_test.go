package account

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Signing out while a sync now runs leaves what waits for the account in its
// file, for the next sign-in.
func TestSignOutDuringSyncKeepsWhatWaits(t *testing.T) {
	f := profileSetup(t)
	SetManual(true)
	defer SetManual(false)
	a := mainSession(t)
	SignIn(a)
	for _, id := range []string{"tt61", "tt62"} {
		Mark(Track{ShowID: id, VideoID: id, Name: "Film", Type: "movie"}, nil, true)
	}
	asked, out := make(chan struct{}), make(chan struct{})
	serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/datastoreGet") {
			f.ServeHTTP(w, r)
			return
		}
		select {
		case asked <- struct{}{}:
		default:
		}
		<-out // no answer until it's signed out
		w.WriteHeader(503)
	}))
	go func() {
		<-asked
		SignOut(false)
		close(out)
	}()
	if _, _, err := SyncNow(nil, nil); err == nil {
		t.Error("says all of it went")
	}
	serve(f)
	SignIn(a)
	if n := Waiting(); n != 2 {
		t.Fatalf("%d of 2 changes still wait", n)
	}
	SyncNow(nil, nil)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.profiles["main"].items) != 2 {
		t.Error("they didn't go up")
	}
}

// Auto sync turned off while a film watched to the end is still going up.
func TestAutoSyncOffKeepsAFinishedFilm(t *testing.T) {
	f := alone(t)
	f.set(func() { f.down = true })
	film := Track{ShowID: "tt63", VideoID: "tt63", Name: "Film", Type: "movie"}
	Progress(film, 5000, 5400, false)
	Finished(film, 5400)
	SetManual(true)
	defer SetManual(false)
	if Waiting() == 0 {
		t.Fatal("its tick doesn't wait")
	}
	f.set(func() { f.down = false })
	if _, _, err := SyncNow(nil, nil); err != nil {
		t.Fatal(err)
	}
	if f.state("tt63").TimesWatched == 0 {
		t.Error("sync now didn't send it")
	}
}

// Signing out with "remove" doesn't take away titles with a change that is
// still going up.
func TestRemoveWaitsForAChangeGoingUp(t *testing.T) {
	f := profileSetup(t)
	SignIn(mainSession(t))
	store.SetWatchedByEpisode(store.HistoryEntry{ID: "tt64", Type: "movie", Name: "Film", VideoID: "tt64"}, true)
	f.set(func() { f.onGet = func() { time.Sleep(3 * time.Second); f.noPut = true } })
	Mark(Track{ShowID: "tt64", VideoID: "tt64", Name: "Film", Type: "movie"}, nil, true)
	time.Sleep(gatherFor / 4)
	advance(gatherFor)
	wake()
	time.Sleep(100 * time.Millisecond)
	if err := SignOut(true); err == nil {
		t.Error("signed out")
	}
	if !slices.Equal(titles(), []string{"tt64"}) {
		t.Errorf("left here: %v", titles())
	}
	f.set(func() { f.noPut = false })
}

// The anime setting changed while an upload is under way: ids of one kind
// don't go into items of the other.
func TestAnimeSettingChangedDuringUpload(t *testing.T) {
	f := alone(t)
	Kitsu.Store(true)
	defer Kitsu.Store(false)
	all := cours("tt6500", "651", "652")
	l := store.Local{ID: "kitsu:651", Name: "A", Type: "series", At: now().Unix(), Watched: [][2]int{{1, 1}, {2, 1}}, WatchedAt: []int64{now().Unix(), now().Unix()}}
	wait := between(t, f, "datastoreGet", func() { Kitsu.Store(false) })
	if _, err := Upload([]store.Local{l}, func(store.Local) []stremio.Video { return all }); err == nil {
		t.Error("says all of it went")
	}
	wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, it := range f.items {
		if strings.HasPrefix(id, "kitsu:") && strings.Contains(string(it), `"watched":"tt`) {
			t.Errorf("%s has %s", id, it)
		}
	}
}

// Auto sync turned off while the stop after a watched episode is going up: the
// tick sent first doesn't leave the place behind.
func TestAutoSyncOffKeepsThePlace(t *testing.T) {
	f := setup(t)
	f.set(func() { f.raw, f.code = "down", 503 })
	tr := show()
	Finished(at(tr, "tt1:1:1"), 1500)
	Progress(at(tr, "tt1:1:2"), 484, 1500, true)
	SetManual(true)
	defer SetManual(false)
	advance(time.Hour)
	f.set(func() { f.raw, f.code = "", 0 })
	if _, _, err := SyncNow(nil, nil); err != nil {
		t.Fatal(err)
	}
	if s := f.state("tt1"); deref(s.VideoID) != "tt1:1:2" || s.TimeOffset != 484000 || !ticksOf(s, tr.Videos)[0] {
		t.Errorf("%s at %v, ticks %v", deref(s.VideoID), s.TimeOffset, ticksOf(s, tr.Videos))
	}
}

// Taken off on a phone, then off and on again here while the sync that reads it
// waits on another title's episode list: the last key press wins.
func TestFavouriteBackOnDuringSync(t *testing.T) {
	f := alone(t)
	add := func(id, typ, at, removed string) {
		f.items[id] = json.RawMessage(strings.Replace(string(accItem(id, typ, at, `{"timeOffset":0,"watched":"`+id+`:1:1:eJxjBAAAAgAC"}`)), `"removed":false`, `"removed":`+removed, 1))
	}
	add("kitsu:701", "movie", "2026-12-15T10:00:00.000Z", "false")
	if _, err := PullNow(); err != nil {
		t.Fatal(err)
	}
	if n := favsFor("kitsu:701"); n != 1 {
		t.Fatalf("%d favourites after the first sync", n)
	}
	add("kitsu:701", "movie", "2026-12-16T10:00:00.000Z", "true")
	add("kitsu:702", "series", "2026-12-16T10:00:00.000Z", "false")
	was := Episodes
	defer func() { Episodes = was }()
	pressed := false
	Episodes = func(id string) []stremio.Video {
		for _, on := range []bool{false, true} {
			if !pressed {
				store.ToggleFav(store.Favourite{ID: "kitsu:701", Name: "Film", Type: "movie"})
				Library(Track{ShowID: "kitsu:701", VideoID: "kitsu:701", Name: "Film", Type: "movie"}, on)
			}
		}
		pressed = true
		return nil
	}
	if _, err := PullNow(); err != nil {
		t.Fatal(err)
	}
	if !pressed {
		t.Fatal("no key was pressed during the sync")
	}
	Flush(2 * time.Second)
	if _, err := PullNow(); err != nil {
		t.Fatal(err)
	}
	var h itemHead
	json.Unmarshal(f.items["kitsu:701"], &h)
	if n := favsFor("kitsu:701"); n != 1 || h.Removed {
		t.Errorf("%d favourites here, off on the account: %v", n, h.Removed)
	}
}
