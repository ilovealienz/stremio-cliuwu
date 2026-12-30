package account

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Signing out with "remove" goes by SyncNow having worked.
func TestSyncNowSaysExpired(t *testing.T) {
	setup(t)
	expired.Store(true)
	if _, _, err := SyncNow(nil, nil); !errors.Is(err, ErrSession) {
		t.Errorf("SyncNow with an expired sign-in = %v, want ErrSession", err)
	}
}

func TestQueueOutlivesSignOut(t *testing.T) {
	f := setup(t)
	s := Session{Key: "k1", Email: "q@b.c", Linked: true}
	SignIn(s)
	expired.Store(true)
	mu.Lock()
	marks = []mark{{t: Track{ShowID: "tt880", VideoID: "tt880", Name: "F", Type: "movie"}, on: true, isAll: true}}
	savePending()
	mu.Unlock()
	SignOut(false)
	if Waiting() != 0 {
		t.Fatal("marks left for whoever signs in next")
	}
	SignIn(s)
	for end := time.Now().Add(2 * time.Second); f.putCount() == 0 && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond) // sent with nothing else asking
	}
	if f.putCount() != 1 {
		t.Error("a mark that waited for the sign-in was dropped by signing out")
	}

	SignOut(false)
	mu.Lock()
	marks = nil
	mu.Unlock()
	SignIn(s)
	f.fail(500)
	Mark(Track{ShowID: "tt881", VideoID: "tt881", Name: "F", Type: "movie"}, nil, true)
	Flush(2 * time.Second)
	SignOut(false)
	f.fail(0)
	SignIn(Session{Key: "k2", Email: "other@b.c", Linked: true})
	Flush(2 * time.Second)
	if Waiting() != 0 || f.putCount() != 1 {
		t.Error("another account got the mark")
	}
	SignOut(false)
}

func TestUploadWithoutEpisodesWaits(t *testing.T) {
	f := setup(t)
	n, err := Upload([]store.Local{
		{ID: "tt884", Name: "S", Type: "series", At: 2000, Watched: [][2]int{{1, 1}}},
		{ID: "tt885", Name: "F", Type: "movie", At: 2000, MovieWatched: true},
	}, func(store.Local) []stremio.Video { return nil })
	if n != 1 || err == nil {
		t.Errorf("Upload = %d, %v; want the film sent and the show reported", n, err)
	}
	if f.items["tt884"] != nil {
		t.Error("the show went up without its ticks, and so looks sent")
	}
}

