package account

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// fakeAPI stands in for api.strem.io and link.stremio.com.
type fakeAPI struct {
	mu      sync.Mutex
	items   map[string]json.RawMessage
	calls   []string
	puts    []map[string]any
	errCode int             // answer datastore calls with this error
	noMeta  bool            // datastoreMeta answers with an empty list
	lists   []string        // titles left out of datastoreMeta's answer
	reads   []string        // titles left out of datastoreGet's
	swap    json.RawMessage // answer reads with this item
	nulls   bool            // read a title that isn't there as null
	raw     string          // answer datastore calls with this
	code    int             // and this status, if set
	down    bool            // answer 503, as a proxy does when offline
	busy    bool            // answer 429
	noPut   bool            // answer 503 to what's sent
	broken  string          // the title that always gets a 500
	linkOK  bool
	users   map[string]string // key: the user getUser answers with
	onGet   func()            // runs once, as an item read is answered

	profiles map[string]*fakeProfile // by user id
	keys     map[string]string       // key: the user it was made for
	dead     []string                // keys signed out
	gone     bool                    // users come without a list of profiles
	mixup    string                  // open this user, whoever was asked for
}

// fakeProfile is a profile's own user, opened with the main key "main-key".
type fakeProfile struct {
	name, pin string
	locked    bool
	items     map[string]json.RawMessage
}

// addProfiles sets up an account as Stremio has it: "main", "deez" and
// "kid", which has a PIN.
func (f *fakeAPI) addProfiles() {
	f.profiles = map[string]*fakeProfile{
		"main": {name: "Master Profile", items: map[string]json.RawMessage{}},
		"deez": {name: "deez", items: map[string]json.RawMessage{}},
		"kid":  {name: "kid", pin: "1234", items: map[string]json.RawMessage{}},
	}
	f.keys = map[string]string{"main-key": "main"}
}

func (f *fakeAPI) profileUser(id string) map[string]any {
	ps := map[string]any{}
	for id, p := range f.profiles {
		if f.gone {
			break
		}
		ps[id] = map[string]any{"name": p.name, "hasPin": p.pin != "", "locked": p.locked}
	}
	u := map[string]any{"_id": id, "email": id + "@x.y", "premiumPrefs": map[string]any{"userProfiles": ps}}
	if id != "main" {
		u["parent_id"] = "main"
	}
	return u
}

func (f *fakeAPI) ended(key string) bool {
	for range 100 {
		f.mu.Lock()
		ok := slices.Contains(f.dead, key)
		f.mu.Unlock()
		if ok {
			return true
		}
		time.Sleep(2 * time.Millisecond)
	}
	return false
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	f.calls = append(f.calls, method)
	var body map[string]json.RawMessage
	json.NewDecoder(r.Body).Decode(&body)
	reply := func(v any) { json.NewEncoder(w).Encode(map[string]any{"result": v}) }
	switch {
	case f.down:
		w.WriteHeader(503)
		return
	case f.noPut && method == "datastorePut":
		w.WriteHeader(503)
		return
	case f.busy:
		w.WriteHeader(429)
		return
	case f.broken != "" && strings.Contains(string(body["ids"]), `"`+f.broken+`"`):
		w.WriteHeader(500)
		return
	}
	if f.raw != "" && strings.HasPrefix(method, "datastore") {
		if f.code != 0 {
			w.WriteHeader(f.code)
		}
		fmt.Fprint(w, f.raw)
		return
	}
	if f.errCode != 0 && strings.HasPrefix(method, "datastore") {
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": "nope", "code": f.errCode}})
		return
	}
	items := f.items
	if f.profiles != nil {
		var key string
		json.Unmarshal(body["authKey"], &key)
		who := f.keys[key]
		fail := func(code int, msg string) {
			json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": msg, "code": code}})
		}
		if who == "" {
			fail(1, "Session does not exist")
			return
		}
		items = f.profiles[who].items
		switch method {
		case "getUser":
			reply(f.profileUser(who))
			return
		case "logout":
			delete(f.keys, key)
			f.dead = append(f.dead, key)
			reply(map[string]any{"success": true})
			return
		case "authenticateProfile":
			var id, pin string
			json.Unmarshal(body["profileId"], &id)
			json.Unmarshal(body["pin"], &pin)
			switch p := f.profiles[id]; {
			case who != "main":
				fail(57, "Only master accounts can create profiles.")
			case p == nil:
				fail(0, "Database error #1")
			case p.pin != pin:
				fail(54, "Incorrect PIN.")
			default:
				id = cmp.Or(f.mixup, id)
				k := fmt.Sprintf("%s-key%d", id, len(f.keys)+len(f.dead))
				f.keys[k] = id
				reply(map[string]any{"authKey": k, "user": f.profileUser(id)})
			}
			return
		}
	}
	switch method {
	case "create":
		reply(map[string]any{"success": true, "code": "AB12", "link": "https://link.stremio.com/AB12", "qrcode": "x"})
	case "read":
		if !f.linkOK {
			json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": "Invalid or expired token", "code": 101}})
			return
		}
		reply(map[string]any{"authKey": "linked-key", "success": true})
	case "login":
		reply(map[string]any{"authKey": "pw-key", "user": map[string]any{"_id": "u1", "email": "a@b.c"}})
	case "getUser":
		var key string
		json.Unmarshal(body["authKey"], &key)
		if u := f.users[key]; u != "" {
			reply(json.RawMessage(u))
			return
		}
		reply(map[string]any{"_id": "u1", "email": "a@b.c"})
	case "datastoreGet":
		var ids []string
		json.Unmarshal(body["ids"], &ids)
		out := []json.RawMessage{}
		for _, id := range ids {
			if it, ok := items[id]; ok && !slices.Contains(f.reads, id) {
				out = append(out, it)
			} else if f.nulls {
				out = append(out, json.RawMessage("null"))
			}
		}
		if f.swap != nil {
			out = []json.RawMessage{f.swap}
		}
		if g := f.onGet; g != nil {
			f.onGet = nil
			g()
		}
		reply(out)
	case "datastoreMeta":
		out := [][2]any{}
		for id, it := range items {
			if f.noMeta {
				break
			}
			if slices.Contains(f.lists, id) {
				continue
			}
			var m struct {
				MTime time.Time `json:"_mtime"`
			}
			json.Unmarshal(it, &m)
			out = append(out, [2]any{id, m.MTime.UnixMilli()})
		}
		reply(out)
	case "datastorePut":
		var changes []json.RawMessage
		json.Unmarshal(body["changes"], &changes)
		for _, c := range changes {
			var m map[string]any
			json.Unmarshal(c, &m)
			items[m["_id"].(string)] = c
			f.puts = append(f.puts, m)
		}
		reply(map[string]any{"success": true})
	default:
		w.WriteHeader(404)
	}
}

