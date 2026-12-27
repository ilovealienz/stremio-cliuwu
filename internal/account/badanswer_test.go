package account

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Half the library goes missing from the account's answers. Sync now must not
// write new, empty items over the other half.
func TestHalfALibraryIsLeftAlone(t *testing.T) {
	f := setup(t)
	store.Open("", Current().Tag())
	var gone []string
	was := map[string]string{}
	for i := range 6 {
		id := fmt.Sprintf("tt81%d%d", time.Now().UnixNano(), i)
		f.items[id] = accItem(id, "movie", iso(now().Add(-time.Hour)), `{"timesWatched":1,"video_id":"`+id+`","later":7}`)
		was[id] = string(f.items[id])
		if i%2 == 0 {
			gone = append(gone, id)
		}
	}
	mine := func() (out []store.Local) {
		for _, l := range store.LocalTitles() {
			if was[l.ID] != "" {
				out = append(out, l)
			}
		}
		return out
	}
	if _, _, err := SyncNow(nil, nil); err != nil || len(mine()) != 6 {
		t.Fatal(len(mine()), err)
	}
	f.set(func() { f.lists, f.reads = gone, gone })
	for range 2 {
		if _, _, err := SyncNow(mine(), nil); err == nil {
			t.Error("sync now said all went well")
		}
	}
	Mark(Track{ShowID: gone[0], VideoID: gone[0], Name: "F", Type: "movie"}, nil, true)
	Flush(2 * time.Second)
	f.set(func() { f.lists, f.reads = nil, nil })
	for id, s := range was {
		if string(f.items[id]) != s {
			t.Errorf("rewritten\n was %s\n now %s", s, f.items[id])
		}
	}
	if Waiting() != 1 {
		t.Errorf("%d waiting, want the mark", Waiting())
	}
	if _, _, err := SyncNow(mine(), nil); err != nil || Waiting() != 0 {
		t.Errorf("a good answer after: %v, %d waiting", err, Waiting())
	}
}

// A title never synced here is new to the account only if its list agrees.
func TestNewItemNeedsTheListToo(t *testing.T) {
	f := setup(t)
	id := fmt.Sprintf("tt82%d", time.Now().UnixNano())
	f.items[id] = accItem(id, "movie", iso(now().Add(-time.Hour)), `{"later":7}`)
	was := string(f.items[id])
	tr := Track{ShowID: id, VideoID: id, Name: "F", Type: "movie"}
	try := func(reads ...string) {
		f.set(func() { f.reads = reads })
		mu.Lock()
		for i := range marks {
			marks[i].at = time.Time{}
		}
		mu.Unlock()
		Flush(2 * time.Second)
	}
	Mark(tr, nil, true)
	try(id)
	if string(f.items[id]) != was {
		t.Errorf("replaced by %s", f.items[id])
	}
	try()
	if s := string(f.items[id]); !strings.Contains(s, `"later":7`) || !strings.Contains(s, `"timesWatched":1`) {
		t.Errorf("after a good answer: %s", s)
	}
	Library(tr, false) // nor is a removal dropped as done
	try(id)
	try()
	if s := string(f.items[id]); !strings.Contains(s, `"removed":true`) {
		t.Errorf("removal lost: %s", s)
	}
}

func TestWipeAllNeedsEveryTitle(t *testing.T) {
	f := setup(t)
	id := fmt.Sprintf("tt83%d", time.Now().UnixNano())
	f.items[id] = accItem(id, "movie", iso(now().Add(-time.Hour)), `{"timesWatched":1}`)
	f.reads = []string{id}
	if WipeAll() == nil {
		t.Error("said it cleared a title the account didn't answer with")
	}
	f.reads = nil
	Pull(true)
	f.noMeta = true
	if WipeAll() == nil {
		t.Error("said it cleared an account that answered with an empty list")
	}
}

// Answers that say nothing about the change leave it waiting.
func TestAnswerWithoutAResult(t *testing.T) {
	f := setup(t)
	for i, raw := range []string{`{}`, `{"result":null}`, `{"result":{}}`, `{"result":{"success":false}}`, `{"result":[]}`, `{"result":"ok"}`} {
		id := fmt.Sprintf("tt84%d%d", time.Now().UnixNano(), i)
		f.items[id] = accItem(id, "movie", iso(now().Add(-time.Hour)), `{"later":7}`)
		f.onGet = func() { f.raw = raw } // the write gets it
		Mark(Track{ShowID: id, VideoID: id, Name: "F", Type: "movie"}, nil, true)
		Flush(2 * time.Second)
		if Waiting() != 1 || known(id) {
			t.Errorf("%s: %d waiting, taken as saved %v", raw, Waiting(), known(id))
		}
		if _, err := metaRows("k"); err == nil && raw != `{"result":[]}` {
			t.Errorf("%s read as an empty library", raw)
		}
		if _, err := getItem("k", id); err == nil && raw != `{"result":[]}` {
			t.Errorf("%s read as no such title", raw)
		}
		f.set(func() { f.raw = "" })
		mu.Lock()
		marks = nil
		mu.Unlock()
	}
}

