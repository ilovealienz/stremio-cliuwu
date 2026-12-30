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

// A library file finished offline goes up as the last one played there, not as
// a title nothing was played of, and not over what was played since elsewhere.
func TestLibraryFileFinishedOffline(t *testing.T) {
	was := Claimed
	t.Cleanup(func() { Claimed = was })
	Claimed = func(_, id string) (string, string) { return "https://lib.example/", "other" }
	tr := Track{ShowID: "lib:1", VideoID: "lib:1:3", Name: "Pack", Type: "other"}

	finish := func(f *fakeAPI) {
		f.set(func() { f.down = true })
		Progress(tr, 1450, 1500, false)
		Finished(tr, 1500)
		Flush(2 * time.Second) // closing the app
		dropPending()          // and starting it again
		loadPending()
		f.set(func() { f.down = false })
	}
	f := setup(t)
	at := now()
	finish(f)
	advance(time.Hour)
	Flush(2 * time.Second)
	st := state(f.last(t))
	if st["video_id"] != tr.VideoID || st["flaggedWatched"] != 1.0 || st["timeOffset"] != 0.0 {
		t.Errorf("state = %v", st)
	}
	if lw, _ := time.Parse(time.RFC3339, st["lastWatched"].(string)); lw.Sub(at).Abs() > time.Minute {
		t.Errorf("watched at %v, want %v", lw, at)
	}

	f = setup(t)
	finish(f)
	advance(time.Hour)
	f.items["lib:1"] = accItem("lib:1", "other", iso(now()), `{"lastWatched":"`+iso(now())+`","video_id":"lib:1:5","timeOffset":300000,"duration":1500000}`)
	Flush(2 * time.Second)
	if n := f.putCount(); n != 0 {
		t.Errorf("another device's place written over: %v", state(f.last(t)))
	}
}

// A library deleted here and on the account stays gone: on this device when
// the account changes it for something else, at a new sign-in, and from home on
// another device that has it.
func TestDeletedLibraryStaysGone(t *testing.T) {
	was, files := Claimed, Files
	t.Cleanup(func() { Claimed, Files = was, files })
	Claimed = func(_, id string) (string, string) {
		if strings.HasPrefix(id, "gone:") {
			return "https://lib.example", "library"
		}
		return "", ""
	}
	Files = func(id, _ string) ([]string, error) { return []string{id + ":1", id + ":2"}, nil }
	row := func(id string) bool {
		return slices.ContainsFunc(store.LoadHistory().Items, func(e store.HistoryEntry) bool { return e.ID == id })
	}
	home := func(id string) bool {
		return slices.ContainsFunc(store.ContinueList(50), func(c store.ContinueItem) bool { return c.Entry.ID == id })
	}

	for _, how := range []string{"title", "file", "all", "all, only opened"} {
		t.Run(how, func(t *testing.T) {
			f := setup(t)
			runs++
			id := fmt.Sprintf("gone:%d", runs)
			vid, place := id+":2", 600000
			if how == "all, only opened" {
				place = 0
			}
			old := time.Now().Add(-time.Hour)
			f.items[id] = accItem(id, "library", iso(old), fmt.Sprintf(`{"timeOffset":%d,"duration":1440000,"lastWatched":%q,"video_id":%q}`, place, iso(old), vid))
			store.Open(fmt.Sprintf("one%d", runs), "")
			t.Cleanup(func() { store.Open("", "") })
			if Pull(true); !row(id) || !home(id) {
				t.Fatal("not in history to begin with")
			}
			before := seenAt(id)

			switch how {
			case "title":
				Wipe(Track{ShowID: id, VideoID: id, Name: "Pack", Type: "other"})
			case "file":
				Forget(Track{ShowID: id, VideoID: vid, Name: "Pack", Type: "other"}, []string{vid})
			default:
				if err := WipeAll(); err != nil {
					t.Fatal(err)
				}
			}
			Flush(2 * time.Second)

			// Another device, which still has it as it was.
			seenMu.Lock()
			seen[id] = before
			seenMu.Unlock()
			if Pull(true); home(id) {
				t.Error("still on another device's home")
			}

			store.ClearShow(id)
			f.set(func() { // put in the Library elsewhere, later
				var it map[string]any
				json.Unmarshal(f.items[id], &it)
				it["_mtime"] = iso(time.Now().Add(time.Hour))
				f.items[id], _ = json.Marshal(it)
			})
			if Pull(true); row(id) {
				t.Error("back once the account changed it")
			}

			store.Open(fmt.Sprintf("two%d", runs), "") // signed in again
			forgetSeen(true)
			if Pull(true); row(id) {
				t.Error("back at a new sign-in")
			}
		})
	}
}