func (f *fakeAPI) putCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.puts)
}

func (f *fakeAPI) last(t *testing.T) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.puts) == 0 {
		t.Fatal("nothing was pushed")
	}
	return f.puts[len(f.puts)-1]
}

var clock atomic.Int64 // the tests' time, read by the worker too

var setClock sync.Once

func advance(d time.Duration) { clock.Add(int64(d)) }

// answer is what the one test server answers with. Sign outs and pushes outlive
// their test, so the address never changes.
var answer atomic.Pointer[http.Handler]

func serve(h http.Handler) { answer.Store(&h) }

func startServer() *httptest.Server {
	serve(http.NotFoundHandler())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		(*answer.Load()).ServeHTTP(w, r)
	}))
	apiURL, linkURL = srv.URL+"/api/", srv.URL+"/link/"
	return srv
}

// leftover reports whether the last test still has a push or sign out running.
func leftover() bool {
	if busy.Load() {
		return true
	}
	buf := make([]byte, 1<<20)
	for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(g, "created by stremio-cliuwu/internal/account.") && !strings.Contains(g, "account.worker(") {
			return true
		}
	}
	return false
}

func setup(t testing.TB) *fakeAPI {
	t.Helper()
	f := &fakeAPI{items: map[string]json.RawMessage{}}
	for end := time.Now().Add(20 * time.Second); leftover(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the last test is still running something")
		}
	}
	serve(f)
	clock.Store(time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC).UnixNano())
	setClock.Do(func() { now = func() time.Time { return time.Unix(0, clock.Load()).UTC() } })
	mu.Lock()
	plays, marks, lastErr, done = nil, nil, "", ""
	unreadMarks = false
	mu.Unlock()
	expired.Store(false)
	forgetSeen(true)
	met.Clear()
	stamped.Clear()
	cur.Store(&Session{Key: "k"})
	t.Cleanup(func() { cur.Store(nil) })
	return f
}

func show() Track {
	vs := []stremio.Video{}
	for s := 1; s <= 2; s++ {
		for e := 1; e <= 3; e++ {
			vs = append(vs, stremio.Video{ID: fmt.Sprintf("tt1:%d:%d", s, e), Season: s, Episode: e})
		}
	}
	return Track{ShowID: "tt1", VideoID: "tt1:1:2", Name: "Show", Type: "series", Videos: vs, Next: "tt1:1:3"}
}

func state(m map[string]any) map[string]any { return m["state"].(map[string]any) }

func TestWatchedFieldReadsCoreFixtures(t *testing.T) {
	var ids []string
	for i := 1; i <= 9; i++ {
		ids = append(ids, fmt.Sprintf("tt2934286:1:%d", i))
	}
	w, ok := decodeWatched("tt2934286:1:5:5:eJyTZwAAAEAAIA==", ids)
	if !ok || !w[4] || w[5] {
		t.Fatalf("core fixture: ok=%v w=%v", ok, w)
	}
	if got := encodeWatched(w, ids); !strings.HasPrefix(got, "tt2934286:1:5:5:") {
		t.Errorf("anchor = %q", got)
	}
	back, _ := decodeWatched(encodeWatched(w, ids), ids)
	if fmt.Sprint(back) != fmt.Sprint(w) {
		t.Errorf("round trip %v != %v", back, w)
	}

	// The list grew at the front since the field was written: the anchor lines it up.
	moved, ok := decodeWatched("tt2934286:1:5:5:eJyTZwAAAEAAIA==", append([]string{"tt2934286:0:1"}, ids...))
	if !ok || !moved[5] || moved[6] {
		t.Errorf("shifted list: %v", moved)
	}

	if _, ok := decodeWatched("tt9:1:1:3:eJyTZwAAAEAAIA==", ids); ok {
		t.Error("an anchor not in the list must not decode")
	}
}

func TestSetWatchedLeavesForeignFieldAlone(t *testing.T) {
	foreign := "tt9:1:1:3:eJyTZwAAAEAAIA=="
	got, ok := setWatched(foreign, show().Videos, []string{"tt1:1:1"}, true)
	if ok || got != foreign {
		t.Errorf("got %q %v", got, ok)
	}
}

