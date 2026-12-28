package account

import (
	"testing"
	"time"
)

// A library file finished offline goes up as the last one played there, not as
// a title nothing was played of, and not over what was played since elsewhere.
func TestLibraryFileFinishedOffline(t *testing.T) {
	was := Claimed
	t.Cleanup(func() { Claimed = was })
	Claimed = func(_, id string) (string, string) { return "https://lib.example/", "other" }
	tr := Track{ShowID: "lib:1", VideoID: "lib:1:3", Name: "Pack", Type: "other"}

	finish := func(f *fakeAPI) {
		f.set(func() { f.down = true })
		Progress(tr, 1450, 1500, false)
		Finished(tr, 1500)
		Flush(2 * time.Second) // closing the app
		dropPending()          // and starting it again
		loadPending()
		f.set(func() { f.down = false })
	}
	f := setup(t)
	at := now()
	finish(f)
	advance(time.Hour)
	Flush(2 * time.Second)
	st := state(f.last(t))
	if st["video_id"] != tr.VideoID || st["flaggedWatched"] != 1.0 || st["timeOffset"] != 0.0 {
		t.Errorf("state = %v", st)
	}
	if lw, _ := time.Parse(time.RFC3339, st["lastWatched"].(string)); lw.Sub(at).Abs() > time.Minute {
		t.Errorf("watched at %v, want %v", lw, at)
	}

	f = setup(t)
	finish(f)
	advance(time.Hour)
	f.items["lib:1"] = accItem("lib:1", "other", iso(now()), `{"lastWatched":"`+iso(now())+`","video_id":"lib:1:5","timeOffset":300000,"duration":1500000}`)
	Flush(2 * time.Second)
	if n := f.putCount(); n != 0 {
		t.Errorf("another device's place written over: %v", state(f.last(t)))
	}
}
