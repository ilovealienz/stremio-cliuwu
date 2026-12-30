package account

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

// onAccount is the episodes of t ticked on the account.
func onAccount(tb testing.TB, f *fakeAPI, items map[string]json.RawMessage, t Track) (out []string) {
	tb.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var it struct {
		State struct {
			Watched string `json:"watched"`
		} `json:"state"`
	}
	json.Unmarshal(items[t.ShowID], &it)
	ids := episodeIDs(t.Videos)
	w, _ := decodeWatched(it.State.Watched, ids)
	for i, on := range w {
		if on {
			out = append(out, ids[i])
		}
	}
	return out
}

// What is watched once the sign-in is known to have run out goes up after
// signing in again, like the change that found out.
func TestWatchedWhileExpired(t *testing.T) {
	f := profileSetup(t)
	openAs(t, "deez", "")
	tr := show()
	f.set(func() { f.errCode = 1 })
	Mark(tr, []string{"tt1:1:1"}, true)
	Flush(time.Second)
	if !Expired() {
		t.Fatal("not expired")
	}
	Mark(tr, []string{"tt1:1:2"}, true)
	tr.VideoID, tr.Next = "tt1:1:3", ""
	Progress(tr, 30, 1500, false)
	Finished(tr, 1500)
	Progress(tr, 1500, 1500, true)
	tr.VideoID = "tt1:2:1" // stopped in the credits
	Progress(tr, 1450, 1500, true)
	tr.VideoID = "tt1:2:2" // part way
	Progress(tr, 300, 1500, true)
	f.set(func() { f.errCode = 0 })
	advance(time.Minute)
	openAs(t, "deez", "")
	Flush(time.Second)
	want := []string{"tt1:1:1", "tt1:1:2", "tt1:1:3", "tt1:2:1"}
	if got := onAccount(t, f, f.profiles["deez"].items, tr); !slices.Equal(got, want) {
		t.Errorf("ticked %v, want %v", got, want)
	}
}

// A film finished as the sign-in runs out, or after it, is ticked once.
func TestFilmWatchedAsKeyExpires(t *testing.T) {
	f := profileSetup(t)
	openAs(t, "deez", "")
	film := func(id string) Track { return Track{ShowID: id, VideoID: id, Name: "Film", Type: "movie"} }
	f.set(func() { f.errCode = 1 })
	Finished(film("tt501"), 6000)
	Flush(time.Second)
	if !Expired() {
		t.Fatal("not expired")
	}
	Library(film("tt502"), true)
	Finished(film("tt502"), 6000)
	Progress(film("tt502"), 6000, 6000, true)
	f.set(func() { f.errCode = 0 })
	openAs(t, "deez", "")
	advance(time.Minute)
	Flush(time.Second)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range []string{"tt501", "tt502"} {
		var it struct {
			Removed bool `json:"removed"`
			State   struct {
				TimesWatched int `json:"timesWatched"`
			} `json:"state"`
		}
		json.Unmarshal(f.profiles["deez"].items[id], &it)
		if it.State.TimesWatched != 1 || it.Removed != (id == "tt501") {
			t.Errorf("%s: %+v", id, it)
		}
	}
}

// The same with auto sync off, then on again.
func TestWatchedWhileManual(t *testing.T) {
	f := setup(t)
	SetManual(true)
	t.Cleanup(func() { SetManual(false) })
	tr := show()
	Mark(tr, []string{"tt1:1:1"}, true)
	Finished(tr, 1500)
	SetManual(false)
	Flush(time.Second)
	want := []string{"tt1:1:1", "tt1:1:2"}
	if got := onAccount(t, f, f.items, tr); !slices.Equal(got, want) {
		t.Errorf("ticked %v, want %v", got, want)
	}
}

// Finished, started again and finished: the place it was left at in between
// isn't what the account ends up with.
func TestFinishedAgainWhileExpired(t *testing.T) {
	f := profileSetup(t)
	openAs(t, "deez", "")
	film := Track{ShowID: "tt501", VideoID: "tt501", Name: "Film", Type: "movie"}
	f.set(func() { f.errCode = 1 })
	Library(Track{ShowID: "tt502", VideoID: "tt502", Name: "Other", Type: "movie"}, true)
	Flush(time.Second)
	if !Expired() {
		t.Fatal("not expired")
	}
	Finished(film, 6000)
	Progress(film, 6000, 6000, true)
	advance(time.Hour)
	Progress(film, 1300, 6000, true)
	advance(time.Hour)
	Finished(film, 6000)
	Progress(film, 6000, 6000, true)
	f.set(func() { f.errCode = 0 })
	openAs(t, "deez", "")
	advance(time.Minute)
	Flush(time.Second)
	f.mu.Lock()
	defer f.mu.Unlock()
	it, err := parseItem(f.profiles["deez"].items["tt501"], Track{}, time.Time{})
	if err != nil || it.st.TimesWatched != 2 || it.st.TimeOffset != 0 {
		t.Errorf("%+v, %v", it.st, err)
	}
}