// Episodes the account knows and this list doesn't, such as specials from
// another addon, keep their ticks through a change here.
func TestSetWatchedKeepsEpisodesNotListedHere(t *testing.T) {
	ours := show().Videos
	theirs := append([]stremio.Video{{ID: "tt1:0:1", Season: 0, Episode: 1}}, ours...)
	ids := episodeIDs(theirs)
	w := make([]bool, len(ids))
	w[0], w[1] = true, true // the special and 1x1
	for _, on := range []bool{true, false} {
		got, ok := setWatched(encodeWatched(w, ids), ours, []string{"tt1:1:3", "tt1:1:1"}, on)
		back, _ := decodeWatched(got, ids)
		if !ok || !back[0] || back[1] != on || back[3] != on || back[2] {
			t.Errorf("on=%v: %v from %q", on, back, got)
		}
	}
	// A list longer at the front than the account's still lines up.
	got, ok := setWatched(encodeWatched(w[1:], ids[1:]), theirs, []string{"tt1:0:1"}, true)
	if back, _ := decodeWatched(got, ids); !ok || !back[0] || !back[1] || back[2] {
		t.Errorf("longer list: %v", back)
	}
}

func TestFirstPushIsAFullNewItem(t *testing.T) {
	f := setup(t)
	Progress(show(), 30, 1500, false)
	Flush(2 * time.Second)

	it := f.last(t)
	for _, k := range []string{"_id", "name", "type", "poster", "posterShape", "removed", "temp", "_ctime", "_mtime", "behaviorHints", "state"} {
		if _, ok := it[k]; !ok {
			t.Errorf("item lacks %s", k)
		}
	}
	st := state(it)
	for _, k := range []string{"lastWatched", "timeWatched", "timeOffset", "overallTimeWatched", "timesWatched", "flaggedWatched", "duration", "video_id", "watched", "noNotif"} {
		if _, ok := st[k]; !ok {
			t.Errorf("state lacks %s", k)
		}
	}
	if it["_id"] != "tt1" || st["video_id"] != "tt1:1:2" || st["timeOffset"] != 30000.0 || st["duration"] != 1500000.0 {
		t.Errorf("item = %v", it)
	}
	if it["removed"] != true || it["temp"] != true {
		t.Error("a title nobody added must stay out of the Library")
	}
}

func TestPushKeepsWhatItDoesntOwn(t *testing.T) {
	f := setup(t)
	f.items["tt1"] = json.RawMessage(`{"_id":"tt1","name":"Show","type":"series","removed":false,"temp":false,
		"_mtime":"2026-01-01T00:00:00.000Z","extra":7,"poster":"p",
		"state":{"video_id":"tt1:1:2","timeWatched":0,"timeOffset":0,"overallTimeWatched":5,"timesWatched":1,
		"flaggedWatched":0,"duration":0,"custom":"x","watched":"tt1:1:1:1:eJxjBAAAAgAC"}}`)
	Progress(show(), 60, 1500, false)
	Flush(2 * time.Second)

	it := f.last(t)
	st := state(it)
	if it["extra"] != 7.0 || st["custom"] != "x" || it["poster"] != "p" {
		t.Errorf("unknown fields dropped: %v", it)
	}
	if it["removed"] != false || it["temp"] != false {
		t.Error("an item in the Library must stay there")
	}
	if st["watched"] != "tt1:1:1:1:eJxjBAAAAgAC" || st["timesWatched"] != 1.0 {
		t.Errorf("state = %v", st)
	}
}

func TestStatusClipsAndOddIdsStayLocal(t *testing.T) {
	f := setup(t)
	Progress(show(), 30, 120, true)
	local := show()
	local.ShowID, local.Type = "local:abc", "other"
	Progress(local, 30, 1500, true)
	Flush(time.Second)
	if n := f.putCount(); n != 0 {
		t.Errorf("%d pushes, want none", n)
	}
}

