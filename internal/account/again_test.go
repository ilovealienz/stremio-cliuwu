package account

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// Deleted while stremio was down, then watched again before the delete got
// through: the delete goes first, or it would take the new progress too.
func TestWatchedAgainWhileDeleteWaits(t *testing.T) {
	f := setup(t)
	tr := show()
	ids := episodeIDs(tr.Videos)
	f.items["tt1"] = accItem("tt1", "series", iso(now().Add(-time.Hour)), `{"watched":"`+encodeWatched([]bool{true, true, false, false, false, false}, ids)+`","video_id":"tt1:1:3","timeOffset":5000,"duration":1500000}`)
	f.set(func() { f.down = true })
	Mark(tr, ids[2:3], true)
	Flush(2 * time.Second)
	Wipe(tr) // behind the tick
	Flush(2 * time.Second)
	f.set(func() { f.down = false })
	advance(5 * time.Second)
	tr.VideoID, tr.Next = ids[3], ""
	Progress(tr, 600, 1500, false)
	Progress(tr, 700, 1500, true)
	Flush(2 * time.Second)
	advance(time.Hour)
	Flush(2 * time.Second)
	st := state(f.last(t))
	w, _ := decodeWatched(fmt.Sprint(st["watched"]), ids)
	if st["timeOffset"] != 700000.0 || st["video_id"] != ids[3] || len(w) > 0 && w[0] || Waiting() != 0 {
		t.Errorf("%v, ticks %v, %d waiting; want the new place and no old ticks", st, w, Waiting())
	}
}

// An untick takes the stop still waiting that would tick the episode again.
func TestUntickTakesTheWaitingStop(t *testing.T) {
	f := setup(t)
	tr := show()
	f.items["tt1"] = accItem("tt1", "series", iso(now().Add(-time.Hour)), `{}`)
	f.set(func() { f.down = true })
	Finished(tr, 1500)
	for i := 0; i < 200 && f.count("datastoreGet") == 0; i++ {
		time.Sleep(5 * time.Millisecond) // sent as while the app is open, not on closing
	}
	for busy.Load() {
		time.Sleep(time.Millisecond)
	}
	f.set(func() { f.down = false })
	Mark(tr, []string{tr.VideoID}, false)
	Flush(2 * time.Second)
	advance(time.Hour)
	Flush(2 * time.Second)
	if w, _ := decodeWatched(fmt.Sprint(state(f.last(t))["watched"]), episodeIDs(tr.Videos)); len(w) > 1 && w[1] {
		t.Error("ticked again")
	}
}

// Clear all takes a stop still waiting to go up too.
func TestClearAllTakesTheWaitingStop(t *testing.T) {
	f := setup(t)
	tr := show()
	f.items["tt1"] = accItem("tt1", "series", iso(now().Add(-time.Hour)), `{}`)
	f.set(func() { f.down = true })
	Progress(tr, 600, 1500, true)
	Flush(2 * time.Second)
	f.set(func() { f.down = false })
	if err := WipeAll(); err != nil {
		t.Fatal(err)
	}
	advance(time.Hour)
	Flush(2 * time.Second)
	if n := f.putCount(); n != 0 {
		t.Errorf("%d writes after it: %v", n, state(f.last(t)))
	}
}

// Deleted while its last push is on the way, which then finds the sign-in
// expired: its tick doesn't go up after the delete.
func TestDeleteDuringAFailingStop(t *testing.T) {
	f := setup(t)
	tr := show()
	f.items["tt1"] = accItem("tt1", "series", iso(now().Add(-time.Hour)), `{}`)
	f.onGet = func() { f.errCode = 1; Wipe(tr) }
	Finished(tr, 1500)
	Flush(2 * time.Second)
	mu.Lock()
	n := 0
	for _, m := range marks {
		if m.op == opMark {
			n++
		}
	}
	mu.Unlock()
	if n != 0 {
		t.Error("the tick waits behind the delete")
	}
}

