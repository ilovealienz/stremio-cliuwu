package account

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
)

// elsewhere has another device watch to pos seconds of video at t.
func (f *fakeAPI) elsewhere(id, typ, video string, pos int, t time.Time) {
	f.set(func() {
		f.items[id] = accItem(id, typ, stamp(t), fmt.Sprintf(`{"video_id":%q,"timeOffset":%d,"duration":1500000,"lastWatched":%q}`, video, pos*1000, stamp(t)))
	})
}

func (f *fakeAPI) place(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var it struct {
		State itemState `json:"state"`
	}
	json.Unmarshal(f.items[id], &it)
	return fmt.Sprint(deref(it.State.VideoID), " ", it.State.TimeOffset/1000)
}

// Left paused here while another device watched on: closing it must not take
// the account back.
func TestStopAfterWatchingElsewhere(t *testing.T) {
	f := setup(t)
	tr := show()
	Progress(tr, 600, 1500, false)
	Flush(time.Second)
	advance(10 * time.Hour)
	Progress(tr, 600, 1500, false) // still paused
	f.elsewhere("tt1", "series", "tt1:2:1", 900, now().Add(-time.Hour))
	n := f.putCount()
	Progress(tr, 600, 1500, true)
	Flush(time.Second)
	if got := f.place("tt1"); got != "tt1:2:1 900" || f.putCount() != n {
		t.Fatalf("the account is at %s after %d pushes", got, f.putCount()-n)
	}
}

// Playing on after that is the newest place again.
func TestPlayOnAfterWatchingElsewhere(t *testing.T) {
	f := setup(t)
	tr := show()
	Progress(tr, 600, 1500, false)
	Flush(time.Second)
	advance(10 * time.Hour)
	f.elsewhere("tt1", "series", "tt1:2:1", 900, now().Add(-time.Hour))
	Progress(tr, 601, 1500, false)
	Progress(tr, 602, 1500, true)
	Flush(time.Second)
	if got := f.place("tt1"); got != "tt1:1:2 602" {
		t.Fatalf("the account is at %s", got)
	}
}

// A stop that couldn't go up at once is older than what another device did
// before its retry. A finished episode is still ticked.
func TestLateStopAfterWatchingElsewhere(t *testing.T) {
	for _, pos := range []float64{600, 1450} {
		f := setup(t)
		tr := show()
		// Not with Flush, which would leave the tick as a mark.
		send := func(done func() bool) {
			t.Helper()
			wake()
			for end := time.Now().Add(5 * time.Second); !done() || busy.Load(); time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("stopped at %v: not sent", pos)
				}
			}
		}
		f.fail(2)
		Progress(tr, pos, 1500, true)
		send(func() bool { return f.count("datastoreGet") == 1 })
		f.fail(0)
		advance(20 * time.Second)
		f.elsewhere("tt1", "series", "tt1:2:1", 900, now())
		advance(time.Minute)
		send(func() bool { return f.count("datastoreGet") == 2 })
		if got := f.place("tt1"); got != "tt1:2:1 900" {
			t.Errorf("stopped at %v: the account is at %s", pos, got)
		}
		if got := len(onAccount(t, f, f.items, tr)); (got == 1) != store.IsWatchedAt(pos, 1500) {
			t.Errorf("stopped at %v: %d ticks", pos, got)
		}
	}
}

// Our own last push is never another device's, however late it was stamped,
// and neither is a time still to come.
func TestOwnPushIsNotElsewhere(t *testing.T) {
	f := setup(t)
	tr := show()
	tr.Next = ""
	Progress(tr, 1450, 1500, false)
	advance(time.Second)
	Flush(time.Second)
	tr.Next = "tt1:1:3"
	Progress(tr, 1450, 1500, true)
	Flush(time.Second)
	if got := f.place("tt1"); got != "tt1:1:3 0.001" {
		t.Errorf("stopped in the credits: the account is at %s", got)
	}

	f = setup(t)
	f.elsewhere("tt1", "series", "tt1:2:1", 900, now().Add(time.Hour))
	Progress(tr, 600, 1500, true)
	Flush(time.Second)
	if got := f.place("tt1"); got != "tt1:1:2 600" {
		t.Errorf("a clock ahead elsewhere: the account is at %s", got)
	}
}

// Ticked by hand while left paused part way, or while its stop waits: the
// place doesn't come back. Played on, it's the newest again.
func TestTickEndsThePlace(t *testing.T) {
	film := Track{ShowID: "tt2", VideoID: "tt2", Name: "Film", Type: "movie"}
	for _, c := range []struct {
		how   string
		t     Track
		ids   []string
		place string
	}{
		{"paused", show(), []string{"tt1:1:2"}, "tt1:1:3 0.001"},
		{"paused", show(), []string{"tt1:1:1"}, "tt1:1:2 1000"}, // another episode
		{"paused", film, nil, "tt2 0"},
		{"played on", show(), []string{"tt1:1:2"}, "tt1:1:2 1001"},
		{"played on", film, nil, "tt2 1001"},
		{"waiting", show(), []string{"tt1:1:2"}, "tt1:1:3 0.001"},
		{"waiting", show(), []string{"tt1:1:1"}, "tt1:1:2 1000"},
		{"waiting", film, nil, "tt2 0"},
	} {
		f := setup(t)
		Progress(c.t, 900, 1500, false)
		Flush(2 * time.Second)
		advance(time.Hour)
		Progress(c.t, 1000, 1500, false)
		if c.how == "waiting" {
			f.fail(1000)
			Progress(c.t, 1000, 1500, true)
			wake()
			for end := time.Now().Add(5 * time.Second); f.count("datastoreGet") < 2 || busy.Load(); time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the stop wasn't tried")
				}
			}
			f.fail(0)
		}
		Mark(c.t, c.ids, true)
		Flush(2 * time.Second)
		advance(time.Hour)
		switch c.how {
		case "paused":
			Progress(c.t, 1000, 1500, true)
		case "played on":
			Progress(c.t, 1001, 1500, true)
		}
		Flush(2 * time.Second)
		if got := f.place(c.t.ShowID); got != c.place {
			t.Errorf("%s, ticked %v: the account is at %s, want %s", c.how, c.ids, got, c.place)
		}
		if c.t.Type == "movie" && state(f.last(t))["timesWatched"] != 1.0 {
			t.Errorf("%s: watched %v times", c.how, state(f.last(t))["timesWatched"])
		}
		if playing() || Waiting() != 0 {
			t.Errorf("%s, ticked %v: playing %v, %d waiting", c.how, c.ids, playing(), Waiting())
		}
	}
}

// One finished keeps its stop when ticked with its season: it says when it was
// watched.
func TestTickKeepsAFinishedStop(t *testing.T) {
	f := setup(t)
	tr := show()
	Progress(tr, 1000, 1500, false)
	Flush(2 * time.Second)
	advance(time.Hour)
	at := now()
	Progress(tr, 1450, 1500, false)
	Mark(tr, []string{"tt1:1:1", "tt1:1:2"}, true)
	Progress(tr, 1450, 1500, true)
	Flush(2 * time.Second)
	if got := state(f.last(t))["lastWatched"]; got != stamp(at) {
		t.Errorf("last watched %v, want %v", got, stamp(at))
	}
}