// One played here signed out, only added to the Library on the account, was
// never deleted.
func TestLibraryPlayedOnlyHereStaysOnHome(t *testing.T) {
	was := Claimed
	t.Cleanup(func() { Claimed = was })
	Claimed = func(_, id string) (string, string) {
		if strings.HasPrefix(id, "here:") {
			return "https://lib.example", "library"
		}
		return "", ""
	}
	f := setup(t)
	runs++
	id := fmt.Sprintf("here:%d", runs)
	store.Open(fmt.Sprintf("here%d", runs), "")
	t.Cleanup(func() { store.Open("", "") })
	store.AddHistory(store.HistoryEntry{ID: id, Name: "Pack", Type: "other", Base: "https://lib.example", Episode: 1, VideoID: id + ":1"}, 0)
	store.UpdatePosition(id+":1", 600, 1440)
	for h := 1; h < 3; h++ {
		at := iso(time.Now().Add(time.Duration(h) * time.Hour))
		f.set(func() { f.items[id] = accItem(id, "library", at, fmt.Sprintf(`{"lastWatched":%q}`, at)) })
		Pull(true)
		if c := store.ContinueList(50); len(c) != 1 || c[0].Position != 600 {
			t.Fatalf("pull %d: home has %+v", h, c)
		}
	}
}

// A library pack deleted offline goes up at the next start before the addons
// have loaded, and is still closed.
func TestWaitingPackDeleteWithoutAddons(t *testing.T) {
	was := Claimed
	t.Cleanup(func() { Claimed = was })
	for _, op := range []string{"wipe", "forget", "forget all"} {
		t.Run(op, func(t *testing.T) {
			f := setup(t)
			Claimed = func(_, id string) (string, string) { return "https://lib.example", "library" }
			id := "lib:waits"
			f.items[id] = accItem(id, "library", iso(now().Add(-time.Hour)), `{"timeOffset":600000,"duration":1440000,"video_id":"`+id+`:1"}`)
			tr := Track{ShowID: id, VideoID: id + ":1", Name: "Pack", Type: "other"}
			SetManual(true) // as offline: it waits
			switch op {
			case "wipe":
				Wipe(tr)
			case "forget":
				Forget(tr, []string{id + ":1"})
			case "forget all":
				Forget(tr, nil)
			}
			if f.putCount() != 0 {
				t.Fatal("went up")
			}
			mu.Lock()
			marks = nil
			readMarks()
			n := len(marks)
			mu.Unlock()
			if n != 1 {
				t.Fatalf("%d waiting", n)
			}
			Claimed = nil
			SetManual(false)
			Flush(2 * time.Second)
			if v := state(f.last(t))["video_id"]; v != nil && v != "" {
				t.Errorf("video_id = %v", v)
			}
		})
	}
}

// A delete leaves a film on itself, and clear all leaves alone a pack of an
// addon this device doesn't have.
func TestDeleteLeavesOthersOpen(t *testing.T) {
	was := Claimed
	t.Cleanup(func() { Claimed = was })
	Claimed = nil
	f := setup(t)
	at := iso(now().Add(-time.Hour))
	f.items["tt2"] = accItem("tt2", "movie", at, `{"timeOffset":600000,"duration":5400000,"video_id":"tt2:x"}`)
	f.items["other:1"] = accItem("other:1", "library", at, `{"video_id":"other:1:1"}`)
	Wipe(Track{ShowID: "tt2", VideoID: "tt2", Name: "Film", Type: "movie"})
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["video_id"] != "tt2:x" || st["timeOffset"] != 0.0 {
		t.Errorf("film = %v", st)
	}
	n := f.putCount()
	if err := WipeAll(); err != nil {
		t.Fatal(err)
	}
	if f.putCount() != n {
		t.Errorf("sent %v", f.last(t))
	}
}

// A library favourited before signing in joins the account's Library too, as
// the addon has it, and none of its files count as watched there.
func TestUploadFavouriteLibrary(t *testing.T) {
	was := Claimed
	t.Cleanup(func() { Claimed = was })
	Claimed = func(typ, id string) (string, string) {
		if strings.HasPrefix(id, "pack:") && (typ == "other" || typ == "library") {
			return "https://lib.example", "library"
		}
		return "", ""
	}
	f := setup(t)
	store.ToggleFav(store.Favourite{Name: "Pulled", ID: "pack:1", Type: "other", Source: "other"})
	store.ToggleFav(store.Favourite{Name: "From its catalog", ID: "pack:2", Type: "library", Source: "other"})
	store.ToggleFav(store.Favourite{Name: "No addon", ID: "nope:1", Type: "other", Source: "other"})
	store.AddHistory(store.HistoryEntry{Name: "Pulled", ID: "pack:1", Type: "other", Source: "other", Base: "https://lib.example", Episode: 1, VideoID: "pack:1:1"}, 10)
	none := func(store.Local) []stremio.Video { return nil }
	titles := func() []store.Local { // not other tests'
		return slices.DeleteFunc(store.LocalTitles(), func(l store.Local) bool { return !strings.HasPrefix(l.ID, "pack:") && l.ID != "nope:1" })
	}
	if n, err := Upload(titles(), none); n != 2 || err != nil {
		t.Fatalf("sent %d, %v", n, err)
	}
	for _, id := range []string{"pack:1", "pack:2"} {
		var it struct {
			Type    string
			Removed bool
			State   struct{ TimesWatched, TimeOffset float64 }
		}
		if err := json.Unmarshal(f.items[id], &it); err != nil || it.Type != "library" || it.Removed || it.State.TimesWatched+it.State.TimeOffset != 0 {
			t.Errorf("%s: %s, %v", id, f.items[id], err)
		}
	}
	n := f.putCount()
	if _, _, err := SyncNow(titles(), none); err != nil || f.putCount() != n {
		t.Errorf("sent again: %d, %v", f.putCount()-n, err)
	}
}
