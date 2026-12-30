package account

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// tmdbShow is a show played in a Stremio app through an addon with ids of its
// own, left part way in 2:2 with 1:1 and 2:1
// ticked.
func tmdbShow(t *testing.T, f *fakeAPI) (id, tt string, tr Track) {
	t.Helper()
	runs++
	id, tt = fmt.Sprintf("tmdb:55%d", runs), fmt.Sprintf("tt55%d", runs)
	for s := 1; s <= 2; s++ {
		for e := 1; e <= 3; e++ {
			tr.Videos = append(tr.Videos, stremio.Video{ID: fmt.Sprintf("%s:%d:%d", tt, s, e), Season: s, Episode: e})
		}
	}
	tr.ShowID, tr.Name, tr.Type = id, "Show", "series"
	was := Claimed
	Claimed = func(typ, _ string) (string, string) { return "https://addon.example", typ }
	t.Cleanup(func() { Claimed = was })
	f.items[id] = accItem(id, "series", "2026-12-16T10:00:00.000Z", `{"lastWatched":"2026-12-16T10:00:00.000Z","timesWatched":1,"timeOffset":600000,"duration":2400000,"video_id":"`+
		tt+`:2:2","watched":"`+encodeWatched([]bool{true, false, false, true, false, false}, episodeIDs(tr.Videos))+`"}`)
	return
}

func pullAll(t *testing.T) {
	t.Helper()
	if _, err := Pull(true); err != nil {
		t.Fatal(err)
	}
}

func onHome(id string) (out []string) {
	for _, c := range store.ContinueList(100) {
		if c.Entry.ID == id {
			out = append(out, fmt.Sprintf("%d:%d@%.0f", c.Entry.Season, c.Entry.Episode, c.Position))
		}
	}
	return
}

func TestPlaceOfAnAddonsShow(t *testing.T) {
	f := setup(t)
	id, _, _ := tmdbShow(t, f)
	has := Claimed
	Claimed = func(string, string) (string, string) { return "", "" }
	pullAll(t)
	if h := onHome(id); h != nil {
		t.Errorf("home = %v with no addon that opens it", h)
	}
	Claimed = has // installed
	AddonsChanged()
	pullAll(t)
	if h := onHome(id); !slices.Equal(h, []string{"2:2@600"}) {
		t.Errorf("home = %v", h)
	}
}

// An addon can number the episodes its own way.
func TestPlaceInAnAddonsOwnOrder(t *testing.T) {
	f := setup(t)
	id, tt, tr := tmdbShow(t, f)
	own := "own" + id[4:]
	f.items = map[string]json.RawMessage{own: accItem(own, "series", "2026-12-16T10:00:00.000Z",
		`{"lastWatched":"2026-12-16T10:00:00.000Z","timesWatched":1,"timeOffset":600000,"duration":2400000,"video_id":"`+tt+`:2:2"}`)}
	for i := range tr.Videos {
		tr.Videos[i].Season, tr.Videos[i].Episode = 1, i+1
	}
	Episodes = func(string) []stremio.Video { return tr.Videos }
	t.Cleanup(func() { Episodes = nil })
	pullAll(t)
	if h := onHome(own); !slices.Equal(h, []string{"1:5@600"}) {
		t.Errorf("home = %v", h)
	}
}

// Played on here, it stays the one title there.
func TestAddonsShowStaysOnItsItem(t *testing.T) {
	f := setup(t)
	id, tt, tr := tmdbShow(t, f)
	pullAll(t)
	ApplyBits(id, tr.Videos)
	tr.VideoID = tt + ":2:2"
	Finished(tr, 2400)
	Mark(tr, []string{tt + ":1:1"}, false)
	Flush(2 * time.Second)
	if f.items[tt] != nil {
		t.Error("a second copy under its imdb id")
	}
	if w := ticksOf(f.state(id), tr.Videos); !slices.Equal(w, []bool{false, false, false, true, true, false}) {
		t.Errorf("ticks = %v", w)
	}
}