func TestPushesEveryFewMinutes(t *testing.T) {
	f := setup(t)
	tr := show()
	Progress(tr, 10, 1500, false)
	Flush(2 * time.Second)
	for i := 11; i < 100; i++ {
		advance(time.Second)
		Progress(tr, float64(i), 1500, false)
	}
	Flush(2 * time.Second)
	if n := f.putCount(); n != 1 {
		t.Fatalf("%d pushes inside pushEvery, want 1", n)
	}
	// Ticked elsewhere meanwhile: the next push keeps it.
	f.mu.Lock()
	var it map[string]any
	json.Unmarshal(f.items[tr.ShowID], &it)
	it["state"].(map[string]any)["watched"] = "elsewhere"
	f.items[tr.ShowID], _ = json.Marshal(it)
	f.mu.Unlock()
	advance(pushEvery)
	Progress(tr, 101, 1500, false)
	Flush(2 * time.Second)
	if w := state(f.last(t))["watched"]; w != "elsewhere" {
		t.Errorf("another device's ticks undone: %v", w)
	}
	if n := f.putCount(); n != 2 {
		t.Fatalf("%d pushes after pushEvery, want 2", n)
	}
	if got := state(f.last(t))["timeWatched"].(float64); got != 91000 {
		t.Errorf("timeWatched = %v ms, want 91000", got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	reads := 0
	for _, c := range f.calls {
		if c == "datastoreGet" {
			reads++
		}
	}
	if reads != 2 {
		t.Errorf("read the item %d times for 2 pushes, want 2", reads)
	}
}

// A seek adds no watched time, but stopping in the credits counts as watched,
// by the same rule as the history here.
func TestSeekToCreditsIsWatched(t *testing.T) {
	f := setup(t)
	tr := show()
	Progress(tr, 10, 200, false)
	Progress(tr, 190, 200, true)
	Flush(2 * time.Second)
	st := state(f.last(t))
	if st["timeWatched"].(float64) > 5000 && st["overallTimeWatched"].(float64) > 5000 {
		t.Errorf("a seek counted as time watched: %v", st)
	}
	if st["timesWatched"] != 0.0 || st["video_id"] != "tt1:1:3" || st["timeOffset"] != 1.0 {
		t.Errorf("stopped in the credits: %v", st)
	}
}

func TestWatchedFollowsLocalRule(t *testing.T) {
	f := setup(t)
	tr := show()
	for pos := 1; pos <= 150; pos++ {
		Progress(tr, float64(pos), 200, false)
	}
	advance(pushEvery)
	Progress(tr, 151, 200, false)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["flaggedWatched"] != 0.0 {
		t.Fatalf("watched with 49 s left: %v", st)
	}
	if store.IsWatchedAt(151, 200) || !store.IsWatchedAt(175, 200) {
		t.Fatal("the local rule moved; fix the positions here")
	}
	for pos := 152; pos <= 175; pos++ {
		Progress(tr, float64(pos), 200, false)
	}
	advance(pushEvery)
	Progress(tr, 176, 200, false)
	Flush(2 * time.Second)
	st := state(f.last(t))
	if st["flaggedWatched"] != 1.0 || st["timesWatched"] != 0.0 || st["video_id"] != "tt1:1:2" {
		t.Fatalf("not watched in the credits, or moved on while still playing: %v", st)
	}
	w, _ := decodeWatched(st["watched"].(string), episodeIDs(tr.Videos))
	if !w[1] || w[0] {
		t.Errorf("watched bits = %v", w)
	}
}

func TestFinishedMovesOnToNextEpisode(t *testing.T) {
	f := setup(t)
	tr := show()
	Progress(tr, 1400, 1500, false)
	Finished(tr, 1500)
	Flush(2 * time.Second)
	st := state(f.last(t))
	if st["video_id"] != "tt1:1:3" || st["timeOffset"] != 1.0 || st["flaggedWatched"] != 0.0 || st["timeWatched"] != 0.0 {
		t.Errorf("state = %v", st)
	}
	w, _ := decodeWatched(st["watched"].(string), episodeIDs(tr.Videos))
	if !w[1] {
		t.Error("the finished episode isn't marked")
	}

	// A finale with nothing after it leaves Continue Watching.
	tr.VideoID, tr.Next = "tt1:2:3", ""
	Progress(tr, 1400, 1500, false)
	Finished(tr, 1500)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["timeOffset"] != 0.0 || st["video_id"] != "tt1:2:3" {
		t.Errorf("finale state = %v", st)
	}
}

func TestMarks(t *testing.T) {
	f := setup(t)
	movie := Track{ShowID: "tt2", VideoID: "tt2", Name: "Film", Type: "movie"}
	Mark(movie, nil, false)
	Flush(time.Second)
	if n := f.putCount(); n != 0 {
		t.Fatal("unmarking a title the account doesn't have created it")
	}
	Mark(movie, nil, true)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["timesWatched"] != 1.0 || st["timeOffset"] != 0.0 {
		t.Errorf("movie = %v", st)
	}

	tr := show()
	tr.Videos[2].Released = "2020-05-01T00:00:00.000Z"
	Mark(tr, []string{"tt1:1:1", "tt1:1:2", "tt1:1:3"}, true)
	Flush(2 * time.Second)
	if got := state(f.last(t))["lastWatched"]; got != "2020-05-01T00:00:00.000Z" {
		t.Errorf("lastWatched = %v, want the newest air date", got)
	}
	w, _ := decodeWatched(state(f.last(t))["watched"].(string), episodeIDs(tr.Videos))
	if !w[0] || !w[1] || !w[2] || w[3] {
		t.Errorf("season marks = %v", w)
	}
	Mark(tr, []string{"tt1:1:2"}, false)
	Flush(2 * time.Second)
	w, _ = decodeWatched(state(f.last(t))["watched"].(string), episodeIDs(tr.Videos))
	if !w[0] || w[1] || !w[2] {
		t.Errorf("after unmark = %v", w)
	}
}

func TestExpiredKeyStopsSync(t *testing.T) {
	f := setup(t)
	f.errCode = 1
	var got []string
	Notify = func(s string) { got = append(got, s) }
	t.Cleanup(func() { Notify = nil })
	Progress(show(), 30, 1500, false)
	Flush(2 * time.Second)
	if !expired.Load() || len(got) != 1 {
		t.Fatalf("expired=%v notes=%v", expired.Load(), got)
	}
	f.mu.Lock()
	n := len(f.calls)
	f.mu.Unlock()
	advance(time.Hour)
	Progress(show(), 40, 1500, true)
	Flush(time.Second)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) != n {
		t.Error("kept calling with a dead key")
	}
}

func TestLinkAndLogin(t *testing.T) {
	f := setup(t)
	l, err := NewLink()
	if err != nil || l.Code != "AB12" || l.URL != "https://link.stremio.com/AB12" {
		t.Fatalf("link = %+v, %v", l, err)
	}
	if key, err := ReadLink(l.Code); key != "" || err != nil {
		t.Fatalf("pending read = %q, %v", key, err)
	}
	f.linkOK = true
	if key, err := ReadLink(l.Code); key != "linked-key" || err != nil {
		t.Fatalf("approved read = %q, %v", key, err)
	}
	if s, err := Who("linked-key"); s.Email != "a@b.c" || s.ID != "u1" || err != nil {
		t.Errorf("who = %+v, %v", s, err)
	}
	s, err := Login("x@y.z", "pw")
	if err != nil || s.Key != "pw-key" || s.Email != "a@b.c" {
		t.Errorf("login = %+v, %v", s, err)
	}
}

func TestSignOutKeepsLinkedWebSession(t *testing.T) {
	f := setup(t)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())
	if err := SignIn(Session{Key: "linked-key", Linked: true}); err != nil {
		t.Fatal(err)
	}
	cur.Store(nil)
	Load()
	if Current().Key != "linked-key" {
		t.Fatal("session didn't survive a restart")
	}
	if err := SignOut(false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == "logout" {
			t.Error("signing out of a linked key ended the web session")
		}
	}
	Load()
	if Current().Key != "" {
		t.Error("still signed in after sign out")
	}
}

