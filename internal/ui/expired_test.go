package ui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/store"
)

// logOut ends every key at Stremio, as logging out in the browser can.
func (r *run) logOut(f *profileAPI) {
	r.t.Helper()
	f.mu.Lock()
	f.ended = map[string]bool{}
	for k := range f.keys {
		f.ended[k] = true
	}
	f.mu.Unlock()
	account.PullNow()
	if !account.Expired() {
		r.t.Fatal("not expired")
	}
}

// signedInAs opens settings and signs in to the nth profile.
func (r *run) signedInAs(n int, label string) {
	r.t.Helper()
	r.keys("c")
	r.row("sign in")
	r.waitView("AB12")
	r.password()
	r.pickProfile(n)
	r.waitView(label)
	r.waitTitles()
}

// Enter on the account row signs in again, with what waited still there and
// nothing asked.
func TestSignInAgainWhenExpired(t *testing.T) {
	for n, who := range []string{"main", "deez"} {
		t.Run(who, func(t *testing.T) {
			r, f := profileApp(t)
			label := []string{"Master Profile", "deez"}[n]
			r.signedInAs(n, label)
			account.SetManual(true) // what is queued stays queued
			t.Cleanup(func() { account.SetManual(false) })
			r.logOut(f)
			libraryPush(store.Favourite{ID: "tt7001", Type: "movie", Name: "Mine"}, true)

			r.row("account")
			r.waitView("AB12")
			if account.Current().ID != who {
				t.Fatal("signed out by opening it")
			}
			r.password()
			r.pickProfile(n)
			r.waitView("watching as " + label)
			r.settle()
			if _, ok := r.a.top().(*settingsScreen); !ok {
				t.Errorf("on %T", r.a.top())
			}
			if account.Expired() || account.Current().ID != who || account.Waiting() != 1 {
				t.Errorf("expired %v, now %q, %d waiting", account.Expired(), account.Current().ID, account.Waiting())
			}
		})
	}
}

// Someone else signing in there gets nothing of the first one's.
func TestSignInAsAnotherWhenExpired(t *testing.T) {
	r, f := profileApp(t)
	r.signedInAs(1, "deez")
	account.SetManual(true)
	t.Cleanup(func() { account.SetManual(false) })
	r.logOut(f)
	libraryPush(store.Favourite{ID: "tt7001", Type: "movie", Name: "Mine"}, true)
	r.row("account")
	r.waitView("AB12")
	r.password()
	r.pickProfile(0)
	r.waitView("watching as Master Profile")
	r.waitTitles()
	onlyFilm(t, "main")
	if n := account.Waiting(); n != 0 {
		t.Errorf("%d waiting for someone else", n)
	}
}

// Not while mpv is open, and not as someone who couldn't be looked up.
func TestSignInAgainRefused(t *testing.T) {
	r, f := profileApp(t)
	r.signedInAs(0, "Master Profile")
	r.logOut(f)
	was := mpvOpen
	t.Cleanup(func() { mpvOpen = was })
	mpvOpen = func() bool { return true }
	r.row("account")
	r.settle()
	if _, ok := r.a.top().(*settingsScreen); !ok {
		t.Error("signs in with mpv open")
	}
	s := newAccountScreen()
	mpvOpen = func() bool { return false }
	if s.finish(account.Session{Key: "x", Linked: true}, nil); s.err == "" || account.Current().Key == "x" {
		t.Error("signed in as nobody known")
	}
	mpvOpen = func() bool { return true }
	s.err = ""
	if s.finish(account.Session{Key: "x", ID: "main", Linked: true}, nil); s.err != stopFirst || account.Current().Key == "x" {
		t.Error("signed in with mpv open")
	}
}

// A history delete with the sign-in expired asks as ever, and waits.
func TestDeleteWhenExpired(t *testing.T) {
	r, f := profileApp(t)
	r.signedInAs(0, "Master Profile")
	account.SetManual(true)
	t.Cleanup(func() { account.SetManual(false) })
	r.logOut(f)
	r.keys("b", "h")
	r.waitView("Film of main")
	r.keys("d")
	r.waitView("on this device and stremio")
	pick := r.a.top().(*pickScreen)
	i := slices.IndexFunc(pick.opts, func(o pickOption) bool { return o.label == "on this device and stremio" })
	pick.opts[i].do()
	if n := account.Waiting(); n != 1 {
		t.Errorf("%d waiting", n)
	}
}