// The account has it under both ids already: one title here with the ticks of
// both, and an untick reaches both.
func TestAddonsShowThereTwice(t *testing.T) {
	f := setup(t)
	id, tt, tr := tmdbShow(t, f)
	f.items[tt] = accItem(tt, "series", "2026-12-16T09:00:00.000Z", `{"lastWatched":"2026-12-16T09:00:00.000Z","timesWatched":1,"timeOffset":300000,"duration":2400000,"video_id":"`+
		tt+`:1:3","watched":"`+encodeWatched([]bool{true, true, false, false, false, false}, episodeIDs(tr.Videos))+`"}`)
	pullAll(t)
	if a, b := onHome(id), onHome(tt); len(a) != 1 || b != nil {
		t.Errorf("home = %v and %v", a, b)
	}
	ApplyBits(id, tr.Videos)
	if st := store.EpisodeStates(id); !st[[2]int{1, 1}].Watched || !st[[2]int{1, 2}].Watched || !st[[2]int{2, 1}].Watched {
		t.Errorf("episodes = %v", st)
	}
	tr.VideoID = tt + ":1:1"
	Mark(tr, []string{tt + ":1:1"}, false)
	Flush(2 * time.Second)
	for _, i := range []string{id, tt} {
		if w := ticksOf(f.state(i), tr.Videos); w[0] {
			t.Errorf("%s keeps the tick", i)
		}
	}
	if w := ticksOf(f.state(tt), tr.Videos); !w[1] {
		t.Error("lost another tick")
	}
}

// Ticked by its imdb id and unticked by the addon's before either went up: the
// tick there doesn't come back.
func TestUntickReachesACopyNotSentYet(t *testing.T) {
	f := setup(t)
	id, tt, tr := tmdbShow(t, f)
	pullAll(t)
	SetManual(true)
	t.Cleanup(func() { SetManual(false) })
	ep := []string{tt + ":1:2"}
	by := tr
	by.ShowID, by.VideoID, tr.VideoID = tt, ep[0], ep[0]
	Mark(by, ep, true)
	Mark(tr, ep, false)
	SetManual(false)
	Flush(2 * time.Second)
	for _, i := range []string{id, tt} {
		if f.items[i] == nil {
			continue
		}
		if w := ticksOf(f.state(i), tr.Videos); w[1] {
			t.Errorf("%s has the tick", i)
		}
	}
}

// Only ticked in a Stremio app, never played: opened here by its imdb id, the
// ticks show, and unticking reaches them.
func TestAddonsShowOnlyTicked(t *testing.T) {
	f := setup(t)
	id, tt, tr := tmdbShow(t, f)
	f.items[id] = accItem(id, "series", "2026-12-16T10:00:00.000Z", `{"lastWatched":"2026-12-16T10:00:00.000Z","video_id":null,"watched":"`+
		encodeWatched([]bool{true, true, false, false, false, false}, episodeIDs(tr.Videos))+`"}`)
	has := Claimed
	Claimed = func(string, string) (string, string) { return "", "" }
	pullAll(t)
	if to := store.KeptAs(tt); to != tt {
		t.Errorf("kept as %s with no addon that opens it", to)
	}
	Claimed = has // installed
	AddonsChanged()
	pullAll(t)
	ApplyBits(tt, tr.Videos)
	if st := store.EpisodeStates(tt); !st[[2]int{1, 1}].Watched || !st[[2]int{1, 2}].Watched {
		t.Errorf("episodes = %v", st)
	}
	tr.ShowID, tr.VideoID = tt, tt+":1:1"
	Mark(tr, []string{tt + ":1:1"}, false)
	Flush(2 * time.Second)
	if w := ticksOf(f.state(id), tr.Videos); w[0] || !w[1] {
		t.Errorf("ticks = %v", w)
	}
}

