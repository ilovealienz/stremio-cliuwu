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
