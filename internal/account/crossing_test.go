package account

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// between runs do once, after the first call to method has been answered and
// before the answer arrives.
func between(t *testing.T, f *fakeAPI, method string, do func()) (wait func()) {
	t.Helper()
	var ran atomic.Bool
	done := make(chan struct{})
	serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		f.ServeHTTP(rec, r)
		if strings.HasSuffix(r.URL.Path, "/"+method) && !ran.Swap(true) {
			// What waits for this call to finish isn't waited for.
			go func() { do(); close(done) }()
			select {
			case <-done:
			case <-time.After(300 * time.Millisecond):
			}
		}
		w.WriteHeader(rec.Code)
		w.Write(rec.Body.Bytes())
	}))
	return func() { <-done }
}

// alone is an account without profiles on an empty device.
func alone(t *testing.T) *fakeAPI {
	t.Helper()
	f := profileSetup(t)
	f.set(func() { f.profiles = nil })
	cur.Store(&Session{Key: "k", Linked: true})
	return f
}

func (f *fakeAPI) state(id string) itemState {
	f.mu.Lock()
	defer f.mu.Unlock()
	var it struct{ State itemState }
	json.Unmarshal(f.items[id], &it)
	return it.State
}

func ticksOf(s itemState, vs []stremio.Video) []bool {
	w, _ := decodeWatched(deref(s.Watched), episodeIDs(vs))
	return w
}

// localShow is show() with 1:1 ticked here, as the upload lists it.
func localShow(t *testing.T) (Track, []store.Local) {
	t.Helper()
	tr := show()
	store.SetWatchedByEpisode(store.HistoryEntry{ID: "tt1", Name: "Show", Type: "series", Source: "show", Season: 1, Episode: 1, VideoID: "tt1:1:1"}, true)
	ls := store.LocalTitles()
	if len(ls) != 1 || len(ls[0].Watched) != 1 {
		t.Fatalf("listed %+v", ls)
	}
	return tr, ls
}

// Cleared everywhere while an upload still reads episode lists: it doesn't
// put the history back.
func TestClearAllDuringUpload(t *testing.T) {
	f := alone(t)
	tr, ls := localShow(t)
	n := 0
	Upload(ls, func(store.Local) []stremio.Video {
		if n++; n == 1 {
			store.ClearAllHistory()
			if err := WipeAll(); err != nil {
				t.Error(err)
			}
		}
		return tr.Videos
	})
	if w := ticksOf(f.state("tt1"), tr.Videos); slices.Contains(w, true) {
		t.Errorf("came back: %v", w)
	}
}

// A device that marks an episode while this one reads episode lists for an
// upload keeps its tick.
func TestUploadKeepsWhatChangesMeanwhile(t *testing.T) {
	f := alone(t)
	tr, ls := localShow(t)
	f.items["tt1"] = accItem("tt1", "series", iso(time.Unix(1000, 0)), `{}`)
	Upload(ls, func(store.Local) []stremio.Video {
		field := encodeWatched([]bool{false, false, false, true, true, true}, episodeIDs(tr.Videos))
		f.set(func() {
			f.items["tt1"] = accItem("tt1", "series", iso(time.Unix(2000, 0)), `{"watched":"`+field+`"}`)
		})
		return tr.Videos
	})
	if w := ticksOf(f.state("tt1"), tr.Videos); len(w) != 6 || !w[0] || !w[3] || !w[5] {
		t.Errorf("ticks = %v, want 1:1 and all of season 2", w)
	}
}

// Clear all pressed as a tick is on its way up: the title is cleared too.
func TestClearAllDuringPush(t *testing.T) {
	f := alone(t)
	tr := show()
	field := encodeWatched([]bool{true, true, true, true, true, true}, episodeIDs(tr.Videos))
	f.items["tt1"] = accItem("tt1", "series", iso(time.Unix(1000, 0)), `{"watched":"`+field+`"}`)
	wait := between(t, f, "datastoreGet", func() { WipeAll() })
	Mark(tr, []string{"tt1:1:2"}, true)
	Flush(3 * time.Second)
	wait()
	if w := ticksOf(f.state("tt1"), tr.Videos); slices.Contains(w, true) {
		t.Errorf("came back: %v", w)
	}
}

// A delete that waited, offline or with auto sync off, leaves what another
// device watched after it was made.
func TestWaitingDeleteLeavesWhatCameAfter(t *testing.T) {
	tr := show()
	film := Track{ShowID: "tt5", VideoID: "tt5", Name: "Film", Type: "movie"}
	field := encodeWatched([]bool{true, true, true, true, true, true}, episodeIDs(tr.Videos))
	for _, c := range []struct {
		name             string
		after, restarted bool
	}{{"watched since", true, true}, {"watched since, app open", true, false}, {"not since", false, false},
		// It may have gone up already, and what changed could be new ticks.
		{"not since, restarted", false, true}} {
		t.Run(c.name, func(t *testing.T) {
			f := alone(t)
			at := now().Add(-24 * time.Hour)
			put := func(at time.Time) {
				f.set(func() {
					f.items["tt1"] = accItem("tt1", "series", iso(at), `{"watched":"`+field+`","video_id":"tt1:2:3","lastWatched":"`+iso(at)+`"}`)
					f.items["tt5"] = accItem("tt5", "movie", iso(at), `{"timesWatched":1,"video_id":"tt5","lastWatched":"`+iso(at)+`"}`)
				})
			}
			put(at)
			if _, err := PullNow(); err != nil {
				t.Fatal(err)
			}
			SetManual(true)
			defer SetManual(false)
			Wipe(Track{ShowID: "tt1", VideoID: "tt1", Name: "Show", Type: "series"})
			Forget(film, nil)
			if c.restarted {
				mu.Lock()
				marks = nil
				mu.Unlock()
				loadPending()
			}
			advance(72 * time.Hour)
			if c.after {
				put(now().Add(-24 * time.Hour))
			} else {
				f.set(func() { // only its Library place changed
					f.items["tt1"] = accItem("tt1", "series", iso(now().Add(-24*time.Hour)), `{"watched":"`+field+`","lastWatched":"`+iso(at)+`"}`)
				})
			}
			if _, _, err := SyncNow(nil, nil); err != nil {
				t.Fatal(err)
			}
			if got := f.state("tt1").Watched != nil; got != (c.after || c.restarted) {
				t.Errorf("show still there = %v", got)
			}
			if got := f.state("tt5").TimesWatched > 0; got != c.after {
				t.Errorf("film still there = %v", got)
			}
			if Waiting() > 0 {
				t.Errorf("%d still wait", Waiting())
			}
		})
	}
}