// A title answered with parts missing is neither written back nor taken as read.
func TestHalfATitleIsLeftAlone(t *testing.T) {
	f := setup(t)
	id := fmt.Sprintf("tt85%d", time.Now().UnixNano())
	mt := iso(now().Add(-time.Hour))
	whole := accItem(id, "movie", mt, `{"timesWatched":1,"video_id":"`+id+`"}`)
	for _, half := range []string{
		`{"_id":"` + id + `","name":"N","type":"movie","removed":false,"temp":false,"_mtime":"` + mt + `"}`,
		`{"_id":"` + id + `","name":"N","type":"movie","removed":false,"temp":false,"_mtime":"` + mt + `","state":null}`,
		`{"name":"N","type":"movie","removed":false,"temp":false,"_mtime":"` + mt + `","state":{}}`,
		`null`,
		`{"_id":"` + id + `","name":"N","type":"movie","removed":false,"temp":false,"state":{"timesWatched":1}}`,
	} {
		f.set(func() { f.items[id] = whole })
		f.set(func() { f.swap = json.RawMessage(half) })
		Pull(true)
		if known(id) {
			t.Errorf("%s taken as read", half)
		}
		Mark(Track{ShowID: id, VideoID: id, Name: "F", Type: "movie"}, nil, true)
		Flush(2 * time.Second)
		if strings.Contains(half, `"timesWatched"`) { // only its time is missing: safe to add to
			gets := f.count("datastoreGet")
			if Pull(true); f.count("datastoreGet") == gets {
				t.Error("written without its time, and never read")
			}
		} else if string(f.items[id]) != string(whole) || Waiting() != 1 {
			t.Errorf("%s written over it: %s", half, f.items[id])
		}
		f.set(func() { f.swap = nil })
		mu.Lock()
		marks = nil
		mu.Unlock()
	}
}

// Trouble at stremio's end can come with an error message in it. It is not
// stremio turning a change down, which gives up.
func TestServerTroubleKeepsChanges(t *testing.T) {
	for _, code := range []int{429, 500, 503} {
		f := setup(t)
		f.raw, f.code = `{"error":{"code":0,"message":"Database error"}}`, code
		id := fmt.Sprintf("tt86%d", time.Now().UnixNano())
		Library(Track{ShowID: id, VideoID: id, Name: "F", Type: "movie"}, true)
		for range 8 {
			Flush(2 * time.Second)
			advance(11 * time.Minute)
		}
		if Waiting() != 1 {
			t.Errorf("%d: dropped", code)
		}
		mu.Lock()
		marks = nil
		mu.Unlock()
	}
}

// An old copy, from before a tick sent just now, would lose that tick. One the
// list agrees on is really there, from a device whose clock is behind.
func TestOldCopyIsNotBuiltOn(t *testing.T) {
	f := setup(t)
	id := fmt.Sprintf("tt87%d", time.Now().UnixNano())
	vs := []stremio.Video{{ID: id + ":1:1", Season: 1, Episode: 1}, {ID: id + ":1:2", Season: 1, Episode: 2}}
	tr := Track{ShowID: id, VideoID: id, Name: "Show", Type: "series", Videos: vs}
	first := accItem(id, "series", iso(now().Add(-time.Hour)), `{}`)
	ticks := func() []bool {
		w, _ := decodeWatched(fmt.Sprint(state(f.last(t))["watched"]), episodeIDs(vs))
		return w
	}
	f.items[id] = first
	Mark(tr, []string{vs[0].ID}, true)
	Flush(2 * time.Second)
	f.set(func() { f.swap = first })
	Mark(tr, []string{vs[1].ID}, true)
	Flush(2 * time.Second)
	if f.putCount() != 1 || Waiting() != 1 {
		t.Errorf("%d writes, %d waiting", f.putCount(), Waiting())
	}
	f.set(func() { // the list leaves it out as well
		f.items["tt8700001"] = accItem("tt8700001", "movie", iso(now()), `{}`)
		f.lists = []string{id}
	})
	advance(time.Minute)
	Flush(2 * time.Second)
	if f.putCount() != 1 || Waiting() != 1 {
		t.Errorf("left out of the list: %d writes, %d waiting", f.putCount(), Waiting())
	}
	f.set(func() { f.swap, f.lists = nil, nil })
	advance(5 * time.Minute)
	Flush(2 * time.Second)
	if w := ticks(); len(w) != 2 || !w[0] || !w[1] {
		t.Errorf("ticks %v", w)
	}
	f.set(func() { f.items[id] = first })
	Mark(tr, []string{vs[1].ID}, true)
	Flush(2 * time.Second)
	if Waiting() != 0 {
		t.Error("a slower clock's change holds ours back")
	}
}

