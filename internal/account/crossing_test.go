package account

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

// A stop still waiting to go up goes with the title deleted after it, and no
// other title's does.
func TestDeleteTakesTheWaitingStop(t *testing.T) {
	f := alone(t)
	film := Track{ShowID: "tt5", VideoID: "tt5", Name: "Film", Type: "movie"}
	f.set(func() { f.down = true })
	Progress(film, 1000, 5400, true)
	Progress(Track{ShowID: "tt6", VideoID: "tt6", Name: "Other", Type: "movie"}, 2000, 5400, true)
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
	if s := f.state("tt6"); s.TimeOffset != 2000000 {
		t.Errorf("the other film is at %v ms", s.TimeOffset)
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

// What's watched signed out of an account goes up when it is signed in again,
// but not what went up before and was unticked there, an untick made here, or
// anything to another account.
func TestSignedOutTicksGoBackToTheirAccount(t *testing.T) {
	for _, same := range []bool{true, false} {
		f := alone(t)
		clock.Store(time.Now().Add(-time.Hour).UnixNano())
		s := Session{Key: "k", ID: "u1", Linked: true}
		SignIn(s)
		tr := show()
		tick := func(id, typ string, e int, on bool) {
			store.SetWatchedByEpisode(store.HistoryEntry{ID: id, Name: "S", Type: typ, Season: min(e, 1), Episode: e, VideoID: "v" + id + fmt.Sprint(e)}, on)
		}
		tick("tt1", "series", 1, true)
		tick("tt5", "movie", 0, true)
		store.AddHistory(store.HistoryEntry{ID: "tt6", Name: "S", Type: "movie", VideoID: "vtt60"}, 100)
		SignOut(false)
		f.set(func() {
			f.items = map[string]json.RawMessage{ // 1:1 unticked there
				"tt1": accItem("tt1", "series", iso(time.Now()), `{"video_id":"tt1:1:1"}`),
				"tt5": accItem("tt5", "movie", iso(now()), `{"video_id":"tt5","timesWatched":1}`),
				"tt6": accItem("tt6", "movie", iso(time.Now().Add(time.Minute)), `{"video_id":"tt6"}`), // changed there since
			}
		})
		time.Sleep(3100 * time.Millisecond) // times are kept in seconds
		tick("tt1", "series", 2, true)
		tick("tt5", "movie", 0, false)
		tick("tt6", "movie", 0, true)
		clock.Store(time.Now().Add(time.Hour).UnixNano())
		if !same {
			s = Session{Key: "k2", ID: "u2", Linked: true}
		}
		SignIn(s)
		Pull(true)
		n, err := Upload(store.LocalTitles(), func(store.Local) []stremio.Video { return tr.Videos })
		if err != nil || (n > 0) != same {
			t.Errorf("same %v: %d sent, %v", same, n, err)
		}
		if got := ticksOf(f.state("tt1"), tr.Videos); same && !slices.Equal(got[:3], []bool{false, true, false}) || !same && f.state("tt1").Watched != nil {
			t.Errorf("same %v: ticks %v", same, got)
		}
		if f.state("tt5").TimesWatched != 1 {
			t.Errorf("same %v: an untick made signed out went up", same)
		}
		if got := f.state("tt6").TimesWatched == 1; got != same {
			t.Errorf("same %v: film ticked there: %v", same, got)
		}
	}
}

// outOfAccount is a device on account u1 with 1:1 of show() ticked on both
// sides, then signed out. in signs in to it again.
func outOfAccount(t *testing.T) (f *fakeAPI, tr Track, in func(upload bool)) {
	t.Helper()
	f, tr = alone(t), show()
	in = func(up bool) {
		t.Helper()
		clock.Store(time.Now().UnixNano())
		if err := SignIn(Session{Key: "k", ID: "u1", Linked: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := PullNow(); err != nil {
			t.Fatal(err)
		}
		if up {
			if _, err := Upload(store.LocalTitles(), func(store.Local) []stremio.Video { return tr.Videos }); err != nil {
				t.Fatal(err)
			}
		}
	}
	in(false)
	tickBoth(tr, 1, true)
	SignOut(false)
	time.Sleep(1100 * time.Millisecond) // times are kept in seconds
	return f, tr, in
}

// tickBoth is an episode of season 1 ticked or unticked by hand.
func tickBoth(tr Track, e int, on bool) {
	id := fmt.Sprint("tt1:1:", e)
	store.SetWatchedByEpisode(store.HistoryEntry{ID: "tt1", Name: "Show", Type: "series", Season: 1, Episode: e, VideoID: id}, on)
	Mark(tr, []string{id}, on)
	Flush(3 * time.Second)
}

// elsewhereUnticked has another device untick the whole show just now.
func (f *fakeAPI) elsewhereUnticked() {
	f.set(func() { f.items["tt1"] = accItem("tt1", "series", iso(time.Now()), `{"video_id":"tt1:1:1"}`) })
}

func (f *fakeAPI) wantTicks(t *testing.T, tr Track, when string, want ...bool) {
	t.Helper()
	got := make([]bool, len(want))
	copy(got, ticksOf(f.state("tt1"), tr.Videos))
	if !slices.Equal(got, want) {
		t.Errorf("%s: ticks %v, want %v", when, got, want)
	}
}

// What went up once isn't sent at every later sign-in: it may be unticked
// there since.
func TestSignedOutTicksGoUpOnce(t *testing.T) {
	f, tr, in := outOfAccount(t)
	tickBoth(tr, 2, true)
	in(true)
	f.wantTicks(t, tr, "signed in", true, true, false)
	SignOut(false)
	time.Sleep(1100 * time.Millisecond)
	f.elsewhereUnticked()
	in(true)
	f.wantTicks(t, tr, "again", false, false, false)
}

// After "not now", what was ticked signed in isn't taken for signed out, and
// an untick made signed out doesn't bring the rest back.
func TestOnlySignedOutTicksGoUpLater(t *testing.T) {
	f, tr, in := outOfAccount(t)
	tickBoth(tr, 2, true)
	in(false)
	tickBoth(tr, 3, true)
	f.wantTicks(t, tr, "not now", true, false, true)
	SignOut(false)
	time.Sleep(1100 * time.Millisecond)
	f.elsewhereUnticked()
	in(true)
	f.wantTicks(t, tr, "upload", false, true, false)

	SignOut(false)
	time.Sleep(1100 * time.Millisecond)
	f.elsewhereUnticked()
	// Opened again, one ticked before has nothing new.
	store.AddHistory(store.HistoryEntry{ID: "tt1", Name: "Show", Type: "series", Season: 1, Episode: 3, VideoID: "tt1:1:3"}, 100)
	store.UpdatePosition("tt1:1:3", 100, 3000)
	tickBoth(tr, 1, false)
	in(true)
	f.wantTicks(t, tr, "unticked signed out", false, false, false)
}

// Ticked signed out with the clock a year ahead: it still goes up.
func TestSignedOutTickWithAWrongClock(t *testing.T) {
	f, tr, in := outOfAccount(t)
	tickBoth(tr, 2, true)
	store.FlushHistory()
	file := filepath.Join(store.DataDir(), "history.json")
	b, _ := os.ReadFile(file)
	var h map[string]any
	json.Unmarshal(b, &h)
	sh := h["shows"].(map[string]any)["tt1"].(map[string]any)
	ahead := time.Now().AddDate(1, 0, 0).Unix()
	sh["out"], sh["seen_at"] = ahead, ahead
	sh["eps"].(map[string]any)["1:2"].(map[string]any)["t"] = ahead
	b, _ = json.Marshal(h)
	store.Open("elsewhere", "") // has it read again
	os.WriteFile(file, b, 0600)
	store.Open("", "")
	in(true)
	f.wantTicks(t, tr, "signed in", true, true, false)
}

// A change made signed in that the account had nothing to do for, such as an
// untick of what isn't ticked there, leaves the title newer here. That doesn't
// bring back what was unticked there.
func TestNewerHereDoesNotResendOldTicks(t *testing.T) {
	f, tr, in := outOfAccount(t)
	in(false)
	f.elsewhereUnticked()
	time.Sleep(1100 * time.Millisecond)
	store.SetWatchedByEpisode(store.HistoryEntry{ID: "tt1", Name: "Show", Type: "series", Season: 1, Episode: 3}, true)
	store.SetWatchedByEpisode(store.HistoryEntry{ID: "tt1", Name: "Show", Type: "series", Season: 1, Episode: 3}, false)
	SignOut(false)
	in(true)
	f.wantTicks(t, tr, "signed in", false, false, false)
}

// Taken out of the Library there, a title part way through isn't put back in
// Continue Watching by a later sign-in.
func TestRemovedTitleStaysOutAfterSigningIn(t *testing.T) {
	f, tr, in := outOfAccount(t)
	store.ClearShow("tt1") // the new history is no account's
	time.Sleep(1100 * time.Millisecond)
	tickBoth(tr, 1, true)
	store.AddHistory(store.HistoryEntry{ID: "tt1", Name: "Show", Type: "series", Season: 1, Episode: 2, VideoID: "tt1:1:2"}, 100)
	store.UpdatePosition("tt1:1:2", 1000, 3000)
	in(true)
	time.Sleep(1100 * time.Millisecond)
	f.set(func() {
		var m map[string]any
		json.Unmarshal(f.items["tt1"], &m)
		m["removed"], m["temp"], m["_mtime"] = true, false, iso(time.Now())
		f.items["tt1"], _ = json.Marshal(m)
	})
	if _, err := PullNow(); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := store.GetPositionByEpisode("tt1", 1, 2); p != 1000 {
		t.Errorf("at %v here", p)
	}
	SignOut(false)
	in(true)
	var h itemHead
	f.set(func() { json.Unmarshal(f.items["tt1"], &h) })
	if !h.Removed || h.Temp {
		t.Errorf("removed %v, temp %v", h.Removed, h.Temp)
	}
}

// A title taken out of the Library part way, favourited again here: it is on
// home again, at the place it has there.
func TestFavouritedAgainIsBackOnHome(t *testing.T) {
	item := func(id, typ, video string, times int) json.RawMessage {
		raw := accItem(id, typ, "2026-12-16T10:00:00.000Z", fmt.Sprintf(
			`{"lastWatched":"2026-12-16T10:00:00.000Z","timesWatched":%d,"timeOffset":600000,"duration":2400000,"video_id":%q}`, times, video))
		return bytes.Replace(raw, []byte(`"removed":false`), []byte(`"removed":true`), 1)
	}
	for _, c := range []struct {
		typ, video, want string
		times            int
	}{{"series", ":1:2", "1:2@600", 0}, {"series", ":1:2", "1:2@600", 1}, {"movie", "", "0:0@600", 0}, {"movie", "", "", 1}} {
		for _, by := range []string{"key", "sign-in"} {
			f := setup(t)
			runs++
			id := fmt.Sprintf("tt74%d", runs)
			f.items[id] = item(id, c.typ, id+c.video, c.times)
			var want []string
			if c.want != "" {
				want = []string{c.want}
			} else { // with no place there, it isn't read again
				f.items[id] = bytes.Replace(f.items[id], []byte("600000"), []byte("0"), 1)
			}
			pullAll(t)
			if h := onHome(id); len(h) > 0 {
				t.Fatalf("%v: home = %v before", c, h)
			}
			store.ToggleFav(store.Favourite{Name: "N", ID: id, Type: c.typ, Source: "show"})
			if by == "key" {
				Library(Track{ShowID: id, VideoID: id, Name: "N", Type: c.typ}, true)
				Flush(2 * time.Second)
			} else if _, err := Upload(slices.DeleteFunc(store.LocalTitles(), func(l store.Local) bool { return l.ID != id }), nil); err != nil {
				t.Fatal(err)
			}
			forgetSeen(false) // as after a restart
			n := f.count("datastoreGet")
			pullAll(t)
			if h := onHome(id); !slices.Equal(h, want) {
				t.Errorf("%v by %s: home = %v", c, by, h)
			}
			pullAll(t)
			if got := f.count("datastoreGet") - n; got != len(want) {
				t.Errorf("%v by %s: read %d times", c, by, got)
			}
		}
	}
}

// Once a title was watched signed out, a place from signed-in play that didn't
// go up, such as offline, still goes up at the next sign-in.
func TestUnsentPlaceOfTitleOnceSignedOut(t *testing.T) {
	f, tr, in := outOfAccount(t)
	tickBoth(tr, 2, true)
	in(true)
	time.Sleep(1100 * time.Millisecond)
	store.AddHistory(store.HistoryEntry{ID: "tt1", Name: "Show", Type: "series", Season: 1, Episode: 3, VideoID: "tt1:1:3"}, 100)
	store.UpdatePosition("tt1:1:3", 1000, 3000)
	SignOut(false)
	in(true)
	if st := f.state("tt1"); deref(st.VideoID) != "tt1:1:3" || st.TimeOffset != 1000000 {
		t.Errorf("at %v of %v", st.TimeOffset, deref(st.VideoID))
	}
	f.wantTicks(t, tr, "again", true, true, false)
}

// Signed in without being asked to upload, as by way of another profile: sync
// now sends a signed-out tick even if the title changed there since.
func TestSyncNowSendsSignedOutTickOlderThanThere(t *testing.T) {
	f, tr, in := outOfAccount(t)
	tickBoth(tr, 2, true)
	time.Sleep(1100 * time.Millisecond)
	f.elsewhereUnticked()
	in(false)
	f.wantTicks(t, tr, "signed in", false, false, false)
	for range 2 {
		if _, _, err := SyncNow(store.LocalTitles(), func(store.Local) []stremio.Video { return tr.Videos }); err != nil {
			t.Fatal(err)
		}
		f.wantTicks(t, tr, "synced", false, true, false)
	}
	time.Sleep(1100 * time.Millisecond)
	f.elsewhereUnticked()
	if _, _, err := SyncNow(store.LocalTitles(), func(store.Local) []stremio.Video { return tr.Videos }); err != nil {
		t.Fatal(err)
	}
	f.wantTicks(t, tr, "unticked there", false, false, false)
}