func iso(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func TestUploadFinishedClearsResume(t *testing.T) {
	f := setup(t)
	tr := show()
	f.items["tt1"] = accItem("tt1", "series", iso(time.Unix(1000, 0)), `{"video_id":"tt1:1:1","timeOffset":600000,"duration":1440000}`)
	f.items["tt886"] = accItem("tt886", "movie", iso(time.Unix(1000, 0)), `{"video_id":"tt886","timeOffset":600000,"duration":5400000}`)
	Upload([]store.Local{
		{ID: "tt1", Name: "S", Type: "series", At: 2000, Watched: [][2]int{{1, 1}}, Season: 1, Episode: 1, Done: true},
		{ID: "tt886", Name: "F", Type: "movie", At: 2000, MovieWatched: true, Done: true},
	}, func(store.Local) []stremio.Video { return tr.Videos })
	for id, want := range map[string]float64{"tt1": 1, "tt886": 0} {
		var m map[string]any
		json.Unmarshal(f.items[id], &m)
		if got := state(m)["timeOffset"]; got != want {
			t.Errorf("%s still resumes at %v, want %v", id, got, want)
		}
		if id == "tt1" && state(m)["video_id"] != "tt1:1:2" {
			t.Errorf("series at %v, want the next episode", state(m)["video_id"])
		}
	}
}

// setSeen is the account's state as of the last sync.
func setSeen(id string, at time.Time) {
	seenMu.Lock()
	loadSeen()
	seen[id] = at.UnixMilli()
	seenMu.Unlock()
}

// Here at ten, on the TV at eleven, then sync now: both ticks end up there.
func TestSyncNowMergesBothSides(t *testing.T) {
	f := setup(t)
	tr := show()
	ids := episodeIDs(tr.Videos)
	base := now().Add(-3 * time.Hour)
	setSeen("tt1", base)
	f.items["tt1"] = accItem("tt1", "series", iso(base.Add(2*time.Hour)),
		`{"watched":"`+encodeWatched([]bool{false, false, true, false, false, false}, ids)+`","video_id":"`+ids[3]+`","timeOffset":600000,"duration":1440000,"lastWatched":"`+iso(base.Add(2*time.Hour))+`"}`)
	l := store.Local{ID: "tt1", Name: "Show", Type: "series", At: base.Add(time.Hour).Unix(), LastWatched: base.Add(time.Hour).Unix(),
		Watched: [][2]int{{1, 1}, {1, 2}}, WatchedAt: []int64{base.Add(-time.Hour).Unix(), base.Add(time.Hour).Unix()}, Season: 1, Episode: 2, Done: true}
	vids := func(store.Local) []stremio.Video { return tr.Videos }
	if _, _, err := SyncNow([]store.Local{l}, vids); err != nil {
		t.Fatal(err)
	}
	st := state(f.last(t))
	w, _ := decodeWatched(fmt.Sprint(st["watched"]), ids)
	if len(w) == 0 || !w[1] || !w[2] {
		t.Errorf("watched = %v, want the episode from here added", w)
	}
	if w[0] {
		t.Error("an episode unticked on the account, not touched here since, came back")
	}
	if st["timeOffset"] != 600000.0 || st["video_id"] != ids[3] {
		t.Errorf("the account's newer resume point changed: %v", st)
	}
	n := f.putCount()
	SyncNow([]store.Local{l}, vids)
	if f.putCount() != n {
		t.Error("sent again with nothing new")
	}
}

func TestUploadPartsShareAnItem(t *testing.T) {
	f := setup(t)
	tr := show()
	ids := episodeIDs(tr.Videos)
	for i, k := range []string{"kitsu:8831", "kitsu:8832"} {
		store.AddHistory(store.HistoryEntry{ID: k, Name: k, Type: "series", Source: "anime", Season: 1, Episode: i + 1, VideoID: fmt.Sprintf("tt883:1:%d", i+1)}, 0)
	}
	vs := append([]stremio.Video(nil), tr.Videos...)
	n, err := Upload([]store.Local{
		{ID: "kitsu:8832", Name: "B", Type: "series", At: 3000, Watched: [][2]int{{1, 2}}, WatchedAt: []int64{3000}},
		{ID: "kitsu:8831", Name: "A", Type: "series", At: 2000, Watched: [][2]int{{1, 1}}, WatchedAt: []int64{2000}},
	}, func(store.Local) []stremio.Video { return vs })
	if err != nil || n != 1 {
		t.Fatalf("Upload = %d, %v; want one item", n, err)
	}
	w, _ := decodeWatched(fmt.Sprint(state(f.last(t))["watched"]), ids)
	if len(w) == 0 || !w[0] || !w[1] {
		t.Errorf("watched = %v, want both parts' ticks", w)
	}
}

// A heart on the website isn't newer watching.
func TestLibraryChangeKeepsNewerPosition(t *testing.T) {
	f := setup(t)
	const id = "tt990820"
	base := time.Now().Add(-3 * time.Hour)
	store.AddHistory(store.HistoryEntry{ID: id, Name: "F", Type: "movie", VideoID: id}, 0)
	store.UpdatePosition(id, 1200, 5400)
	setSeen(id, base)
	f.items[id] = accItem(id, "movie", iso(time.Now().Add(time.Hour)),
		`{"video_id":"`+id+`","timeOffset":300000,"duration":5400000,"lastWatched":"`+iso(base)+`"}`)
	var ls []store.Local
	for _, l := range store.LocalTitles() {
		if l.ID == id {
			ls = append(ls, l)
		}
	}
	SyncNow(ls, nil)
	if p, _, _ := store.GetPosition(id); p != 1200 {
		t.Errorf("resume point here = %v, want 1200 kept", p)
	}
	if p := state(f.last(t))["timeOffset"]; p != 1200000.0 {
		t.Errorf("on the account = %v, want 1200000", p)
	}
}

// Autoplay starts the next episode while the last one's end waits to retry.
func TestNextEpisodeKeepsTheLastTick(t *testing.T) {
	f := setup(t)
	tr := show()
	Progress(tr, 100, 1440, false)
	Flush(2 * time.Second)
	f.fail(500)
	Finished(tr, 1440)
	Flush(2 * time.Second)
	f.fail(0)
	next := tr
	next.VideoID = "tt1:1:3"
	Progress(next, 10, 1440, false)
	Flush(2 * time.Second)
	advance(time.Hour)
	Flush(2 * time.Second)
	st := state(f.last(t))
	w, _ := decodeWatched(fmt.Sprint(st["watched"]), episodeIDs(tr.Videos))
	if len(w) == 0 || !w[1] {
		t.Errorf("watched = %v, want the finished episode ticked", w)
	}
	if st["video_id"] != "tt1:1:3" || st["timeOffset"] != 10000.0 {
		t.Errorf("resume = %v at %v, want the new episode's", st["video_id"], st["timeOffset"])
	}
}

// Giving up on a finished file's stop leaves its tick to go up later.
func TestGivingUpKeepsTheTick(t *testing.T) {
	f := setup(t)
	f.mu.Lock()
	f.down = true
	f.mu.Unlock()
	Finished(show(), 1440)
	for range 6 {
		Flush(2 * time.Second)
		advance(time.Hour)
	}
	f.mu.Lock()
	f.down = false
	f.mu.Unlock()
	Flush(2 * time.Second)
	w, _ := decodeWatched(fmt.Sprint(state(f.last(t))["watched"]), episodeIDs(show().Videos))
	if len(w) == 0 || !w[1] {
		t.Errorf("watched = %v, want the finished episode ticked", w)
	}
}

// An item the account had last time isn't written anew because one read
// came back without it.
func TestMissingItemIsNotReplaced(t *testing.T) {
	f := setup(t)
	setSeen("tt887", now())
	Mark(Track{ShowID: "tt887", VideoID: "tt887", Name: "F", Type: "movie"}, nil, true)
	Flush(2 * time.Second)
	if f.putCount() != 0 || Waiting() != 1 {
		t.Errorf("%d puts, %d waiting; want the mark to wait", f.putCount(), Waiting())
	}
}

func TestSignOutDuringPull(t *testing.T) {
	f := setup(t)
	f.items["tt888"] = accItem("tt888", "movie", iso(time.Now().Add(time.Hour)), `{"timesWatched":1,"video_id":"tt888","lastWatched":"`+iso(time.Now())+`"}`)
	f.onGet = func() {
		cur.Store(nil)
		seenMu.Lock()
		seen, lib = nil, nil
		seenMu.Unlock()
	}
	Pull(true)
	if _, _, w := store.GetPosition("tt888"); w {
		t.Error("titles came in after signing out")
	}
}

// Our own push lands between a pull's read and its use.
func TestPushDuringPullKeepsFavourite(t *testing.T) {
	f := setup(t)
	const id = "tt889"
	store.ToggleFav(store.Favourite{ID: id, Name: "F", Type: "movie"})
	mt := time.Now().Add(-time.Hour)
	f.items[id] = json.RawMessage(`{"_id":"` + id + `","name":"F","type":"movie","removed":true,"temp":true,"_mtime":"` + iso(mt) + `","state":{}}`)
	f.onGet = func() { sent([]json.RawMessage{accItem(id, "movie", iso(mt.Add(time.Second)), `{}`)}, nil) }
	Pull(true)
	if favsFor(id) != 1 {
		t.Error("a favourite just added was taken away by an older read")
	}
}

// A mark being sent is still unsent: it is in the file, and a pull leaves
// its title alone.
func TestMarkInFlightStillWaits(t *testing.T) {
	f := setup(t)
	const id = "tt892"
	f.items[id] = accItem(id, "movie", "2026-12-10T10:00:00.000Z", `{}`)
	saved, waits := false, false
	f.onGet = func() {
		mu.Lock()
		savePending() // as another mark made meanwhile does
		mu.Unlock()
		_, err := os.Stat(pendingFile())
		saved, waits = err == nil, pending(id)
	}
	Library(Track{ShowID: id, VideoID: id, Name: "F", Type: "movie"}, false)
	Flush(2 * time.Second)
	if !saved || !waits {
		t.Errorf("in the file %v, pending %v", saved, waits)
	}
	if _, err := os.Stat(pendingFile()); err == nil || pending(id) {
		t.Error("still waiting once sent")
	}
}

func TestManualDropsOpenPlay(t *testing.T) {
	f := setup(t)
	f.items["tt1"] = accItem("tt1", "series", iso(now().Add(-time.Hour)), `{}`)
	Progress(show(), 200, 1440, false)
	Flush(2 * time.Second)
	SetManual(true)
	defer Manual.Store(false)
	SyncNow(nil, nil)
	if n := f.count("datastoreMeta"); n != 2 { // the pull's and the upload's
		t.Error("sync now thinks something is still playing")
	}
}

func TestWipeAllClearsTheQueue(t *testing.T) {
	setup(t)
	Manual.Store(true)
	defer Manual.Store(false)
	tr := Track{ShowID: "tt890", VideoID: "tt890", Name: "F", Type: "movie"}
	Mark(tr, nil, true)
	Library(tr, true)
	WipeAll()
	if n := Waiting(); n != 1 {
		t.Errorf("%d changes wait after clearing everything, want only the favourite", n)
	}
}

// Signing out while sync now waits isn't a sync that worked: titles are
// removed from here on its word.
func TestSyncNowCutShortFails(t *testing.T) {
	f := setup(t)
	id := "tt893"
	f.items[id] = accItem(id, "movie", "2026-12-10T10:00:00.000Z", `{}`)
	Manual.Store(true)
	defer Manual.Store(false)
	tr := Track{ShowID: id, VideoID: id, Name: "F", Type: "movie"}
	Library(tr, true)
	f.onGet = func() { cur.Store(nil); dropPending() }
	if _, _, err := SyncNow(nil, nil); err == nil {
		t.Error("signed out half way, and it says all is sent")
	}

	cur.Store(&Session{Key: "k"})
	f.fail(1)
	Library(tr, true)
	start := time.Now()
	if _, _, err := SyncNow(nil, nil); !errors.Is(err, ErrSession) {
		t.Errorf("expired half way = %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("waited %v for an expired sign-in", d)
	}
	f.fail(0)
}

// A kill right after a pull, before the timed history save, loses nothing:
// what the pull read is on disk before it is noted as read.
func TestPullSavesHistoryFirst(t *testing.T) {
	f := setup(t)
	runs++
	id := fmt.Sprintf("tt57%d", runs)
	f.items[id] = accItem(id, "movie", "2026-12-16T10:00:00.000Z", `{"timeOffset":600000,"duration":5400000,"lastWatched":"2026-12-16T10:00:00.000Z"}`)
	saved := func(path string) bool {
		b, _ := os.ReadFile(path)
		return strings.Contains(string(b), id)
	}
	hist := filepath.Join(store.StateDir(), "history.json")

	// History that can't be saved isn't noted as read. Loaded first: a
	// first load would move the folder aside.
	store.LoadHistory()
	os.Remove(hist)
	os.MkdirAll(filepath.Join(hist, "x"), 0700)
	if _, err := PullNow(); err == nil {
		t.Error("no error from a history that didn't save")
	}
	if saved(seenFile()) {
		t.Error("noted as read, but not in the saved history")
	}

	os.RemoveAll(hist)
	if _, err := PullNow(); err != nil {
		t.Fatal(err)
	}
	if !saved(hist) || !saved(seenFile()) {
		t.Errorf("after a pull: in history.json %v, noted as read %v", saved(hist), saved(seenFile()))
	}
}

// Ticks made offline on a very long show share one episode list on disk,
// and still go up right after a restart.
func TestQueueOnLongShowStaysSmall(t *testing.T) {
	f := setup(t)
	runs++
	id := fmt.Sprintf("tt58%d", runs)
	vs := make([]stremio.Video, 1200)
	for i := range vs {
		vs[i] = stremio.Video{ID: fmt.Sprintf("%s:%d:%d", id, i/100+1, i%100+1), Season: i/100 + 1, Episode: i%100 + 1,
			Released: "2015-01-01T00:00:00.000Z", Title: "A title", Overview: strings.Repeat("words ", 60)}
	}
	f.mu.Lock()
	f.down = true
	f.mu.Unlock()
	for _, v := range vs[:30] {
		Mark(Track{ShowID: id, VideoID: v.ID, Name: "Long", Type: "series", Videos: vs}, []string{v.ID}, true)
	}
	Flush(2 * time.Second)
	if fi, err := os.Stat(pendingFile()); err != nil || fi.Size() > 200<<10 {
		t.Errorf("30 ticks waiting take %v bytes, %v", fi.Size(), err)
	}

	mu.Lock()
	marks = nil // quit and start again
	mu.Unlock()
	loadPending()
	f.mu.Lock()
	f.down = false
	f.mu.Unlock()
	wake()
	Flush(5 * time.Second)
	var it struct {
		State struct{ Watched string }
	}
	json.Unmarshal(f.items[id], &it)
	ids := episodeIDs(vs)
	w, ok := decodeWatched(it.State.Watched, ids)
	n := 0
	for _, on := range w {
		if on {
			n++
		}
	}
	if !ok || n != 30 || !w[0] || !w[29] {
		t.Errorf("%d of 30 ticks on the account (%v)", n, ok)
	}
}

func (f *fakeAPI) set(change func()) (calls int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
	return len(f.calls)
}

// While the account is down or says to slow down, a long queue isn't sent
// at it title by title, and all of it goes up afterwards.
func TestOutageAsksLittle(t *testing.T) {
	for name, set := range map[string]func(f *fakeAPI, on bool){
		"down": func(f *fakeAPI, on bool) { f.down = on },
		"busy": func(f *fakeAPI, on bool) { f.busy = on },
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			runs++
			before := f.set(func() { set(f, true) })
			for i := range 50 {
				id := fmt.Sprintf("tt59%d%02d", runs, i)
				mu.Lock()
				marks = append(marks, mark{t: Track{ShowID: id, VideoID: id, Name: "Film", Type: "movie"}, on: true, isAll: true})
				mu.Unlock()
			}
			for range 6 { // an hour of it
				wake()
				Flush(time.Second)
				advance(10 * time.Minute)
			}
			if n := f.set(func() { set(f, false) }) - before; n < 6 || n > 30 {
				t.Errorf("%d requests in an hour, want a few each try", n)
			}
			wake()
			Flush(5 * time.Second)
			if f.putCount() != 50 || Waiting() != 0 {
				t.Errorf("%d of 50 sent after it, %d waiting", f.putCount(), Waiting())
			}
		})
	}
}