// Ticked here by its imdb id, a show the account has under the addon's: deleting
// it clears both.
func TestWipeAddonsShowThereTwice(t *testing.T) {
	f := setup(t)
	id, tt, tr := tmdbShow(t, f)
	pullAll(t)
	tr.ShowID, tr.VideoID = tt, tt+":1:3"
	ApplyBits(tt, tr.Videos)
	store.ToggleWatchedByEpisode(store.HistoryEntry{ID: tt, Name: "Show", Type: "series", Season: 1, Episode: 3, VideoID: tt + ":1:3"})
	Mark(tr, []string{tt + ":1:3"}, true)
	Flush(2 * time.Second)
	if w := ticksOf(f.state(tt), tr.Videos); !w[2] {
		t.Fatalf("ticks = %v", w)
	}
	Wipe(Track{ShowID: id, VideoID: id, Name: "Show", Type: "series"})
	Flush(2 * time.Second)
	for _, i := range []string{id, tt} {
		if w := ticksOf(f.state(i), tr.Videos); slices.Contains(w, true) {
			t.Errorf("%s keeps %v", i, w)
		}
	}
}

// After a restart too, with no row left in history to say which show it is.
func TestAddonsShowKeepsItsImdbID(t *testing.T) {
	for name, st := range map[string]string{
		"all ticked": `"video_id":"%s:2:3"`,
		"dismissed":  `"duration":2400000,"overallTimeWatched":900000,"video_id":"%s:2:2"`,
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			id, tt, tr := tmdbShow(t, f)
			dir := fmt.Sprintf("ids%d", runs)
			store.Open(dir, "")
			t.Cleanup(func() { store.Open("", "") })
			f.items[id] = accItem(id, "series", "2026-12-16T10:00:00.000Z", `{"lastWatched":"2026-12-16T10:00:00.000Z","timeOffset":0,`+fmt.Sprintf(st, tt)+`,"watched":"`+
				encodeWatched([]bool{true, true, true, true, true, true}, episodeIDs(tr.Videos))+`"}`)
			pullAll(t)
			store.Open("", "")
			store.Open(dir, "") // read from the file again
			clearImdbs()
			ApplyBits(tt, tr.Videos)
			if st := store.EpisodeStates(tt); !st[[2]int{1, 1}].Watched {
				t.Errorf("episodes = %v", st)
			}
			tr.ShowID, tr.VideoID = tt, tt+":1:1"
			Mark(tr, []string{tt + ":1:1"}, false)
			Flush(2 * time.Second)
			if w := ticksOf(f.state(id), tr.Videos); w[0] || !w[1] {
				t.Errorf("ticks = %v", w)
			}
		})
	}
}

func TestFavouriteStaysAShow(t *testing.T) {
	f := setup(t)
	id, tt, _ := tmdbShow(t, f)
	item := bytes.Replace(f.items[id], []byte(`"removed":false`), []byte(`"removed":true`), 1)
	f.items[id] = bytes.Replace(item, []byte(`"temp":false`), []byte(`"temp":true`), 1) // played, not in the Library
	store.ToggleFav(store.Favourite{ID: tt, Name: "Show", Type: "series", Source: "show"})
	store.AddHistory(store.HistoryEntry{ID: tt, Name: "Show", Type: "series", Source: "show", Season: 1, Episode: 1, VideoID: tt + ":1:1"}, 100)
	pullAll(t)
	for _, fv := range store.LoadFavs().Items {
		if fv.ID == id && fv.Source == "show" {
			return
		}
	}
	t.Errorf("favourites = %+v, want %s as a show", store.LoadFavs().Items, id)
}

// Cleared on another device, a show the account has under an addon's id only:
// sync now doesn't send what is still here to its imdb id.
func TestClearedAddonsShowStaysCleared(t *testing.T) {
	f := setup(t)
	id, tt, tr := tmdbShow(t, f)
	pullAll(t)
	ApplyBits(id, tr.Videos)
	f.items[id] = accItem(id, "series", "2026-12-16T11:00:00.000Z", `{"lastWatched":null,"video_id":null,"watched":null}`)
	pullAll(t)
	if _, _, err := SyncNow(store.LocalTitles(), func(store.Local) []stremio.Video { return tr.Videos }); err != nil {
		t.Fatal(err)
	}
	if f.items[tt] != nil {
		t.Errorf("ticks back as %v", ticksOf(f.state(tt), tr.Videos))
	}
	if s := f.state(id); s.Watched != nil && !noTicks(*s.Watched) {
		t.Errorf("ticks back in %s", id)
	}
}

