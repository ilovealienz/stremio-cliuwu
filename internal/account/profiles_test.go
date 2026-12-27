package account

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
)

// profileSetup is an account of three on an empty device.
func profileSetup(t *testing.T) *fakeAPI {
	t.Helper()
	f := setup(t)
	f.addProfiles()
	store.Open("other", "") // drops what other tests left in memory
	dir := t.TempDir()
	for _, v := range []string{"XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CONFIG_HOME", "APPDATA"} {
		t.Setenv(v, dir)
	}
	cur.Store(nil)
	store.Open("", "")
	t.Cleanup(func() {
		SignOut(false)
		os.RemoveAll(store.StateDir())
		store.Open("other", "")
		store.Open("", "")
	})
	return f
}

func mainSession(t *testing.T) Session {
	t.Helper()
	s, err := Who("main-key")
	if err != nil {
		t.Fatal(err)
	}
	s.Linked = true
	return s
}

func profileNamed(t *testing.T, name string) Profile {
	t.Helper()
	ps, err := Profiles(Session{Key: "main-key"})
	i := slices.IndexFunc(ps, func(p Profile) bool { return p.Name == name })
	if err != nil || i < 0 {
		t.Fatalf("no %s in %v, %v", name, ps, err)
	}
	return ps[i]
}