// Clearing all can't wait for a sign-in, so it says what it leaves.
func TestClearWhenExpired(t *testing.T) {
	r, f := profileApp(t)
	r.signedInAs(0, "Master Profile")
	r.logOut(f)
	r.keys("b", "h")
	r.waitView("Film of main")
	r.keys("D")
	r.waitView("on this device only")
}

// Signing in again on the account screen offers this device's history to
// someone else, or where no sync ever went through, not to the same one again.
func TestSignInAgainAsksOnce(t *testing.T) {
	const ask = "send this device's history"
	for _, c := range []struct {
		name, who string
		synced    bool
		want      bool
	}{
		{"same account", "main", true, false},
		{"someone else", "deez", true, true},
		{"never synced", "main", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, f := profileApp(t)
			store.SetWatchedByEpisode(store.HistoryEntry{ID: "tt9001", VideoID: "tt9001", Name: "Mine", Type: "movie", Source: "movie"}, true)
			f.mu.Lock()
			f.keys["first"], f.keys["again"] = "main", c.who
			if !c.synced {
				f.drops = map[string]int{"datastoreMeta": 1000, "datastoreGet": 1000}
			}
			f.mu.Unlock()
			r.keys("c")
			in := func(key, id string) {
				t.Helper()
				s := newAccountScreen()
				r.do(push(s), 0)
				r.do(s.finish(account.Session{Key: key, ID: id, Email: id + "@x.y"}, nil), 0)
				if s.err != "" || account.Current().Key != key {
					t.Fatalf("not signed in: %q", s.err)
				}
			}
			in("first", "main")
			r.waitView(ask)
			r.keys("n")
			r.settle()
			if store.NeverSynced() == c.synced {
				t.Fatalf("synced should be %v", c.synced)
			}
			f.mu.Lock()
			f.drops = nil
			f.mu.Unlock()
			r.logOut(f)
			f.mu.Lock()
			delete(f.ended, "again")
			delete(f.keys, "first")
			f.mu.Unlock()

			in("again", c.who)
			if c.want {
				r.waitView(ask)
				for _, l := range store.LocalTitles() {
					if c.who != "main" && l.ID == filmOf["main"] && account.Mine(l) {
						t.Error("offers what came from the first account")
					}
				}
				return
			}
			for range 5 {
				r.settle()
			}
			if strings.Contains(r.view(), ask) {
				t.Error("asked again")
			}
		})
	}
}

// The sign-in runs out as the upload was agreed to: it hasn't gone, and is
// asked about again after signing in, once.
func TestUploadCutShort(t *testing.T) {
	const ask = "send this device's history"
	r, f := profileApp(t)
	store.SetWatchedByEpisode(store.HistoryEntry{ID: "tt9001", VideoID: "tt9001", Name: "Mine", Type: "movie", Source: "movie"}, true)
	r.keys("c")
	in := func(key string) {
		t.Helper()
		f.mu.Lock()
		clear(f.keys) // only the newest is ended at sign out
		f.keys[key] = "main"
		f.mu.Unlock()
		s := newAccountScreen()
		r.do(push(s), 0)
		r.do(s.finish(account.Session{Key: key, ID: "main", Email: "main@x.y"}, nil), 0)
	}
	in("first")
	r.waitView(ask)
	r.logOut(f)
	r.a.top().(*confirmScreen).asked = time.Time{}
	r.keys("y")
	r.waitView("sign-in expired")
	in("second")
	r.waitView(ask)
	r.a.top().(*confirmScreen).asked = time.Time{}
	r.keys("n")
	r.settle()
	r.logOut(f)
	in("third")
	for range 5 {
		r.settle()
	}
	if strings.Contains(r.view(), ask) {
		t.Error("asked again")
	}
}