// One title the account can't answer for doesn't hold back the others.
func TestBrokenTitleHoldsNoOther(t *testing.T) {
	f := setup(t)
	runs++
	id := func(i int) string { return fmt.Sprintf("tt56%d%02d", runs, i) }
	f.set(func() { f.broken = id(0) })
	for i := range 6 {
		Mark(Track{ShowID: id(i), VideoID: id(i), Name: "Film", Type: "movie"}, nil, true)
	}
	for range 8 {
		wake()
		Flush(time.Second)
		advance(10 * time.Minute)
	}
	if f.putCount() != 5 || Waiting() != 1 {
		t.Errorf("%d sent, %d waiting; want 5 and 1", f.putCount(), Waiting())
	}
	mu.Lock()
	marks = nil
	savePending()
	mu.Unlock()
}

// A clock set back doesn't stop pulls until it has caught up.
func TestPullAfterClockSetBack(t *testing.T) {
	f := setup(t)
	pullMu.Lock()
	lastPull = now().Add(24 * time.Hour)
	pullMu.Unlock()
	before := f.set(func() {})
	Pull(false)
	if f.set(func() {}) == before {
		t.Error("no pull")
	}
}

// Quick ticks on one title go up as one read and one write, saved here
// from the first moment, and end the same as one at a time.
func TestQuickTicksGoTogether(t *testing.T) {
	f := setup(t)
	runs++
	id, other := fmt.Sprintf("tt55%d", runs), fmt.Sprintf("tt54%d9", runs)
	old := now().Add(-time.Hour)
	f.items[id] = accItem(id, "series", stamp(old), `{}`)
	tr := Track{ShowID: id, VideoID: id, Name: "Show", Type: "series", Videos: show().Videos}
	ids := episodeIDs(tr.Videos)
	before := f.set(func() {})
	Mark(tr, ids[:1], true)
	Mark(Track{ShowID: other, VideoID: other, Name: "Film", Type: "movie"}, nil, true)
	Mark(tr, ids[1:2], true)
	Mark(tr, ids[:1], false)
	Library(tr, true)

	wake() // as playing something does
	time.Sleep(50 * time.Millisecond)
	if n := f.set(func() {}) - before; n != 0 {
		t.Errorf("%d requests before the ticks were gathered", n)
	}
	mu.Lock()
	marks = nil // killed now, and started again
	gather = time.Time{}
	mu.Unlock()
	loadPending()
	if n := Waiting(); n != 5 {
		t.Fatalf("%d of 5 changes left after a kill", n)
	}
	Flush(2 * time.Second)
	if n := f.set(func() {}) - before; n != 5 { // the film is new: its list is asked too
		t.Errorf("%d requests for two titles, want 5", n)
	}
	var it struct {
		Removed bool
		MTime   string `json:"_mtime"`
		State   struct{ Watched string }
	}
	json.Unmarshal(f.items[id], &it)
	w, _ := decodeWatched(it.State.Watched, ids)
	if w[0] || !w[1] || it.Removed {
		t.Errorf("ticks %v, removed %v; want only the second, in the Library", w, it.Removed)
	}
	if it.MTime != stamp(now()) {
		t.Errorf("stamped %s, want %s", it.MTime, stamp(now()))
	}
	if _, err := os.Stat(pendingFile()); err == nil {
		t.Error("sent changes still saved")
	}
}