// Deleted at its very end, before the player closes it: that isn't playing on.
func TestDeleteAtTheEnd(t *testing.T) {
	f := setup(t)
	tr := show()
	f.items["tt1"] = accItem("tt1", "series", iso(now().Add(-time.Hour)), `{}`)
	Progress(tr, 1500, 1500, false)
	Flush(2 * time.Second)
	Wipe(tr)
	advance(time.Hour)
	Flush(2 * time.Second)
	n := f.putCount()
	Finished(tr, 1500)
	advance(time.Hour)
	Flush(2 * time.Second)
	if got := f.putCount(); got != n {
		t.Errorf("back after the delete: %v", state(f.last(t)))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(plays) != 0 || len(marks) != 0 {
		t.Errorf("still waiting: %d plays, %d marks", len(plays), len(marks))
	}
}

// The next file starts while the last one's push is on the way, and that
// push then fails: it goes again.
func TestNextFileDuringAFailingPush(t *testing.T) {
	for _, stopped := range []bool{true, false} {
		f := setup(t)
		tr := show()
		next := Track{ShowID: "tt886", VideoID: "tt886", Name: "Film", Type: "movie"}
		f.items["tt1"] = accItem("tt1", "series", iso(now().Add(-time.Hour)), `{}`)
		f.onGet = func() { f.down = true; Progress(next, 5, 1500, false) }
		if stopped {
			Finished(tr, 1500)
		} else {
			Progress(tr, 600, 1500, false)
		}
		Flush(2 * time.Second)
		f.set(func() { f.down = false })
		for range 3 {
			advance(time.Hour)
			Flush(2 * time.Second)
		}
		var m map[string]any
		f.set(func() { json.Unmarshal(f.items["tt1"], &m) })
		w, _ := decodeWatched(fmt.Sprint(state(m)["watched"]), episodeIDs(tr.Videos))
		if stopped && (len(w) < 2 || !w[1]) {
			t.Error("the tick is lost")
		}
		if at := state(m)["timeOffset"]; !stopped && at != 600000.0 {
			t.Errorf("stopped at %v", at)
		}
	}
}

// The same, but the push gets through: the file isn't sent again.
func TestNextFileDuringAPush(t *testing.T) {
	f := setup(t)
	tr := show()
	f.items["tt1"] = accItem("tt1", "series", iso(now().Add(-time.Hour)), `{}`)
	next := func(ep string, pos float64) {
		n := tr
		n.VideoID, n.Next = ep, ""
		Progress(n, pos, 1500, false)
	}
	f.onGet = func() { next("tt1:1:3", 1490) }
	next("tt1:1:2", 1490)
	Flush(2 * time.Second)
	next("tt1:2:1", 5)
	Flush(2 * time.Second)
	advance(time.Hour)
	Flush(2 * time.Second)
	if n := f.putCount(); n != 3 {
		t.Errorf("%d writes, want one for each file", n)
	}
}

// Unticked while left paused in the credits: closing it there isn't watching
// it again, playing on is.
func TestUntickWhilePaused(t *testing.T) {
	for _, on := range []bool{false, true} {
		f := setup(t)
		tr := show()
		f.items["tt1"] = accItem("tt1", "series", iso(now().Add(-time.Hour)), `{}`)
		ticked := func() bool {
			w, _ := decodeWatched(fmt.Sprint(state(f.last(t))["watched"]), episodeIDs(tr.Videos))
			return len(w) > 1 && w[1]
		}
		Progress(tr, 1450, 1500, false)
		Flush(2 * time.Second)
		if !ticked() {
			t.Fatal("not ticked in the credits")
		}
		Mark(tr, []string{tr.VideoID}, false)
		Flush(2 * time.Second)
		advance(time.Hour)
		Progress(tr, 1450, 1500, false)
		if on {
			Progress(tr, 1451, 1500, false)
			Progress(tr, 1451, 1500, true)
		} else {
			Progress(tr, 1450, 1500, true)
		}
		Flush(2 * time.Second)
		if ticked() != on {
			t.Errorf("played on %v: ticked %v", on, ticked())
		}
		if playing() || Waiting() != 0 {
			t.Errorf("played on %v: still playing %v, %d waiting", on, playing(), Waiting())
		}
	}
}
