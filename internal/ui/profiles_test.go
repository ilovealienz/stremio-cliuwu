package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// profileAPI is Stremio with an account of three profiles, one with a PIN
// and one film each.
type profileAPI struct {
	mu     sync.Mutex
	keys   map[string]string // key: whose
	n      int
	next   http.RoundTripper
	broken bool // profiles won't open
	locked bool // the last is over the plan's limit

	newPIN string         // deez has been given this one
	drops  map[string]int // how many calls of each method fail

	ended map[string]bool // keys no longer taken
}

func (f *profileAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(r.URL.Host, "strem.io") && r.URL.Host != "link.stremio.com" {
		return f.next.RoundTrip(r)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := httptest.NewRecorder()
	reply := func(v any) { json.NewEncoder(rec).Encode(map[string]any{"result": v}) }
	fail := func(code int, msg string) {
		json.NewEncoder(rec).Encode(map[string]any{"error": map[string]any{"code": code, "message": msg}})
	}
	var b struct{ AuthKey, ProfileID, Pin string }
	if r.Body != nil {
		json.NewDecoder(r.Body).Decode(&b)
	}
	user := func(id string) map[string]any {
		u := map[string]any{"_id": id, "email": id + "@x.y", "premiumPrefs": map[string]any{"userProfiles": map[string]any{
			"main": map[string]any{"name": "Master Profile"}, "deez": map[string]any{"name": "deez"},
			"kid": map[string]any{"name": "kid", "hasPin": true, "locked": f.locked}}}}
		if id != "main" {
			u["parent_id"] = "main"
		}
		return u
	}
	who := f.keys[b.AuthKey]
	if f.ended[b.AuthKey] && !strings.HasSuffix(r.URL.Path, "/logout") {
		who = ""
	}
	switch p := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]; {
	case p == "create":
		reply(map[string]any{"code": "AB12", "link": "https://link.stremio.com/AB12"})
	case p == "read":
		f.keys["linked"] = "main"
		reply(map[string]any{"authKey": "linked"})
	case p == "login":
		f.keys["pw"] = "main"
		delete(f.ended, "pw")
		reply(map[string]any{"authKey": "pw", "user": user("main")})
	case f.drops[p] > 0:
		f.drops[p]--
		rec.WriteHeader(503)
	case who == "":
		fail(1, "Session does not exist")
	case p == "getUser":
		reply(user(who))
	case p == "logout":
		delete(f.keys, b.AuthKey)
		reply(map[string]any{})
	case p == "authenticateProfile":
		switch {
		case f.broken:
			fail(0, "Database error #1")
		case b.ProfileID == "kid" && b.Pin != "1234", b.ProfileID == "deez" && b.Pin != f.newPIN:
			fail(54, "Incorrect PIN.")
		default:
			f.n++
			k := fmt.Sprintf("%s%d", b.ProfileID, f.n)
			f.keys[k] = b.ProfileID
			reply(map[string]any{"authKey": k, "user": user(b.ProfileID)})
		}
	case p == "datastoreMeta":
		reply([][2]any{{filmOf[who], 1766000000000}})
	case p == "datastoreGet":
		at := "2025-12-17T19:33:20.000Z"
		reply([]any{map[string]any{"_id": filmOf[who], "name": "Film of " + who, "type": "movie", "poster": "", "posterShape": "poster",
			"removed": false, "temp": false, "_ctime": at, "_mtime": at, "behaviorHints": map[string]any{},
			"state": map[string]any{"lastWatched": at, "timesWatched": 1, "timeWatched": 0, "timeOffset": 0, "overallTimeWatched": 0,
				"flaggedWatched": 1, "duration": 0, "video_id": filmOf[who], "watched": nil, "noNotif": false}}})
	default:
		reply(map[string]any{})
	}
	return rec.Result(), nil
}

var filmOf = map[string]string{"main": "tt8001", "deez": "tt8002", "kid": "tt8003"}