// Ticks that keep coming still go up after gatherMax.
func TestGatheringEnds(t *testing.T) {
	f := setup(t)
	tr := show()
	for range 6 {
		Mark(tr, []string{"tt1:1:1"}, true)
		advance(gatherFor - time.Millisecond)
	}
	for end := time.Now().Add(3 * time.Second); f.putCount() == 0 && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	if f.putCount() == 0 {
		t.Error("nothing sent")
	}
}

// A pack's file whose stop never went up doesn't tick the whole pack.
func TestKeptTickIsNotTheWholePack(t *testing.T) {
	f := setup(t)
	Claimed = func(typ, id string) (string, string) { return "https://lib.example", "library" }
	t.Cleanup(func() { Claimed = nil })
	id := "lib:kept"
	f.items[id] = accItem(id, "library", "2026-12-10T10:00:00.000Z", `{"timeOffset":600000,"duration":1440000,"video_id":"`+id+`:1"}`)
	mu.Lock()
	keepTick(&play{t: forAccount(Track{ShowID: id, VideoID: id + ":1", Name: "Pack", Type: "other"}), finished: true})
	mu.Unlock()
	wake()
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["timesWatched"] != 0.0 || st["timeOffset"] != 0.0 {
		t.Errorf("timesWatched %v, timeOffset %v; want 0, 0", st["timesWatched"], st["timeOffset"])
	}
}