// In the Library under its imdb id and played under the addon's: sync now
// doesn't put it in the Library a second time.
func TestAddonsShowIsOneFavourite(t *testing.T) {
	f := setup(t)
	id, tt, tr := tmdbShow(t, f)
	raw := f.items[id]
	delete(f.items, id)
	f.items[tt] = accItem(tt, "series", "2026-12-16T09:00:00.000Z", `{"lastWatched":"2026-12-16T09:00:00.000Z","timesWatched":1,"timeOffset":300000,"duration":2400000,"video_id":"`+tt+`:1:3"}`)
	pullAll(t)
	f.items[id] = json.RawMessage(strings.Replace(string(raw), `"removed":false`, `"removed":true,"temp":true`, 1))
	pullAll(t)
	store.ToggleWatchedByEpisode(store.HistoryEntry{ID: id, Name: "Show", Type: "series", Season: 2, Episode: 3, VideoID: tt + ":2:3"})
	for range 2 {
		if _, _, err := SyncNow(store.LocalTitles(), func(store.Local) []stremio.Video { return tr.Videos }); err != nil {
			t.Fatal(err)
		}
	}
	if inLibrary(id) || !inLibrary(tt) {
		t.Errorf("in the library: %s %v, %s %v", id, inLibrary(id), tt, inLibrary(tt))
	}
}

// Its last row deleted: opened by its imdb id, the show is still the same one.
func TestAddonsShowFoundWithoutItsRows(t *testing.T) {
	f := setup(t)
	id, tt, tr := tmdbShow(t, f)
	pullAll(t)
	for _, e := range store.LoadHistory().Items {
		if e.ID == id {
			store.ClearHistoryEntry(e)
		}
	}
	ApplyBits(tt, tr.Videos)
	if st := store.EpisodeStates(tt); !st[[2]int{1, 1}].Watched || !st[[2]int{2, 1}].Watched {
		t.Errorf("episodes = %v", st)
	}
}

// The account has a show twice, one copy only ticked and since cleared: what is
// watched here goes to the one played there.
func TestClearedCopyIsNotPlayedOn(t *testing.T) {
	f := setup(t)
	id, tt, tr := tmdbShow(t, f)
	kit := "kitsu:77" + id[7:]
	for i := range tr.Videos {
		tr.Videos[i].KitsuID, tr.Videos[i].KitsuEpisode = kit[6:], i+1
	}
	for _, c := range []struct{ cleared, played string }{{id, tt}, {tt, kit}, {kit, tt}} {
		f.items = map[string]json.RawMessage{c.cleared: accItem(c.cleared, "series", "2026-12-16T08:00:00.000Z",
			`{"watched":"`+encodeWatched([]bool{true, false, false, false, false, false}, episodeIDs(tr.Videos))+`"}`)}
		forgetSeen(true)
		pullAll(t)
		f.items[c.cleared] = accItem(c.cleared, "series", "2026-12-16T09:00:00.000Z", `{}`)
		pullAll(t)
		track := Track{ShowID: id, VideoID: tt + ":1:2", Type: "series", Videos: tr.Videos}
		if c.cleared != id {
			track.ShowID = tt
		} else {
			track.Videos = nil
		}
		forgetSeen(false) // as after a restart
		if a := forAccount(track).ShowID; a != c.cleared {
			t.Errorf("only %s there, cleared: goes to %s", c.cleared, a)
		}
		f.items[c.played] = accItem(c.played, "series", "2026-12-16T10:00:00.000Z",
			`{"lastWatched":"2026-12-16T10:00:00.000Z","timesWatched":1,"timeOffset":600000,"duration":2400000,"video_id":"`+c.played+`:1"}`)
		pullAll(t)
		for range 2 {
			if a := forAccount(track).ShowID; a != c.played {
				t.Errorf("played as %s there, %s cleared: goes to %s", c.played, c.cleared, a)
			}
			forgetSeen(false)
		}
	}
}