// Sync now neither takes an old copy as read nor writes it back.
func TestOldCopyInSyncNow(t *testing.T) {
	f := setup(t)
	store.Open("", Current().Tag())
	id := fmt.Sprintf("tt88%d", time.Now().UnixNano())
	f.items[id] = accItem(id, "movie", iso(now().Add(-time.Hour)), `{"timesWatched":1,"later":"new"}`)
	was := string(f.items[id])
	f.swap = accItem(id, "movie", iso(now().Add(-2*time.Hour)), `{"later":"old"}`)
	mine := []store.Local{{ID: id, Name: "F", Type: "movie", MovieWatched: true, Fav: true, At: now().Unix(), LastWatched: now().Unix()}}
	if _, _, err := SyncNow(mine, nil); err == nil {
		t.Error("said all went well")
	}
	if string(f.items[id]) != was || known(id) {
		t.Errorf("taken as read %v, account has %s", known(id), f.items[id])
	}
	f.set(func() { f.swap = nil })
	if _, _, err := SyncNow(mine, nil); err != nil || !strings.Contains(string(f.items[id]), `"later":"new"`) || !known(id) {
		t.Errorf("a good answer after: %v, %s", err, f.items[id])
	}
	was = string(f.items[id])
	f.set(func() { // now with a list that leaves it out
		f.swap = accItem(id, "movie", iso(now().Add(-2*time.Hour)), `{"later":"old"}`)
		f.items["tt8800001"] = accItem("tt8800001", "movie", iso(now()), `{}`)
		f.lists = []string{id}
	})
	advance(time.Minute)
	mine[0].At, mine[0].LastWatched = now().Unix(), now().Unix()
	SyncNow(mine, nil)
	if string(f.items[id]) != was {
		t.Errorf("left out of the list, account has %s", f.items[id])
	}
}

// The same once history here was cleared, or addons came or went: what is read
// again is still known to be on the account.
func TestReadAgainIsStillKnown(t *testing.T) {
	f := alone(t)
	id := "tt8300001"
	for _, x := range []string{id, "tt8300002"} {
		f.items[x] = accItem(x, "movie", iso(now().Add(-time.Hour)), `{"timesWatched":3,"video_id":"`+x+`","later":7}`)
	}
	if _, _, err := SyncNow(nil, nil); err != nil {
		t.Fatal(err)
	}
	store.ClearAllHistory()
	store.AddHistory(store.HistoryEntry{ID: id, VideoID: id, Name: "F", Type: "movie", Source: "movie"}, 100)
	store.UpdatePosition(id, 1000, 6000)
	f.set(func() { f.lists, f.reads = []string{id}, []string{id} })
	SyncNow(store.LocalTitles(), nil)
	if n := f.putCount(); n != 0 {
		t.Errorf("%d writes, account has %s", n, f.items[id])
	}
	seenMu.Lock()
	passed[id] = true
	seenMu.Unlock()
	AddonsChanged()
	if !known(id) {
		t.Error("forgotten when addons changed")
	}
}

// A null for a title the account doesn't have is the same as leaving it out.
func TestNullForANewTitle(t *testing.T) {
	f := setup(t)
	id := fmt.Sprintf("tt87%d", time.Now().UnixNano())
	f.nulls = true
	Mark(Track{ShowID: id, VideoID: id, Name: "F", Type: "movie"}, nil, true)
	Flush(2 * time.Second)
	if f.putCount() != 1 || Waiting() != 0 {
		t.Errorf("%d writes, %d waiting", f.putCount(), Waiting())
	}
}

// A title only read so far, as no change to it has gone up yet, is known to be
// there: left out of the next answers, it isn't written over.
func TestReadBeforeAFailedWriteIsKnown(t *testing.T) {
	f := setup(t)
	id := fmt.Sprintf("tt85%d", time.Now().UnixNano())
	f.items[id] = accItem(id, "movie", iso(now().Add(-time.Hour)), `{"later":7}`)
	f.items["tt8500001"] = accItem("tt8500001", "movie", iso(now()), `{}`)
	was := string(f.items[id])
	f.set(func() { f.noPut = true })
	Mark(Track{ShowID: id, VideoID: id, Name: "F", Type: "movie"}, nil, true)
	Flush(2 * time.Second)
	f.set(func() { f.noPut, f.lists, f.reads = false, []string{id}, []string{id} })
	advance(time.Minute)
	Flush(2 * time.Second)
	mine := []store.Local{{ID: id, Name: "F", Type: "movie", MovieWatched: true, At: now().Unix(), LastWatched: now().Unix()}}
	SyncNow(mine, nil)
	if string(f.items[id]) != was || Waiting() != 1 {
		t.Errorf("%d waiting, account has %s", Waiting(), f.items[id])
	}
}