// Unticked, then watched again to the end: ticked again, wherever it was
// unticked. Stremio leaves flaggedWatched set.
func TestWatchedAgainAfterUntick(t *testing.T) {
	f := setup(t)
	tr := show()
	ids := episodeIDs(tr.Videos)
	last := tr
	last.VideoID, last.Next = ids[5], "" // nothing after it: the item stays on it
	f.items["tt1"] = accItem("tt1", "series", iso(now().Add(-time.Hour)), `{"flaggedWatched":1,"video_id":"`+ids[5]+`","watched":"`+encodeWatched(make([]bool, 6), ids)+`"}`)
	f.items["tt2"] = accItem("tt2", "movie", iso(now().Add(-time.Hour)), `{"flaggedWatched":1,"timesWatched":0,"video_id":"tt2"}`)
	Progress(last, 100, 1440, false)
	Finished(last, 1440)
	Flush(2 * time.Second)
	if w, _ := decodeWatched(fmt.Sprint(state(f.last(t))["watched"]), ids); len(w) == 0 || !w[5] {
		t.Errorf("episode = %v", w)
	}
	film := Track{ShowID: "tt2", VideoID: "tt2", Name: "Film", Type: "movie"}
	Progress(film, 100, 5400, false)
	Finished(film, 5400)
	Flush(2 * time.Second)
	if st := state(f.last(t)); st["timesWatched"] != 1.0 {
		t.Errorf("film = %v", st)
	}
}