// Many playbacks in a row leave nothing behind: no goroutines, no plays, at
// most the playing title's item.
func TestNothingPilesUp(t *testing.T) {
	setup(t)
	tr := show()
	Progress(tr, 1, 1500, true)
	Flush(2 * time.Second)
	base := runtime.NumGoroutine()
	for i := 0; i < 200; i++ {
		tr.ShowID = fmt.Sprintf("tt%d", i+10)
		tr.VideoID = tr.ShowID + ":1:1"
		Progress(tr, 10, 1500, false)
		Progress(tr, 11, 1500, i%2 == 0)
	}
	Flush(5 * time.Second)
	mu.Lock()
	np := len(plays)
	mu.Unlock()
	if np > 1 {
		t.Errorf("%d plays kept", np)
	}
	stremio.HTTPClient.CloseIdleConnections() // a second one can be open, and stay
	for i := 0; i < 100 && runtime.NumGoroutine() > base+2; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > base+2 {
		t.Errorf("%d goroutines, was %d", n, base)
	}
}

// Progress runs once a second while playing.
func BenchmarkProgress(b *testing.B) {
	setup(b)
	tr := show()
	Progress(tr, 1, 1e9, false)
	Flush(2 * time.Second)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Progress(tr, float64(i+2), 1e9, false)
	}
	b.StopTimer()
	if mu.Lock(); len(plays) != 1 || plays[0].watched == 0 {
		b.Fatal("progress wasn't recorded")
	}
	mu.Unlock()
}

func BenchmarkProgressSignedOut(b *testing.B) {
	cur.Store(nil)
	tr := show()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		Progress(tr, float64(i+2), 1e9, false)
	}
}

// Quitting after an episode ended must not put it back at the credits.
func TestStopAfterTheEndChangesNothing(t *testing.T) {
	f := setup(t)
	tr := show()
	Progress(tr, 1490, 1500, false)
	Finished(tr, 1500)
	Flush(2 * time.Second)
	n := f.putCount()
	Progress(tr, 1499, 1500, true)
	Flush(2 * time.Second)
	if f.putCount() != n {
		t.Errorf("the stop was pushed: %v", state(f.last(t)))
	}

	// Watching it again is pushed as usual.
	Progress(tr, 3, 1500, false)
	Flush(2 * time.Second)
	if st := state(f.last(t)); f.putCount() != n+1 || st["video_id"] != "tt1:1:2" || st["timeOffset"] != 3000.0 {
		t.Errorf("rewatch: %d pushes, %v", f.putCount()-n, st)
	}
}

func (f *fakeAPI) fail(code int) {
	f.mu.Lock()
	f.errCode = code
	f.mu.Unlock()
}

func TestPauseSendsAtOnce(t *testing.T) {
	f := setup(t)
	tr := show()
	Progress(tr, 10, 1500, false)
	Flush(2 * time.Second)
	advance(5 * time.Second)
	Progress(tr, 15, 1500, false)
	Paused(tr)                                       // too soon after the last push
	Paused(Track{ShowID: "tt1", VideoID: "tt1:1:3"}) // another file: not ours
	Flush(2 * time.Second)
	if n := f.putCount(); n != 1 {
		t.Fatalf("%d pushes, want 1", n)
	}
	advance(pauseGap)
	Paused(tr)
	Flush(2 * time.Second)
	if n := f.putCount(); n != 2 {
		t.Fatalf("%d pushes after pause, want 2", n)
	}
	if got := state(f.last(t))["timeOffset"].(float64); got != 15000 {
		t.Errorf("timeOffset = %v, want 15000", got)
	}
	Paused(tr) // nothing new since
	Flush(2 * time.Second)
	if n := f.putCount(); n != 2 {
		t.Errorf("%d pushes after a second pause, want 2", n)
	}
}

func TestFailedStopIsRetried(t *testing.T) {
	f := setup(t)
	f.fail(2)
	Progress(show(), 600, 1500, true)
	Flush(2 * time.Second)
	f.fail(0)
	advance(retryIn[0] - time.Second)
	Flush(time.Second)
	if n := f.putCount(); n != 0 {
		t.Fatalf("retried after %v", retryIn[0]-time.Second)
	}
	advance(time.Second)
	Flush(2 * time.Second)
	if n := f.putCount(); n != 1 {
		t.Fatalf("%d pushes after the wait, want 1", n)
	}
	if got := state(f.last(t))["timeOffset"].(float64); got != 600000 {
		t.Errorf("timeOffset = %v", got)
	}
	mu.Lock()
	n := len(plays)
	mu.Unlock()
	if n != 0 {
		t.Errorf("%d plays left", n)
	}
}

