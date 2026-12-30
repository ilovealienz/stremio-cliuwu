package account

import (
	"slices"
	"testing"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// A sync that is still going when someone else signs in sends them nothing,
// and the account it is for gets nothing of theirs.
func TestSyncStaysWithItsAccount(t *testing.T) {
	none := func(store.Local) []stremio.Video { return nil }
	watch := func(id string) {
		store.AddHistory(store.HistoryEntry{ID: id, Type: "movie", Name: "Film", VideoID: id}, 100)
		store.UpdatePosition(id, 5400, 5400)
	}
	for _, how := range []string{"sync now", "upload"} {
		for _, method := range []string{"datastoreMeta", "datastoreGet"} {
			f := profileSetup(t)
			f.set(func() {
				f.keys["other-key"] = "deez"
				f.profiles["main"].items["tt9"] = watched("tt9")
			})
			a, b := mainSession(t), Session{Key: "other-key", ID: "u2", Linked: true}
			SignIn(b)
			watch("tt71") // b's, kept here
			SignOut(false)
			watch("tt70") // no one's
			SignIn(a)
			ls := store.LocalTitles()
			wait := between(t, f, method, func() { SignOut(false); SignIn(b) })
			if how == "upload" {
				Upload(ls, none)
			} else if _, _, err := SyncNow(ls, none); err == nil {
				t.Errorf("%s, %s: says all of it went", how, method)
			}
			wait()
			f.mu.Lock()
			if f.profiles["main"].items["tt71"] != nil {
				t.Errorf("%s, %s: b's title went to a", how, method)
			}
			if f.profiles["deez"].items["tt70"] != nil {
				t.Errorf("%s, %s: went to b, who wasn't asked", how, method)
			}
			f.mu.Unlock()
		}
	}
}

// Signed out and in again, or on another profile and back, while the account
// was being read: the key is the same but what was known of it isn't.
func TestBackDuringAPull(t *testing.T) {
	for _, how := range []string{"sign out", "switch"} {
		f := profileSetup(t)
		f.set(func() { f.profiles["main"].items["tt5"] = watched("tt5") })
		a := mainSession(t)
		SignIn(a)
		wait := between(t, f, "datastoreGet", func() {
			if how == "switch" {
				openAs(t, "deez", "")
			} else {
				SignOut(false)
			}
			SignIn(a)
		})
		pull(true)
		wait()
		seenMu.Lock()
		loadSeen()
		if pulled {
			t.Errorf("%s: counts as a whole pull", how)
		}
		seenMu.Unlock()
		if _, err := pull(true); err != nil || !slices.Equal(titles(), []string{"tt5"}) {
			t.Errorf("%s: read %v, %v", how, titles(), err)
		}
	}
}
