package account

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

func noVideos(store.Local) []stremio.Video { return nil }

func profileUser(id, email string) string {
	return `{"_id":"` + id + `","email":"` + email + `","premiumPrefs":{"userProfiles":{"main":{"name":"Master Profile"},"sub":{"name":"deez"}}}}`
}

func signInAs(t *testing.T, key string) Session {
	t.Helper()
	s, err := Who(key)
	if err != nil {
		t.Fatal(err)
	}
	s.Linked = true
	if err := SignIn(s); err != nil {
		t.Fatal(err)
	}
	return s
}

// Whatever email a profile has, nothing of one goes to another, and coming
// back to one finds its own titles again.
func TestProfilesKeptApart(t *testing.T) {
	for _, sub := range []string{"p@x.y", "", "q@x.y"} {
		t.Run("email "+sub, func(t *testing.T) {
			f := setup(t)
			t.Cleanup(func() { store.SetOwner("") })
			runs++
			film, waits, theirs := fmt.Sprintf("tt61%d", runs), fmt.Sprintf("tt62%d", runs), fmt.Sprintf("tt63%d", runs)
			f.users = map[string]string{"k1": profileUser("main", "p@x.y"), "k2": profileUser("sub", sub), "k3": profileUser("main", "p@x.y")}
			at := iso(now().Add(-time.Hour))
			main := map[string]json.RawMessage{film: accItem(film, "movie", at, `{"timesWatched":1,"lastWatched":"`+at+`"}`)}
			f.items = main

			a := signInAs(t, "k1")
			if a.Label() != "Master Profile" {
				t.Errorf("shown as %q", a.Label())
			}
			PullNow()
			f.set(func() { f.down = true })
			Mark(Track{ShowID: waits, VideoID: waits, Name: "F", Type: "movie"}, nil, true)
			Flush(time.Second)
			SignOut(false)

			f.set(func() {
				f.down = false
				f.items = map[string]json.RawMessage{theirs: accItem(theirs, "movie", at, `{"timesWatched":1,"lastWatched":"`+at+`"}`)}
			})
			if b := signInAs(t, "k2"); b.Label() != "deez" || b.Tag() == a.Tag() {
				t.Errorf("shown as %q, same tag %v", b.Label(), b.Tag() == a.Tag())
			}
			Flush(time.Second)
			ours := slices.DeleteFunc(store.LocalTitles(), func(l store.Local) bool { return l.ID != film && l.ID != waits })
			if _, _, err := SyncNow(ours, noVideos); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			if f.items[film] != nil || f.items[waits] != nil {
				t.Error("one profile's titles went to the other")
			}
			f.mu.Unlock()
			SignOut(false)

			f.set(func() { f.items = main })
			if signInAs(t, "k3").Tag() != a.Tag() {
				t.Error("the same profile, with a new key, isn't recognised")
			}
			SignOut(false)
		})
	}
}

// A session saved before ids were gets one, and keeps what was tagged for it.
func TestIdentify(t *testing.T) {
	f := setup(t)
	t.Cleanup(func() { store.SetOwner("") })
	runs++
	film, waits := fmt.Sprintf("tt64%d", runs), fmt.Sprintf("tt65%d", runs)
	f.users = map[string]string{"k1": profileUser("main", "p@x.y")}
	old := Session{Key: "k1", Email: "p@x.y", Linked: true}
	SignIn(old)
	store.AddHistory(store.HistoryEntry{ID: film, Type: "movie", Name: "F", VideoID: film}, 100)
	store.ToggleFav(store.Favourite{ID: film, Name: "F", Type: "movie"})
	f.set(func() { f.down = true })
	Mark(Track{ShowID: waits, VideoID: waits, Name: "F", Type: "movie"}, nil, true)
	Flush(time.Second)

	Identify(false)
	if Current() != old {
		t.Fatal("changed with no answer from stremio")
	}
	f.set(func() { f.down = false })
	Identify(false)
	s := Current()
	if s.ID != "main" || s.Profile != "Master Profile" || !s.Linked || s.Key != "k1" {
		t.Fatalf("session is %+v", s)
	}
	if acc, _ := localAcc(film); acc != s.Tag() {
		t.Error("history kept the old tag")
	}
	for _, x := range store.LoadFavs().Items {
		if x.ID == film && x.Acc != s.Tag() {
			t.Error("favourite kept the old tag")
		}
	}
	store.AddHistory(store.HistoryEntry{ID: film, Type: "movie", Name: "F", VideoID: film}, 200)
	if acc, _ := localAcc(film); acc != s.Tag() {
		t.Errorf("played since, tagged %q", acc)
	}
	var q savedQueue
	b, _ := os.ReadFile(pendingFile())
	if json.Unmarshal(b, &q); q.Acc != s.Tag() || len(q.Marks) != 1 {
		t.Errorf("waiting changes: %d for %q", len(q.Marks), q.Acc)
	}
	cur.Store(nil)
	if Load(); Current() != s {
		t.Error("not saved")
	}
	SignOut(false)
}