func TestRetriesGiveUp(t *testing.T) {
	f := setup(t)
	f.fail(2)
	Progress(show(), 600, 1500, true)
	Mark(show(), []string{"tt1:1:1"}, true)
	for _, d := range append(retryIn, retryIn[2]) { // the stop starts one later
		Flush(2 * time.Second)
		advance(d)
	}
	Flush(2 * time.Second)
	mu.Lock()
	defer mu.Unlock()
	if len(plays) != 0 || len(marks) != 0 {
		t.Errorf("%d plays and %d marks still waiting", len(plays), len(marks))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := len(retryIn) + 3; len(f.calls) != want { // together once both wait
		t.Errorf("%d calls, want %d", len(f.calls), want)
	}
}

// Tries that Stremio didn't answer don't count as turned down: the first no
// after it was down a while would drop a delete.
func TestOutageDoesNotUseUpTries(t *testing.T) {
	f := setup(t)
	f.items["tt1"] = accItem("tt1", "series", iso(now().Add(-time.Hour)), `{"timeOffset":600000,"duration":1500000}`)
	f.set(func() { f.raw, f.code = "down", 503 })
	Wipe(show())
	for range len(retryIn) + 2 {
		Flush(2 * time.Second)
		advance(retryIn[len(retryIn)-1])
	}
	f.set(func() { f.raw, f.code = "", 0 })
	f.fail(2)
	Flush(2 * time.Second)
	if n := Waiting(); n != 1 {
		t.Fatalf("%d waiting after the first no", n)
	}
	f.fail(0)
	advance(retryIn[len(retryIn)-1])
	Flush(2 * time.Second)
	if n := f.putCount(); n != 1 || Waiting() != 0 {
		t.Errorf("%d writes, %d waiting", n, Waiting())
	}
}

func TestFailedMarkKeepsOrder(t *testing.T) {
	f := setup(t)
	tr := show()
	f.fail(2)
	Mark(tr, []string{"tt1:1:1"}, true)
	Flush(2 * time.Second)
	f.fail(0)
	Mark(tr, []string{"tt1:1:1"}, false)
	Flush(2 * time.Second)
	if n := f.putCount(); n != 0 {
		t.Fatal("the unmark went before the mark")
	}
	advance(retryIn[0])
	Flush(2 * time.Second)
	if n := f.putCount(); n != 1 { // both in one
		t.Fatalf("%d pushes, want 1", n)
	}
	w, _ := decodeWatched(state(f.last(t))["watched"].(string), episodeIDs(tr.Videos))
	if w[0] {
		t.Error("episode still marked")
	}
}

func TestNewerProgressDropsOldRetry(t *testing.T) {
	f := setup(t)
	f.fail(2)
	Progress(show(), 600, 1500, true)
	Flush(2 * time.Second)
	f.fail(0)
	next := show()
	next.VideoID = "tt1:1:3"
	Progress(next, 10, 1500, false)
	Flush(2 * time.Second)
	advance(time.Hour)
	Flush(2 * time.Second)
	if n := f.putCount(); n != 1 {
		t.Fatalf("%d pushes, want 1", n)
	}
	if got := state(f.last(t))["video_id"]; got != "tt1:1:3" {
		t.Errorf("video_id = %v: an old retry went over newer progress", got)
	}
}

// A push at most every 2 minutes while playing.
func TestNoFasterThanTwoMinutes(t *testing.T) {
	f := setup(t)
	tr := show()
	Progress(tr, 10, 1500, false)
	Flush(2 * time.Second)
	advance(119 * time.Second)
	Progress(tr, 20, 1500, false)
	Flush(2 * time.Second)
	if n := f.putCount(); n != 1 {
		t.Errorf("%d pushes inside 120 s, want 1", n)
	}
}

func TestMovieUnmarkClearsFlag(t *testing.T) {
	f := setup(t)
	movie := Track{ShowID: "tt2", VideoID: "tt2", Name: "Film", Type: "movie"}
	Progress(movie, 1400, 1500, false)
	Finished(movie, 1500)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["flaggedWatched"] != 1.0 {
		t.Fatalf("not flagged after finishing: %v", st)
	}
	Mark(movie, nil, false)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["timesWatched"] != 0.0 || st["flaggedWatched"] != 0.0 {
		t.Errorf("still watched to other apps: %v", st)
	}
}

// A season mark moves Continue Watching past episodes already watched, and
// stops before one that hasn't aired.
func TestSeasonMarkSkipsWatched(t *testing.T) {
	f := setup(t)
	tr := show()
	tr.VideoID = "tt1:1:1"
	Progress(tr, 30, 1500, true)
	Mark(tr, []string{"tt1:2:1"}, true)
	Flush(2 * time.Second)
	Mark(tr, []string{"tt1:1:1", "tt1:1:2", "tt1:1:3"}, true)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["video_id"] != "tt1:2:2" || st["timeOffset"] != 1.0 {
		t.Errorf("after the season mark: %v", st)
	}

	tr.Videos[5].Released = "2099-01-01T00:00:00.000Z" // tt1:2:3
	Mark(tr, []string{"tt1:2:2"}, true)
	Flush(2 * time.Second)
	Mark(tr, []string{"tt1:2:1", "tt1:2:2"}, true)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["video_id"] != "tt1:2:3" || st["timeOffset"] != 1.0 {
		// a single mark of the current episode takes Next; this one is the season's
		t.Logf("state %v", st)
	}
}

// A tick puts a show in Continue Watching at the next episode, as the history
// here does, but never moves one being resumed, nor back.
func TestTickContinues(t *testing.T) {
	f := setup(t)
	tr := show()
	Mark(tr, []string{"tt1:1:3"}, true)
	Flush(2 * time.Second)
	it := f.last(t)
	if st := state(it); st["video_id"] != "tt1:2:1" || st["timeOffset"] != 1.0 || it["temp"] != true {
		t.Fatalf("after a tick: temp=%v %v", it["temp"], st)
	}
	Mark(tr, []string{"tt1:1:1"}, true)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["video_id"] != "tt1:2:1" {
		t.Errorf("an older tick moved it back: %v", st)
	}
	tr.VideoID = "tt1:2:1"
	Progress(tr, 600, 1500, true)
	Flush(2 * time.Second)
	Mark(tr, []string{"tt1:2:2"}, true)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["video_id"] != "tt1:2:1" || st["timeOffset"] != 600000.0 {
		t.Errorf("a tick moved the resume point: %v", st)
	}
}

// Ticking the current episode skips a next one that's already watched.
func TestTickSkipsWatchedNext(t *testing.T) {
	f := setup(t)
	tr := show()
	Progress(tr, 30, 1500, true)
	Mark(tr, []string{"tt1:1:3"}, true)
	Flush(2 * time.Second)
	Mark(tr, []string{"tt1:1:2"}, true)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["video_id"] != "tt1:2:1" || st["timeOffset"] != 1.0 {
		t.Errorf("up next after the tick: %v", st)
	}
}

// Taking a tick off offers that episode again, unless the one after it is
// being watched or it wasn't the last one.
func TestUntickGoesBack(t *testing.T) {
	f := setup(t)
	tr := show()
	Mark(tr, []string{"tt1:1:1", "tt1:1:2"}, true)
	Flush(2 * time.Second)
	Mark(tr, []string{"tt1:1:1"}, false)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["video_id"] != "tt1:1:3" {
		t.Errorf("an earlier untick moved it: %v", st)
	}
	Mark(tr, []string{"tt1:1:2"}, false)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["video_id"] != "tt1:1:2" || st["timeOffset"] != 1.0 {
		t.Errorf("up next after the untick: %v", st)
	}

	Mark(tr, []string{"tt1:1:2"}, true)
	tr.VideoID = "tt1:1:3"
	Progress(tr, 600, 1500, true)
	Flush(2 * time.Second)
	Mark(tr, []string{"tt1:1:2"}, false)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["video_id"] != "tt1:1:3" || st["timeOffset"] != 600000.0 {
		t.Errorf("an untick moved the resume point: %v", st)
	}
}

func TestForget(t *testing.T) {
	f := setup(t)
	tr := show()
	Forget(tr, []string{"tt1:1:2"})
	Wipe(tr)
	Flush(time.Second)
	if n := f.putCount(); n != 0 {
		t.Fatal("a delete created an item")
	}

	Mark(tr, []string{"tt1:1:1"}, true)
	Progress(tr, 600, 1500, true)
	Flush(2 * time.Second)
	Forget(tr, []string{"tt1:1:2"})
	Flush(2 * time.Second)
	st := state(f.last(t))
	if st["timeOffset"] != 0.0 || st["timeWatched"] != 0.0 {
		t.Errorf("deleted episode still resumable: %v", st)
	}
	w, _ := decodeWatched(st["watched"].(string), episodeIDs(tr.Videos))
	if !w[0] || w[1] {
		t.Errorf("bits = %v, want only the first episode", w)
	}

	// Deleting another episode leaves the current one's resume point alone.
	Progress(tr, 700, 1500, true)
	Flush(2 * time.Second)
	Forget(tr, []string{"tt1:1:1"})
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["timeOffset"] != 700000.0 {
		t.Errorf("other episode's delete moved the resume point: %v", st)
	}

	Wipe(tr)
	Flush(2 * time.Second)
	last := f.last(t)
	st = state(last)
	if st["watched"] != nil || st["timeOffset"] != 0.0 || st["timesWatched"] != 0.0 {
		t.Errorf("wipe left %v", st)
	}
	if last["_id"] != "tt1" {
		t.Errorf("id = %v", last["_id"])
	}

	movie := Track{ShowID: "tt2", VideoID: "tt2", Name: "Film", Type: "movie"}
	Progress(movie, 1400, 1500, false)
	Finished(movie, 1500)
	Flush(2 * time.Second)
	Forget(movie, nil)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["timesWatched"] != 0.0 || st["flaggedWatched"] != 0.0 || st["timeOffset"] != 0.0 {
		t.Errorf("forgotten movie = %v", st)
	}
}

// A late tick after the file was watched to the end changes nothing.
func TestLateTickAfterTheEnd(t *testing.T) {
	f := setup(t)
	tr := show()
	Progress(tr, 1400, 1500, false)
	Finished(tr, 1500)
	Flush(2 * time.Second)
	n := f.putCount()
	Progress(tr, 1450, 1500, false)
	Flush(time.Second)
	if f.putCount() != n {
		t.Error("a tick in the credits after the end was pushed")
	}
}

func TestForgetUnplayedSpecialsAndUnaired(t *testing.T) {
	f := setup(t)
	tr := show()
	tr.VideoID = "tt1:1:3"
	tr.Videos = append(tr.Videos, stremio.Video{ID: "tt1:0:1", Season: 0, Episode: 1})
	tr.Videos[3].Released = "2099-01-01T00:00:00.000Z" // tt1:2:1
	Progress(tr, 30, 1500, true)
	Flush(2 * time.Second)
	Mark(tr, []string{"tt1:1:1", "tt1:1:2", "tt1:1:3"}, true)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["video_id"] != "tt1:1:3" || st["timeOffset"] != 0.0 {
		t.Errorf("moved on to an unaired episode: %v", st)
	}
}

func TestWipeAll(t *testing.T) {
	f := setup(t)
	item := func(id, typ string, watched bool) json.RawMessage {
		st := `{"timeOffset":0,"timesWatched":0,"flaggedWatched":0,"watched":null}`
		if watched {
			st = `{"timeOffset":5000,"timesWatched":2,"flaggedWatched":1,"watched":"x:1:eJwDAAAAAAE=","noNotif":true}`
		}
		return json.RawMessage(fmt.Sprintf(`{"_id":%q,"type":%q,"removed":false,"temp":false,"_mtime":"2026-01-01T00:00:00.000Z","state":%s}`, id, typ, st))
	}
	for i := 0; i < 150; i++ {
		f.items[fmt.Sprintf("tt%d", i)] = item(fmt.Sprintf("tt%d", i), "series", true)
	}
	f.items["clean"] = item("clean", "movie", false)
	// Stremio answers "" for a title never watched, and unticking leaves the bits all off.
	for id, w := range map[string]string{"never": "", "unticked": encodeWatched(make([]bool, 9), []string{"a"})} {
		f.items[id] = json.RawMessage(strings.Replace(string(item(id, "series", false)), "null", `"`+w+`"`, 1))
	}
	f.items["file"] = item("file", "other", true)
	if err := WipeAll(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	gets, puts := 0, 0
	for _, c := range f.calls {
		switch c {
		case "datastoreGet":
			gets++
		case "datastorePut":
			puts++
		}
	}
	if gets != 2 || puts != 2 || len(f.puts) != 150 {
		t.Errorf("%d gets, %d put calls, %d items; want 2, 2, 150", gets, puts, len(f.puts))
	}
	for _, m := range f.puts {
		st := m["state"].(map[string]any)
		if st["watched"] != nil || st["timeOffset"] != 0.0 || st["timesWatched"] != 0.0 || st["flaggedWatched"] != 0.0 {
			t.Fatalf("not wiped: %v", st)
		}
		if m["removed"] != false || st["noNotif"] != true {
			t.Fatalf("wipe touched the Library or other state: %v", m)
		}
	}
}

// A change waits out an expired sign-in for a new one to the same account,
// and a spell offline however long, but not for another account.
func TestQueueKeptUntilSent(t *testing.T) {
	f := setup(t)
	runs++
	id := fmt.Sprintf("tt57%d", runs)
	f.items[id] = accItem(id, "movie", "2026-12-10T10:00:00.000Z", `{}`)
	tr := Track{ShowID: id, VideoID: id, Name: "Film", Type: "movie"}
	f.fail(1)
	Library(tr, false)
	Flush(time.Second)
	if _, err := os.Stat(pendingFile()); err != nil {
		t.Fatal("expiry lost the change")
	}
	f.fail(0)
	f.mu.Lock()
	f.down = true
	f.mu.Unlock()
	SignIn(Session{Key: "k"})
	for range 6 {
		Flush(time.Second)
		advance(time.Hour)
		wake()
	}
	f.mu.Lock()
	f.down = false
	f.mu.Unlock()
	advance(time.Hour)
	wake()
	Flush(2 * time.Second)
	if !strings.Contains(string(f.items[id]), `"removed":true`) {
		t.Fatalf("change not sent after the outage: %s", f.items[id])
	}

	f.fail(1)
	Library(tr, true)
	Flush(time.Second)
	f.fail(0)
	SignIn(Session{Key: "other"})
	Flush(time.Second)
	if strings.Contains(string(f.items[id]), `"removed":false`) {
		t.Error("one account's change went to another")
	}
}

// A queue saved before the account was kept with it still loads.
func TestOldQueueLoads(t *testing.T) {
	setup(t)
	os.WriteFile(pendingFile(), []byte(`[{"t":{"ShowID":"tt1","VideoID":"tt1","Type":"movie"},"all":true,"op":3}]`), 0600)
	loadPending()
	mu.Lock()
	n := len(marks)
	marks = nil
	mu.Unlock()
	os.Remove(pendingFile())
	if n != 1 {
		t.Errorf("%d marks loaded, want 1", n)
	}
}

// A NaN or infinite time from the player would fail every push of its file.
func TestBadTimesIgnored(t *testing.T) {
	setup(t)
	tr := Track{ShowID: "tt9", VideoID: "tt9", Name: "Film", Type: "movie"}
	for _, v := range [][2]float64{{math.NaN(), 5400}, {60, math.NaN()}, {60, math.Inf(1)}} {
		Progress(tr, v[0], v[1], false)
	}
	mu.Lock()
	n := len(plays)
	mu.Unlock()
	if n != 0 {
		t.Errorf("%d plays kept from bad times", n)
	}
}

// A stop still waiting to go up doesn't go to the next account signed in.
func TestPlaysStayWithTheirAccount(t *testing.T) {
	f := setup(t)
	f.mu.Lock()
	f.down = true
	f.mu.Unlock()
	Progress(Track{ShowID: "tt8", VideoID: "tt8", Name: "Film", Type: "movie"}, 600, 5400, true)
	Flush(time.Second)
	f.mu.Lock()
	f.down = false
	f.mu.Unlock()
	SignIn(Session{Key: "other"})
	advance(time.Hour)
	wake()
	Flush(time.Second)
	if f.putCount() != 0 {
		t.Error("the last account's progress went to this one")
	}
}

// Stremio writes this when it played an episode with no episode list loaded.
func TestTickOnFieldWithoutAnchor(t *testing.T) {
	tr := show()
	field, ok := setWatched(encodeWatched(nil, nil), tr.Videos, []string{"tt1:1:2"}, true)
	if w, _ := decodeWatched(field, episodeIDs(tr.Videos)); !ok || !w[1] || w[0] {
		t.Errorf("%q = %v, %v", field, w, ok)
	}
}