// A show taken out of the Library part way isn't offered on home, unless it has
// a place here already or goes back in.
func TestHomeLeavesOutShowTakenOut(t *testing.T) {
	f := setup(t)
	id, _, _ := tmdbShow(t, f)
	in := f.items[id]
	out := bytes.Replace(in, []byte(`"removed":false`), []byte(`"removed":true`), 1)
	at := func(raw []byte, mtime string) json.RawMessage {
		return bytes.Replace(raw, []byte(`"_mtime":"2026-12-16T10:`), []byte(`"_mtime":"2026-12-16T`+mtime+`:`), 1)
	}
	want := func(when string, places ...string) {
		t.Helper()
		pullAll(t)
		if h := onHome(id); !slices.Equal(h, places) {
			t.Errorf("%s: home = %v, want %v", when, h, places)
		}
		if !slices.ContainsFunc(store.LoadHistory().Items, func(e store.HistoryEntry) bool { return e.ID == id }) {
			t.Errorf("%s: not in history", when)
		}
	}
	f.items[id] = out
	want("taken out")
	f.items[id] = at(out, "11")
	want("read again")
	f.items[id] = at(in, "12")
	want("back in", "2:2@600")
	f.items[id] = at(out, "13")
	want("taken out later", "2:2@600")
	f.items[id] = bytes.Replace(at(out, "15"), []byte(`"lastWatched":"2026-12-16T10:`), []byte(`"lastWatched":"2026-12-16T14:`), 1)
	want("played on and taken out", "2:2@600")

	// Out as one item, still there as another.
	for _, ep := range []string{":2:2", ":1:2"} {
		id, tt, _ := tmdbShow(t, f)
		f.items[id] = at(bytes.Replace(f.items[id], []byte(`"removed":false`), []byte(`"removed":true`), 1), "11")
		f.items[tt] = accItem(tt, "series", "2026-12-16T09:00:00.000Z", `{"lastWatched":"2026-12-16T09:00:00.000Z","timesWatched":1,"timeOffset":1,"duration":2400000,"video_id":"`+tt+ep+`"}`)
		pullAll(t)
		if h := onHome(id); !slices.Equal(h, []string{ep[1:] + "@0"}) {
			t.Errorf("there as %s too, at %s: home = %v", tt, ep, h)
		}
	}
}

// Its history cleared here, a favourite is still the one the account has under
// the show's other id.
func TestClearedFavouriteKeepsItsOtherID(t *testing.T) {
	one := func(t *testing.T, clear func(Track)) (f *fakeAPI, id, tt string, isFav func() bool) {
		f = setup(t)
		id, tt, _ = tmdbShow(t, f)
		dir := "cleared" + id[5:]
		store.Open(dir, "")
		t.Cleanup(func() { store.Open("", "") })
		f.items[id] = bytes.Replace(f.items[id], []byte(`"removed":false,"temp":false`), []byte(`"removed":true,"temp":true`), 1)
		pullAll(t)
		f.items[tt] = accItem(tt, "series", "2026-12-16T09:00:00.000Z", `{}`)
		pullAll(t)
		isFav = func() bool {
			return slices.ContainsFunc(store.LoadFavs().Items, func(f store.Favourite) bool { return f.ID == id || f.ID == tt })
		}
		if !isFav() {
			t.Fatal("not a favourite")
		}
		clear(Track{ShowID: id, VideoID: id, Name: "Show", Type: "series"})
		Flush(2 * time.Second)
		store.Open("", "") // restarted
		store.Open(dir, "")
		clearImdbs()
		return
	}
	wipe := func(tr Track) { Wipe(tr); store.ClearShow(tr.ShowID) }
	all := func(Track) { store.ClearAllHistory(); WipeAll() }
	for name, clear := range map[string]func(Track){"one": wipe, "all": all, "both": func(tr Track) { wipe(tr); all(tr) }} {
		t.Run(name+", taken off there", func(t *testing.T) {
			f, id, tt, isFav := one(t, clear)
			f.items[tt] = bytes.Replace(accItem(tt, "series", "2027-12-16T09:00:00.000Z", `{}`), []byte(`"removed":false`), []byte(`"removed":true`), 1)
			pullAll(t)
			if isFav() {
				t.Error("still a favourite here")
			}
			if _, _, err := SyncNow(store.LocalTitles(), func(store.Local) []stremio.Video { return nil }); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(f.items[id]), `"removed":true`) || !strings.Contains(string(f.items[tt]), `"removed":true`) {
				t.Error("back in the Library")
			}
		})
		t.Run(name+", taken off here", func(t *testing.T) {
			f, id, tt, _ := one(t, clear)
			Library(Track{ShowID: id, VideoID: id, Name: "Show", Type: "series"}, false)
			Flush(2 * time.Second)
			if !strings.Contains(string(f.items[tt]), `"removed":true`) {
				t.Error("still in the Library")
			}
		})
	}
}