func openAs(t *testing.T, name, pin string) Session {
	t.Helper()
	from := Current()
	if from.Key == "" {
		from = mainSession(t)
	}
	s, err := OpenProfile(from, profileNamed(t, name), pin)
	if err != nil {
		t.Fatal(err)
	}
	if err := SignIn(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func titles() (out []string) {
	for _, l := range store.LocalTitles() {
		out = append(out, l.ID)
	}
	slices.Sort(out)
	return out
}

func favIDs() (out []string) {
	for _, f := range store.LoadFavs().Items {
		out = append(out, f.ID)
	}
	slices.Sort(out)
	return out
}

func watched(id string) json.RawMessage {
	at := iso(now().Add(-time.Hour))
	return accItem(id, "movie", at, `{"timesWatched":1,"lastWatched":"`+at+`"}`)
}

func TestEveryProfileOpensAtFirstSignIn(t *testing.T) {
	f := profileSetup(t)
	f.set(func() { f.profiles["main"].pin = "9999" })
	s := mainSession(t)
	ps, err := Profiles(s)
	if err != nil || len(ps) != 3 || !ps[0].Main || ps[0].Name != "Master Profile" || ps[1].Name != "deez" || ps[2].Name != "kid" || !ps[2].HasPIN || ps[1].HasPIN {
		t.Fatalf("listed %+v, %v", ps, err)
	}
	for i, pin := range []string{"9999", "", "1234"} {
		p := ps[i]
		to, err := OpenProfile(s, p, pin)
		if err != nil {
			t.Errorf("%s: %v", p.Name, err)
			continue
		}
		if err := SignIn(to); err != nil {
			t.Fatal(err)
		}
		c := Current()
		if c.ID != p.ID || c.Label() != p.Name || !c.Linked || p.Main != (c.Key == "main-key") || !p.Main && c.Main != "main-key" {
			t.Errorf("%s: signed in as %+v", p.Name, c)
		}
		if again, err := Profiles(c); err != nil || len(again) != 3 {
			t.Errorf("%s can't list the others: %v", p.Name, err)
		}
		SignOut(false)
		if !p.Main && !f.ended(to.Key) {
			t.Errorf("%s: its key wasn't ended", p.Name)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.keys["main-key"] == "" {
		t.Error("the browser's own session was ended")
	}
	if len(f.keys) != 1 {
		t.Errorf("%d keys left open", len(f.keys)-1)
	}
}

func TestPINRefused(t *testing.T) {
	f := profileSetup(t)
	f.set(func() { f.profiles["main"].pin = "9999" })
	s := mainSession(t)
	for _, name := range []string{"kid", "Master Profile"} {
		for _, pin := range []string{"", "0000"} {
			if _, err := OpenProfile(s, profileNamed(t, name), pin); err != ErrPIN {
				t.Errorf("%s with %q: %v", name, pin, err)
			}
		}
	}
}

// Each has its own titles, on disk and in memory, and gets them back.
func TestSwitchKeepsProfilesApart(t *testing.T) {
	f := profileSetup(t)
	f.profiles["main"].items["tt100"] = watched("tt100")
	f.profiles["deez"].items["tt200"] = watched("tt200")

	SignIn(mainSession(t))
	PullNow()
	store.AddHistory(store.HistoryEntry{ID: "tt101", Type: "movie", Name: "F", VideoID: "tt101"}, 100)
	store.ToggleFav(store.Favourite{ID: "tt101", Name: "F", Type: "movie"})

	openAs(t, "deez", "")
	if got := titles(); len(got) != 0 {
		t.Fatalf("a new profile starts with %v", got)
	}
	PullNow()
	if got := titles(); !slices.Equal(got, []string{"tt200"}) {
		t.Fatalf("deez has %v", got)
	}
	// Titles on the account are in its Library, and so favourites here.
	if got := favIDs(); !slices.Equal(got, []string{"tt200"}) {
		t.Errorf("deez has the favourites %v", got)
	}
	Mark(Track{ShowID: "tt201", VideoID: "tt201", Name: "F", Type: "movie"}, nil, true)
	Flush(time.Second)

	// Over a restart it's still deez.
	store.FlushHistory()
	was := Current()
	cur.Store(nil)
	store.Open("", "")
	Load()
	if Current() != was || !slices.Equal(titles(), []string{"tt200"}) {
		t.Fatalf("after a restart %q has %v", Current().Label(), titles())
	}

	openAs(t, "Master Profile", "")
	if !f.ended(was.Key) {
		t.Error("the key of the profile left wasn't ended")
	}
	if got := titles(); !slices.Equal(got, []string{"tt100", "tt101"}) {
		t.Errorf("the main one has %v", got)
	}
	if got := favIDs(); !slices.Equal(got, []string{"tt100", "tt101"}) {
		t.Errorf("the main one has the favourites %v", got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.profiles["deez"].items["tt201"] == nil || f.profiles["main"].items["tt201"] != nil {
		t.Error("deez's tick went to the wrong profile")
	}
}

// What couldn't be sent before a switch goes up when its profile is back,
// and only there.
func TestSwitchKeepsWaitingChanges(t *testing.T) {
	f := profileSetup(t)
	SignIn(mainSession(t))
	to, err := OpenProfile(Current(), profileNamed(t, "deez"), "")
	if err != nil {
		t.Fatal(err)
	}
	f.set(func() { f.down = true })
	Mark(Track{ShowID: "tt300", VideoID: "tt300", Name: "F", Type: "movie"}, nil, true)
	Flush(time.Second)
	f.set(func() { f.down = false })
	SignIn(to)
	advance(time.Hour)
	Mark(Track{ShowID: "tt301", VideoID: "tt301", Name: "F", Type: "movie"}, nil, true)
	Flush(time.Second)
	openAs(t, "Master Profile", "")
	advance(time.Hour)
	wake()
	Flush(time.Second)
	f.mu.Lock()
	defer f.mu.Unlock()
	m, d := f.profiles["main"].items, f.profiles["deez"].items
	if m["tt300"] == nil || d["tt300"] != nil || m["tt301"] != nil || d["tt301"] == nil {
		t.Errorf("main got %d, deez %d", len(m), len(d))
	}
}

// An answer that arrives after the switch goes nowhere.
func TestLatePullDropped(t *testing.T) {
	f := profileSetup(t)
	f.profiles["main"].items["tt100"] = watched("tt100")
	SignIn(mainSession(t))
	to, err := OpenProfile(Current(), profileNamed(t, "deez"), "")
	if err != nil {
		t.Fatal(err)
	}
	f.onGet = func() { SignIn(to) }
	PullNow()
	if Current().ID != "deez" {
		t.Fatal("didn't switch")
	}
	if got := titles(); len(got) != 0 {
		t.Errorf("deez got the main one's %v", got)
	}
	if known("tt100") {
		t.Error("noted as synced for deez")
	}
	pullErr("main-key", ErrSession) // the next request with it is turned down
	if Expired() {
		t.Error("the old key's end shows as the new one's")
	}
}

// Signing out goes back to the main one's titles, and removing takes only
// what the profile had.
func TestSignOutOfProfile(t *testing.T) {
	f := profileSetup(t)
	f.profiles["main"].items["tt100"] = watched("tt100")
	f.profiles["deez"].items["tt200"] = watched("tt200")
	SignIn(mainSession(t))
	PullNow()
	openAs(t, "deez", "")
	PullNow()
	dir := Current().dir()
	if err := SignOut(true); err != nil {
		t.Fatal(err)
	}
	if got := titles(); !slices.Equal(got, []string{"tt100"}) {
		t.Errorf("signed out, there is %v", got)
	}
	if _, err := os.Stat(filepath.Join(store.StateDir(), "account-sync.json")); err == nil {
		t.Error("the next account would go by the main one's last sync")
	}
	store.Open(dir, "")
	if got := titles(); len(got) != 0 {
		t.Errorf("deez still has %v", got)
	}
	store.Open("", "")
}

// Password sign-ins are ours to end; a switch must not end the main key.
func TestPasswordSessionEnded(t *testing.T) {
	f := profileSetup(t)
	s := mainSession(t)
	s.Linked = false
	SignIn(s)
	openAs(t, "deez", "")
	time.Sleep(30 * time.Millisecond)
	f.mu.Lock()
	alive := f.keys["main-key"] != ""
	f.mu.Unlock()
	if !alive {
		t.Fatal("switching ended the main key")
	}
	k := Current().Key
	SignOut(false)
	if !f.ended("main-key") || !f.ended(k) {
		t.Error("a key outlived signing out")
	}
}

// Stremio answering with someone else is not taken for the one picked.
func TestWrongProfileRefused(t *testing.T) {
	f := profileSetup(t)
	s, p := mainSession(t), profileNamed(t, "deez")
	f.set(func() { f.mixup = "kid" })
	if to, err := OpenProfile(s, p, ""); err == nil {
		t.Errorf("signed in as %q", to.Label())
	}
	f.mu.Lock()
	n := len(f.keys)
	f.mu.Unlock()
	if n != 1 && !f.ended("kid-key1") {
		t.Error("its key was left open")
	}
}

// A profile's own key can't open the others: say so rather than list them.
func TestProfileKeyAlone(t *testing.T) {
	profileSetup(t)
	to, err := OpenProfile(mainSession(t), profileNamed(t, "deez"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Profiles(Session{Key: to.Key}); err != errNoMain {
		t.Errorf("err = %v", err)
	}
}

// A push that looked up the key just before a switch doesn't send the next
// profile's changes with it.
func TestPushAcrossSwitch(t *testing.T) {
	f := profileSetup(t)
	SignIn(mainSession(t))
	to, err := OpenProfile(Current(), profileNamed(t, "deez"), "")
	if err != nil {
		t.Fatal(err)
	}
	Flush(time.Second)
	mu.Lock()
	done := make(chan bool)
	go func() { done <- step() }() // has main's key, and waits for mu
	time.Sleep(50 * time.Millisecond)
	cur.Store(&to)
	gather = time.Time{}
	marks = []mark{{t: Track{ShowID: "tt200", VideoID: "tt200", Type: "movie"}, on: true, isAll: true}}
	mu.Unlock()
	<-done
	Flush(time.Second)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.profiles["main"].items["tt200"] != nil {
		t.Error("sent deez's change with main's key")
	}
	if f.profiles["deez"].items["tt200"] == nil {
		t.Error("it isn't tried again")
	}
}

// The files change with the session, never between a push and its saving.
func TestSwitchWaitsForPush(t *testing.T) {
	profileSetup(t)
	SignIn(mainSession(t))
	to, err := OpenProfile(Current(), profileNamed(t, "deez"), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func() error{func() error { return SignIn(to) }, func() error { return SignOut(false) }} {
		Flush(time.Second)
		was, key := pendingFile(), Current().Key
		done := make(chan error)
		swapMu.RLock() // SignOut takes mu for its Flush first
		go func() { done <- change() }()
		time.Sleep(100 * time.Millisecond)
		mu.Lock()
		swapMu.RUnlock()
		time.Sleep(50 * time.Millisecond)
		if pendingFile() != was || Current().Key != key {
			t.Error("changed under a push")
		}
		mu.Unlock()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if pendingFile() == was {
			t.Error("didn't change")
		}
	}
}

// A second profile made on Stremio after signing in is noticed at the next
// start or sync now, with one request and nothing else changed.
func TestProfileAddedLater(t *testing.T) {
	for _, again := range []bool{false, true} {
		f := profileSetup(t)
		all := f.profiles
		f.profiles = map[string]*fakeProfile{"main": all["main"]}
		SignIn(mainSession(t))
		was := Current()
		if was.ID != "main" || was.Profile != "" {
			t.Fatalf("signed in as %+v", was)
		}
		asked := func() (n int) {
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, c := range f.calls {
				if c == "getUser" {
					n++
				}
			}
			return n
		}
		n := asked()
		Identify(false)
		if asked() != n {
			t.Error("looked up again right after signing in")
		}
		named.Store(false) // the next start
		Identify(false)
		Identify(false)
		if asked() != n+1 || Current() != was {
			t.Errorf("%d requests at a start, now %+v", asked()-n, Current())
		}

		f.mu.Lock()
		f.profiles = all
		f.mu.Unlock()
		if !again {
			named.Store(false)
		}
		Identify(again)
		want := was
		want.Profile = "Master Profile"
		if Current() != want {
			t.Errorf("now %+v, want %+v", Current(), want)
		}
		cur.Store(nil)
		Load()
		if Current() != want {
			t.Errorf("saved %+v", Current())
		}
		n = asked()
		named.Store(false)
		Identify(false)
		if asked() != n {
			t.Error("asks on with the name known")
		}
		SignOut(false)
	}
}

// A new name shows after sync now, and a profile deleted elsewhere leaves the
// main one to go back to.
func TestProfileChangedElsewhere(t *testing.T) {
	f := profileSetup(t)
	openAs(t, "deez", "")
	f.set(func() { f.profiles["deez"].name = "renamed" })
	Identify(true)
	if got := Current(); got.Label() != "renamed" || got.Main != "main-key" || got.Parent != "main" {
		t.Errorf("now %+v", got)
	}
	var saved Session
	b, _ := os.ReadFile(sessionFile())
	if json.Unmarshal(b, &saved); saved != Current() {
		t.Errorf("saved %+v", saved)
	}

	f.set(func() { f.gone = true; delete(f.keys, Current().Key) })
	ps, err := Profiles(Current())
	if err != nil || len(ps) != 1 || !ps[0].Main || ps[0].ID != "main" {
		t.Fatalf("listed %+v, %v", ps, err)
	}
	to, err := OpenProfile(Current(), ps[0], "")
	if err != nil {
		t.Fatal(err)
	}
	if err := SignIn(to); err != nil || Current().Key != "main-key" {
		t.Errorf("now %+v, %v", Current(), err)
	}
}