// Stremio ticks what isn't flagged once enough of it was played, so an untick
// has to clear the time played too.
func TestUntickClearsTimePlayed(t *testing.T) {
	f := setup(t)
	st := `{"flaggedWatched":1,"timesWatched":1,"timeWatched":5000000,"duration":5400000,"video_id":"%s"}`
	f.items["tt2"] = accItem("tt2", "movie", iso(now().Add(-time.Hour)), fmt.Sprintf(st, "tt2"))
	Mark(Track{ShowID: "tt2", VideoID: "tt2", Name: "Film", Type: "movie"}, nil, false)
	Flush(2 * time.Second)
	if s := state(f.last(t)); s["timeWatched"] != 0.0 || s["flaggedWatched"] != 0.0 {
		t.Errorf("film = %v", s)
	}
	tr := show()
	f.items["tt1"] = accItem("tt1", "series", iso(now().Add(-time.Hour)), fmt.Sprintf(st, tr.VideoID))
	Mark(tr, []string{tr.VideoID}, false)
	Flush(2 * time.Second)
	if s := state(f.last(t)); s["timeWatched"] != 0.0 || s["flaggedWatched"] != 0.0 {
		t.Errorf("episode = %v", s)
	}
}

// Unticked on another device, then something else unticked here: sync now
// doesn't send the ticks still kept here back up.
func TestSyncNowKeepsUnticks(t *testing.T) {
	f := setup(t)
	tr := show()
	ids := episodeIDs(tr.Videos)
	base := now().Add(-3 * time.Hour)
	setSeen("tt1", base)
	f.items["tt1"] = accItem("tt1", "series", iso(base), `{"watched":"`+encodeWatched([]bool{false, true, false, false, false, false}, ids)+`","video_id":"`+ids[2]+`"}`)
	old := base.Add(-time.Hour).Unix()
	l := store.Local{ID: "tt1", Name: "Show", Type: "series", At: base.Add(time.Hour).Unix(),
		Watched: [][2]int{{1, 1}, {1, 2}}, WatchedAt: []int64{old, old}, Season: 1, Episode: 3}
	if _, _, err := SyncNow([]store.Local{l}, func(store.Local) []stremio.Video { return tr.Videos }); err != nil {
		t.Fatal(err)
	}
	var it map[string]any
	json.Unmarshal(f.items["tt1"], &it)
	if w, _ := decodeWatched(fmt.Sprint(state(it)["watched"]), ids); w[0] || !w[1] {
		t.Errorf("watched = %v", w)
	}
}