func profileApp(t *testing.T) (*run, *profileAPI) {
	store.Open("other", "") // drops what other tests left in memory
	dir := t.TempDir()
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "APPDATA"} {
		t.Setenv(v, dir)
	}
	store.Open("", "")
	r := smokeApp(t, 100, 40)
	f := &profileAPI{keys: map[string]string{}, next: stremio.HTTPClient.Transport}
	stremio.HTTPClient.Transport = f
	t.Cleanup(func() {
		account.SignOut(false)
		f.waitEnded(t) // before the transport is put back
		store.FlushHistory()
		store.Open("other", "")
		store.Open("", "")
	})
	return r, f
}

// waitEnded waits until every key but a linked one is signed out.
func (f *profileAPI) waitEnded(t *testing.T) {
	t.Helper()
	for range 200 {
		f.mu.Lock()
		left := len(f.keys)
		if f.keys["linked"] != "" {
			left--
		}
		f.mu.Unlock()
		if left == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("a key outlived signing out")
}

func (r *run) row(label string) {
	r.t.Helper()
	s := r.a.top().(*settingsScreen)
	for i, x := range s.rows {
		if x.label == label {
			s.list.Focus(i)
			r.keys("enter")
			return
		}
	}
	r.t.Fatalf("no %q row", label)
}

func (r *run) password() {
	r.t.Helper()
	r.keys("e", "a", "enter", "p", "enter")
	r.waitView("deez")
}

// pickProfile goes to the nth and picks it.
func (r *run) pickProfile(n int) {
	r.t.Helper()
	r.a.top().(*profilesScreen).list.Focus(n)
	r.keys("enter")
}

func onlyFilm(t *testing.T, who string) {
	t.Helper()
	ls := store.LocalTitles()
	if len(ls) != 1 || ls[0].ID != filmOf[who] {
		t.Errorf("%s has %+v", who, ls)
	}
}

// Every profile can be picked the first time you sign in, by code and by
// password, and brings in its own history.
func TestPickAtFirstSignIn(t *testing.T) {
	for i, who := range []string{"main", "deez", "kid"} {
		linked := who == "deez"
		t.Run(who, func(t *testing.T) {
			r, _ := profileApp(t)
			r.keys("c")
			r.row("sign in")
			if linked {
				r.waitView("who's watching?")
				r.waitView("deez")
			} else {
				r.waitView("AB12")
				r.password()
			}
			for _, name := range []string{"Master Profile", "deez", "kid"} {
				if !strings.Contains(r.view(), name) {
					t.Fatalf("%s isn't offered:\n%s", name, r.view())
				}
			}
			if account.Current().Key != "" {
				t.Error("signed in before a profile was picked")
			}
			r.pickProfile(i)
			if who == "kid" {
				r.keys("0", "enter")
				r.waitView("wrong pin")
				if account.Current().Key != "" {
					t.Fatal("signed in with a wrong pin")
				}
				r.pickProfile(i)
				r.keys("1", "2", "3", "4")
				if strings.Contains(r.view(), "1234") {
					t.Error("the pin is on screen")
				}
				r.keys("enter")
			}
			r.waitView("watching as")
			if _, ok := r.a.top().(*settingsScreen); !ok || len(r.a.stack) != 2 {
				t.Errorf("ended on %T, %d deep", r.a.top(), len(r.a.stack))
			}
			if s := account.Current(); s.ID != who || s.Linked != linked {
				t.Errorf("signed in as %q, linked %v", s.ID, s.Linked)
			}
			r.waitTitles()
			onlyFilm(t, who)
		})
	}
}

// waitTitles waits for the pull that follows.
func (r *run) waitTitles() {
	r.t.Helper()
	for range 50 {
		r.settle()
		if len(store.LocalTitles()) > 0 {
			return
		}
	}
}

func TestSwitchProfileRow(t *testing.T) {
	r, f := profileApp(t)
	r.keys("c")
	r.row("sign in")
	r.waitView("AB12")
	r.password()
	r.pickProfile(0)
	r.waitView("watching as Master Profile")
	r.waitTitles()

	r.row("switch profile")
	r.waitView("kid")
	if !strings.Contains(r.view(), "watching") {
		t.Error("doesn't say who's watching now")
	}
	r.pickProfile(1)
	r.waitView("watching as deez")
	r.waitTitles()
	onlyFilm(t, "deez")

	// One that won't open leaves things as they are.
	f.mu.Lock()
	f.broken = true
	f.mu.Unlock()
	r.row("switch profile")
	r.waitView("kid")
	r.pickProfile(2)
	r.waitView("type the pin for kid")
	r.waitView("digits")
	r.keys("1", "2", "3", "4", "enter")
	r.waitView("database error")
	if account.Current().ID != "deez" {
		t.Errorf("now %q", account.Current().ID)
	}
	onlyFilm(t, "deez")

	r.pickProfile(0) // no PIN: nothing to ask Stremio to open
	r.waitView("watching as Master Profile")
	r.waitTitles()
	onlyFilm(t, "main")
}

// What was watched signed out is offered to the main profile when another was
// picked at sign-in, and a profile never opened here is read in with auto
// sync off.
func TestSwitchToUnsynced(t *testing.T) {
	r, _ := profileApp(t)
	store.SetWatchedByEpisode(store.HistoryEntry{ID: "tt9001", VideoID: "tt9001", Name: "Mine", Type: "movie", Source: "movie"}, true)
	r.keys("c")
	r.row("sign in")
	r.waitView("AB12")
	r.password()
	r.pickProfile(1)
	r.waitView("watching as deez")
	r.waitTitles()
	onlyFilm(t, "deez")

	r.row("auto sync")
	r.row("switch profile")
	r.waitView("kid")
	r.pickProfile(0)
	r.waitView("send this device's history and favourites (2 titles)")
	r.keys("n")
	r.settle()

	// Once is enough.
	r.row("switch profile")
	r.waitView("kid")
	r.pickProfile(1)
	r.waitView("watching as deez")
	r.settle()
	r.row("switch profile")
	r.waitView("kid")
	r.pickProfile(0)
	r.waitView("watching as Master Profile")
	r.settle()
	if strings.Contains(r.view(), "send this") {
		t.Error("asked again")
	}
}

func TestSwitchRefused(t *testing.T) {
	r, f := profileApp(t)
	f.locked = true
	r.keys("c")
	r.row("sign in")
	r.waitView("AB12")
	r.password()
	r.pickProfile(2)
	r.waitView("over your plan's limit")
	r.pickProfile(1)
	r.waitView("watching as deez")

	r.row("switch profile")
	r.waitView("Master Profile")
	syncing.Store(true)
	r.pickProfile(0)
	r.waitView("wait for the sync")
	syncing.Store(false)
	writing.Add(1)
	r.drain()
	s := r.a.top().(*profilesScreen)
	if blocked() == "" {
		t.Error("a switch doesn't wait for a delete on the account")
	}
	writing.Add(-1)

	s = newProfilesScreen(account.Current(), false)
	to := account.Session{Key: "x", ID: "main"}
	syncing.Store(true) // began while the profile was opening
	s.opened(to)
	syncing.Store(false)
	if account.Current().ID != "deez" {
		t.Error("switched during a sync")
	}
}

// A profile given a PIN elsewhere since the list was read asks for it.
func TestPINAddedElsewhere(t *testing.T) {
	r, f := profileApp(t)
	r.keys("c")
	r.row("sign in")
	r.waitView("AB12")
	r.password()
	f.mu.Lock()
	f.newPIN = "42"
	f.mu.Unlock()
	r.pickProfile(1)
	r.waitView("type the pin for deez")
	r.keys("4", "enter")
	r.waitView("wrong pin")
	f.mu.Lock()
	f.newPIN = "4"
	f.mu.Unlock()
	r.pickProfile(1)
	r.waitView("type the pin for deez")
	r.keys("4", "enter")
	r.waitView("watching as deez")
}

// A dropped connection as the code is approved doesn't skip the list, and one
// as the history is read says so.
func TestSignInWithDrops(t *testing.T) {
	r, f := profileApp(t)
	f.drops = map[string]int{"getUser": 1, "datastoreMeta": 1}
	r.keys("c")
	r.row("sign in")
	r.waitView("who's watching?")
	r.waitView("deez")
	r.pickProfile(1)
	r.waitView("couldn't read your stremio history")
	r.row("sync now")
	r.waitView("synced")
	onlyFilm(t, "deez")
}

// Leaving the list gives up the sign-in, and ends a password's key.
func TestLeavePicker(t *testing.T) {
	for _, k := range []string{"esc", "b"} {
		r, f := profileApp(t)
		r.keys("c")
		r.row("sign in")
		r.waitView("AB12")
		r.password()
		r.keys(k)
		r.settle()
		f.mu.Lock()
		if f.keys["pw"] != "" {
			t.Errorf("%s: the key outlived it", k)
		}
		f.mu.Unlock()
		if account.Current().Key != "" {
			t.Errorf("%s: signed in anyway", k)
		}
	}
}

func TestAskAtStart(t *testing.T) {
	r, _ := profileApp(t)
	if startupCmd(Options{}) != nil {
		t.Error("asked with nobody signed in")
	}
	r.keys("c")
	r.row("sign in")
	r.waitView("AB12")
	r.password()
	r.pickProfile(1)
	r.waitView("watching as deez")
	if startupCmd(Options{}) != nil {
		t.Error("asked with the setting off")
	}
	r.row("ask who's watching")
	cmd := startupCmd(Options{})
	if cmd == nil {
		t.Fatal("not asked")
	}
	r.do(cmd, 0)
	r.waitView("kid")
	r.keys("enter") // the last one is under the cursor
	r.settle()
	if account.Current().ID != "deez" {
		t.Errorf("now %q", account.Current().ID)
	}
}

// A delete that waits for the episode list holds a switch back, and isn't
// sent for whoever signs in after.
func TestDeleteStaysWithProfile(t *testing.T) {
	r, f := profileApp(t)
	r.keys("c")
	r.row("sign in")
	r.waitView("AB12")
	r.password()
	r.pickProfile(1)
	r.waitView("watching as deez")
	r.waitTitles()

	hold := make(chan struct{})
	was := stremio.HTTPClient.Transport
	stremio.HTTPClient.Transport = heldMeta{was, hold}
	t.Cleanup(func() { stremio.HTTPClient.Transport = was })
	account.SetManual(true) // what is queued stays queued
	t.Cleanup(func() { account.SetManual(false) })
	forgetEpisode(store.HistoryEntry{ID: "tt0903747", VideoID: "tt0903747:1:1", Type: "series", Season: 1, Episode: 1}, ctx.addons)
	if blocked() == "" {
		t.Error("a switch doesn't wait for it")
	}
	account.SignOut(false)
	f.waitEnded(t)
	s := account.Session{Key: "x", ID: "someone", Linked: true} // so no request ends it
	if err := account.SignIn(s); err != nil {
		t.Fatal(err)
	}
	close(hold)
	for end := time.Now().Add(5 * time.Second); writing.Load() > 0 && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	if writing.Load() != 0 || account.Waiting() != 0 {
		t.Errorf("%d under way, %d waiting for someone else", writing.Load(), account.Waiting())
	}
}

type heldMeta struct {
	next http.RoundTripper
	hold chan struct{}
}

func (h heldMeta) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.Contains(r.URL.Path, "/meta/") {
		<-h.hold
	}
	return h.next.RoundTrip(r)
}