// A favourite here by the show's addon id, whose history the account has under
// its imdb id: after a restart it is still the one there.
func TestFavouriteByAddonIDKeepsItsImdbID(t *testing.T) {
	for _, by := range []string{"key", "upload"} {
		t.Run(by, func(t *testing.T) {
			f := setup(t)
			id, tt, tr := tmdbShow(t, f)
			dir := "byaddon" + id[5:]
			store.Open(dir, "")
			t.Cleanup(func() { store.Open("", "") })
			f.items = map[string]json.RawMessage{tt: accItem(tt, "series", "2026-12-16T10:00:00.000Z",
				`{"lastWatched":"2026-12-16T10:00:00.000Z","timesWatched":1,"timeOffset":600000,"duration":2400000,"video_id":"`+tt+`:2:2"}`)}
			f.items[tt] = bytes.Replace(f.items[tt], []byte(`"removed":false,"temp":false`), []byte(`"removed":true,"temp":true`), 1)
			pullAll(t)
			ApplyBits(id, tr.Videos)
			tr.VideoID = tt + ":1:1"
			Mark(tr, []string{tr.VideoID}, true)
			Flush(2 * time.Second)
			store.ToggleFav(store.Favourite{Name: "Show", ID: id, Type: "series", Source: "show"})
			none := func(store.Local) []stremio.Video { return tr.Videos }
			if by == "key" {
				Library(Track{ShowID: id, VideoID: id, Name: "Show", Type: "series"}, true)
				Flush(2 * time.Second)
			} else if _, err := Upload(store.LocalTitles(), none); err != nil {
				t.Fatal(err)
			}
			if !inLibrary(tt) {
				t.Fatalf("not in the Library: %s", f.items[tt])
			}
			store.Open("", "") // restarted
			store.Open(dir, "")
			clearImdbs()
			if _, _, err := SyncNow(store.LocalTitles(), none); err != nil {
				t.Fatal(err)
			}
			if f.items[id] != nil {
				t.Error("in the Library a second time")
			}
			Library(Track{ShowID: id, VideoID: id, Name: "Show", Type: "series"}, false)
			Flush(2 * time.Second)
			if inLibrary(tt) {
				t.Error("still in the Library once taken off here")
			}
		})
	}
}

// The account has it under both ids, and an episode was unticked elsewhere:
// signing in again here doesn't tick it on the other one.
func TestSignInAgainKeepsAnUntickOfBothCopies(t *testing.T) {
	f := setup(t)
	store.SetOwner(Current().Tag())
	t.Cleanup(func() { store.SetOwner("") })
	id, tt, tr := tmdbShow(t, f)
	at := func(mtime, st string, on ...bool) json.RawMessage {
		return accItem(tt, "series", mtime, `{"lastWatched":"2026-12-16T11:00:00.000Z","timesWatched":1,"timeOffset":1,"duration":2400000,"video_id":"`+tt+st+`","watched":"`+encodeWatched(on, episodeIDs(tr.Videos))+`"}`)
	}
	f.items[tt] = at("2026-12-16T11:00:00.000Z", ":1:3", false, true, false, false, false, false)
	pullAll(t)
	ApplyBits(id, tr.Videos)
	if !store.EpisodeStates(id)[[2]int{1, 2}].Watched {
		t.Fatal("not ticked")
	}
	f.items[tt] = at("2026-12-16T11:00:01.000Z", ":1:2", false, false, false, false, false, false)
	forgetSeen(true) // signed out and in
	pullAll(t)
	if _, err := Upload(store.LocalTitles(), func(store.Local) []stremio.Video { return tr.Videos }); err != nil {
		t.Fatal(err)
	}
	for _, x := range []string{id, tt} {
		if ticksOf(f.state(x), tr.Videos)[1] {
			t.Errorf("ticked again on %s", x)
		}
	}
}