// A stop still waiting to go up goes with the title deleted after it.
func TestDeleteTakesTheWaitingStop(t *testing.T) {
	f := alone(t)
	film := Track{ShowID: "tt5", VideoID: "tt5", Name: "Film", Type: "movie"}
	f.set(func() { f.down = true })
	Progress(film, 1000, 5400, true)
	Flush(time.Second)
	advance(time.Minute)
	Wipe(film)
	Flush(time.Second)
	f.set(func() { f.down = false })
	for range 4 {
		advance(20 * time.Minute)
		Flush(time.Second)
	}
	if s := f.state("tt5"); s.TimeOffset != 0 {
		t.Errorf("deleted, then back at %v ms", s.TimeOffset)
	}
}

// Nothing was cleared there, so it doesn't say so.
func TestClearAllSaysTheSignInRanOut(t *testing.T) {
	alone(t)
	expired.Store(true)
	defer expired.Store(false)
	if WipeAll() == nil {
		t.Error("no error")
	}
}

// A favourite kept here from one account isn't added to another's Library
// for being played there.
func TestFavouriteStaysWithItsAccount(t *testing.T) {
	f := alone(t)
	SignIn(Session{Key: "ka", ID: "ua", Linked: true})
	store.ToggleFav(store.Favourite{ID: "tt5", Name: "Film", Type: "movie"})
	SignOut(false)
	SignIn(Session{Key: "kb", ID: "ub", Linked: true})
	store.AddHistory(store.HistoryEntry{ID: "tt5", Type: "movie", Name: "Film", VideoID: "tt5"}, 100)
	store.UpdatePosition("tt5", 1000, 5400)
	if _, _, err := SyncNow(store.LocalTitles(), nil); err != nil {
		t.Fatal(err)
	}
	if it := f.last(t); it["_id"] != "tt5" || it["removed"] != true {
		t.Errorf("sent %v", it)
	}
}

// Ticked, then deleted, and the answer to both lost: sending them again
// doesn't take the tick for another device's.
func TestDeleteSentAgainStillDeletes(t *testing.T) {
	f := alone(t)
	film := Track{ShowID: "tt5", VideoID: "tt5", Name: "Film", Type: "movie"}
	f.set(func() {
		at := iso(now().Add(-24 * time.Hour))
		f.items["tt5"] = accItem("tt5", "movie", at, `{"timesWatched":1,"lastWatched":"`+at+`"}`)
	})
	if _, err := PullNow(); err != nil {
		t.Fatal(err)
	}
	var lost atomic.Int32
	serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/datastorePut") && lost.Add(1) == 1 {
			f.ServeHTTP(httptest.NewRecorder(), r)
			w.WriteHeader(503)
			return
		}
		f.ServeHTTP(w, r)
	}))
	SetManual(true)
	defer SetManual(false)
	Mark(film, nil, true)
	Forget(film, nil)
	advance(time.Hour)
	SyncNow(nil, nil)
	advance(time.Hour)
	if _, _, err := SyncNow(nil, nil); err != nil {
		t.Fatal(err)
	}
	if n := lost.Load(); n < 2 {
		t.Fatalf("%d tries", n)
	}
	if s := f.state("tt5"); s.TimesWatched != 0 {
		t.Errorf("watched %v times after a delete", s.TimesWatched)
	}
}

// A film ticked, then deleted, and the app closed before the answer came: the
// delete had gone up, and the tick doesn't undo it at the next start.
func TestTickBeforeSentDelete(t *testing.T) {
	film := Track{ShowID: "tt5", VideoID: "tt5", Name: "Film", Type: "movie"}
	for name, undo := range map[string]func(){
		"delete": func() { Wipe(film) },
		"untick": func() { Mark(film, nil, false) },
	} {
		t.Run(name, func(t *testing.T) {
			f := alone(t)
			SetManual(true)
			defer SetManual(false)
			Mark(film, nil, true)
			undo()
			advance(time.Minute)
			f.set(func() {
				f.items["tt5"] = accItem("tt5", "movie", iso(now()), `{"timesWatched":0,"video_id":"tt5"}`)
			})
			mu.Lock()
			marks = nil
			mu.Unlock()
			loadPending()
			if _, _, err := SyncNow(nil, nil); err != nil {
				t.Fatal(err)
			}
			if f.state("tt5").TimesWatched > 0 || Waiting() > 0 {
				t.Errorf("times %v, %d waiting", f.state("tt5").TimesWatched, Waiting())
			}
		})
	}
}