// A favourite taken off on another device since the last pull is taken off
// here by sync now, not put back there.
func TestSyncNowKeepsFavouriteOff(t *testing.T) {
	f := setup(t)
	id := fmt.Sprintf("tt71%d", time.Now().UnixNano())
	at := now().Add(-time.Hour)
	item := func(removed bool, at time.Time) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"_id":"%s","name":"F","type":"movie","removed":%v,"temp":false,"_mtime":"%s","state":{}}`, id, removed, iso(at)))
	}
	f.items[id] = item(false, at)
	Pull(true)
	if favsFor(id) != 1 {
		t.Fatal("not pulled")
	}
	titles := slices.DeleteFunc(store.LocalTitles(), func(l store.Local) bool { return l.ID != id })
	f.items[id] = item(true, at.Add(time.Minute))
	SyncNow(titles, nil)
	if favsFor(id) != 0 || f.putCount() != 0 {
		t.Errorf("%d here, %d sent", favsFor(id), f.putCount())
	}
}

// Finished here with auto sync off, then played on another device: a title
// neither had before keeps the tick from here.
func TestSyncNowSendsFirstTicks(t *testing.T) {
	f := setup(t)
	tr := show()
	ids := episodeIDs(tr.Videos)
	Pull(true)
	at := now().Add(time.Minute).Unix()
	f.items["tt1"] = accItem("tt1", "series", iso(now().Add(time.Hour)), `{"video_id":"`+ids[2]+`","timeOffset":600000,"duration":1440000}`)
	SyncNow([]store.Local{{ID: "tt1", Name: "Show", Type: "series", Acc: Current().Tag(), At: at,
		Watched: [][2]int{{1, 1}}, WatchedAt: []int64{at}, Season: 1, Episode: 1, Done: true}},
		func(store.Local) []stremio.Video { return tr.Videos })
	st := state(f.last(t))
	if w, _ := decodeWatched(fmt.Sprint(st["watched"]), ids); len(w) == 0 || !w[0] || st["timeOffset"] != 600000.0 {
		t.Errorf("sent %v", st)
	}
}

// Another device ticks an episode and favourites the show, then this one
// changes it before pulling: its own push doesn't hide what the other did.
func TestPushOnUnreadChangeIsPulled(t *testing.T) {
	for _, restart := range []bool{false, true} {
		f := setup(t)
		id := fmt.Sprintf("tt72%d", time.Now().UnixNano())
		vs := []stremio.Video{{ID: id + ":1:1", Season: 1, Episode: 1}, {ID: id + ":1:2", Season: 1, Episode: 2}}
		tr := Track{ShowID: id, VideoID: vs[1].ID, Name: "Show", Type: "series", Videos: vs}
		f.items[id] = accItem(id, "series", iso(now().Add(-time.Hour)), `{"watched":"`+encodeWatched([]bool{true, false}, episodeIDs(vs))+`","video_id":"`+vs[0].ID+`"}`)
		Mark(tr, []string{vs[1].ID}, true)
		Flush(2 * time.Second)
		if restart {
			store.SaveSynced() // or every title is read again
			seenMu.Lock()
			saveSeen()
			seen = nil
			seenMu.Unlock()
		}
		Pull(true)
		ApplyBits(id, vs)
		if _, _, w := store.GetPositionByEpisode(id, 1, 1); !w || favsFor(id) != 1 {
			t.Errorf("restart %v: ticked %v, %d favourites", restart, w, favsFor(id))
		}
		gets := f.count("datastoreGet")
		Pull(true)
		if f.count("datastoreGet") != gets {
			t.Errorf("restart %v: read again with nothing new", restart)
		}
	}
}

// Favourited here, closed straight after, then taken off on another device.
func TestFavouriteOffAfterRestart(t *testing.T) {
	for _, how := range []string{"new", "had", "uploaded"} {
		f := setup(t)
		id := fmt.Sprintf("tt73%d", time.Now().UnixNano())
		if how == "had" { // the account's copy has a change not read here yet
			f.items[id] = accItem(id, "movie", iso(now().Add(-time.Hour)), `{}`)
		}
		store.ToggleFav(store.Favourite{ID: id, Name: "F", Type: "movie"})
		if how == "uploaded" {
			Upload([]store.Local{{ID: id, Name: "F", Type: "movie", Fav: true}}, nil)
		} else {
			Library(Track{ShowID: id, VideoID: id, Name: "F", Type: "movie"}, true)
			Flush(2 * time.Second)
		}
		seenMu.Lock()
		seen = nil // read from the file again, as at the next launch
		seenMu.Unlock()
		f.items[id] = json.RawMessage(`{"_id":"` + id + `","name":"F","type":"movie","removed":true,"temp":false,"_mtime":"` + iso(now().Add(time.Minute)) + `","state":{}}`)
		Pull(true)
		if favsFor(id) != 0 {
			t.Errorf("%s: still a favourite here", how)
		}
	}
}

// Finished offline and closed before a retry got through: the tick goes up
// after the next launch.
func TestFinishedOfflineOutlivesRestart(t *testing.T) {
	f := setup(t)
	tr := show()
	f.set(func() { f.down = true })
	Progress(tr, 100, 1440, false)
	Finished(tr, 1440)
	Flush(500 * time.Millisecond)
	f.set(func() { f.down = false })
	mu.Lock()
	plays, marks = nil, nil
	mu.Unlock()
	loadPending()
	advance(time.Hour)
	Flush(2 * time.Second)
	ids := episodeIDs(tr.Videos)
	st := state(f.last(t))
	if w, _ := decodeWatched(fmt.Sprint(st["watched"]), ids); len(w) == 0 || !w[1] || st["video_id"] != tr.Next {
		t.Errorf("sent %v", st)
	}
}

// Watched and synced, partly played again here offline, then unticked on
// another device: sync now doesn't tick it again.
func TestSyncNowKeepsUntickAfterReplay(t *testing.T) {
	f := setup(t)
	base := now().Add(-3 * time.Hour)
	setSeen("tt889", base)
	f.items["tt889"] = accItem("tt889", "movie", iso(base), `{"timesWatched":0,"flaggedWatched":0}`)
	l := store.Local{ID: "tt889", Name: "F", Type: "movie", At: base.Add(time.Hour).Unix(), LastWatched: base.Add(time.Hour).Unix(),
		MovieWatched: true, MovieAt: base.Add(-time.Hour).Unix()}
	if _, _, err := SyncNow([]store.Local{l}, nil); err != nil {
		t.Fatal(err)
	}
	var it map[string]any
	json.Unmarshal(f.items["tt889"], &it)
	if n := state(it)["timesWatched"]; n != 0.0 {
		t.Errorf("timesWatched = %v", n)
	}
}