// Left part way here under the imdb id before signing in, and next to watch on
// the account under another: the place here stays.
func TestFirstSignInKeepsPlaceNextUnderAnotherID(t *testing.T) {
	f := setup(t)
	_, _, tr := tmdbShow(t, f)
	for _, kitsu := range []bool{false, true} {
		runs++
		id, tt := fmt.Sprintf("tmdb:55%d", runs), fmt.Sprintf("tt55%d", runs)
		next, videos := tt+":1:2", slices.Clone(tr.Videos)
		for i := range videos {
			videos[i].ID = fmt.Sprintf("%s:%d:%d", tt, videos[i].Season, videos[i].Episode)
			if kitsu {
				videos[i].KitsuID, videos[i].KitsuEpisode = fmt.Sprintf("77%d", runs), i+1
			}
		}
		if kitsu {
			id = fmt.Sprintf("kitsu:77%d", runs)
			next = id + ":2"
			Episodes = func(string) []stremio.Video { return videos }
			t.Cleanup(func() { Episodes = nil })
		}
		store.AddHistory(store.HistoryEntry{Name: "Show", ID: tt, Type: "series", Source: "show", VideoID: tt + ":1:2", Season: 1, Episode: 2}, 0)
		store.UpdatePosition(tt+":1:2", 600, 2400)
		at := time.Now().Add(24 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
		f.items = map[string]json.RawMessage{id: accItem(id, "series", at,
			`{"lastWatched":"`+at+`","timesWatched":1,"timeOffset":1,"duration":2400000,"video_id":"`+next+`"}`)}
		forgetSeen(true)
		pullAll(t)
		if h := onHome(id); !slices.Equal(h, []string{"1:2@600"}) {
			t.Errorf("%s: home = %v", id, h)
		}
	}
}

// Marked as watched on Stremio by its tmdb id, which says nothing of its
// episodes: what was watched here under the imdb id still shows.
func TestMarkedShowDoesNotHideItsHistory(t *testing.T) {
	f := setup(t)
	id, tt, _ := tmdbShow(t, f)
	store.AddHistory(store.HistoryEntry{Name: "Show", ID: tt, Type: "series", Source: "show", VideoID: tt + ":1:1", Season: 1, Episode: 1}, 0)
	store.UpdatePosition(tt+":1:1", 2400, 2400)
	store.NoteSame(id, tt)
	f.items[id] = accItem(id, "series", "2026-12-16T10:00:00.000Z", `{"lastWatched":"2026-12-16T10:00:00.000Z","timesWatched":1}`)
	pullAll(t)
	if !store.EpisodeStates(id)[[2]int{1, 1}].Watched {
		t.Error("not ticked by its tmdb id")
	}
}

// Favourited offline by an addon's id, then watched, which moves it to its
// imdb id, then taken off again: none of it is a favourite once back.
func TestFavouriteTakenOffBeforeItWentUp(t *testing.T) {
	f := setup(t)
	id, tt, tr := tmdbShow(t, f)
	f.fail(503)
	show := Track{ShowID: id, VideoID: id, Name: "Show", Type: "series"}
	store.ToggleFav(store.Favourite{Name: "Show", ID: id, Type: "series", Source: "show"})
	Library(show, true)
	tr.VideoID = tt + ":1:1"
	store.AddHistory(store.HistoryEntry{Name: "Show", ID: id, Type: "series", Source: "show", Season: 1, Episode: 1, VideoID: tr.VideoID}, 10)
	Mark(tr, []string{tr.VideoID}, true)
	store.ToggleFav(store.Favourite{ID: id})
	Library(show, false)
	Flush(300 * time.Millisecond)
	f.fail(0)
	if _, _, err := SyncNow(store.LocalTitles(), func(store.Local) []stremio.Video { return tr.Videos }); err != nil {
		t.Fatal(err)
	}
	for _, x := range []string{id, tt} {
		if inLibrary(x) {
			t.Errorf("%s still a favourite on the account", x)
		}
	}
	if slices.ContainsFunc(store.LoadFavs().Items, func(x store.Favourite) bool { return x.ID == id || x.ID == tt }) {
		t.Error("still a favourite here")
	}
}
