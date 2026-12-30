package account

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// reopen is the app closing and starting again.
func reopen() {
	Flush(100 * time.Millisecond)
	mu.Lock()
	marks, plays = nil, nil
	mu.Unlock()
	loadPending()
}

func at(tr Track, video string) Track {
	tr.VideoID = video
	return tr
}

// Two episodes watched and a third left part way offline: the ticks, stamped
// when they go up, don't leave the place behind.
func TestPlaceLeftOffline(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for _, old := range []bool{false, true} { // on the account already
			f := setup(t)
			if old {
				f.items["tt1"] = accItem("tt1", "series", iso(now().Add(-48*time.Hour)), `{"video_id":"tt1:1:1","timeOffset":1,"lastWatched":"`+iso(now().Add(-48*time.Hour))+`"}`)
			}
			f.set(func() { f.raw, f.code = "down", 503 })
			tr := show()
			for _, v := range []string{"tt1:1:1", "tt1:1:2"} {
				Finished(at(tr, v), 1500)
				Flush(100 * time.Millisecond)
				advance(time.Hour)
			}
			Progress(at(tr, "tt1:1:3"), 484, 1500, true)
			left := now()
			Flush(100 * time.Millisecond)
			if restart {
				reopen()
			}
			advance(24 * time.Hour)
			f.set(func() { f.raw, f.code = "", 0 })
			Flush(2 * time.Second)
			s := f.state("tt1")
			if deref(s.VideoID) != "tt1:1:3" || s.TimeOffset != 484000 || deref(s.LastWatched) != stamp(left) {
				t.Errorf("restart %v, there %v: %s at %v, %s", restart, old, deref(s.VideoID), s.TimeOffset, deref(s.LastWatched))
			}
			if w := ticksOf(s, tr.Videos); !w[0] || !w[1] || w[2] {
				t.Errorf("ticks %v", w)
			}
			if Waiting() != 0 {
				t.Error("still waiting")
			}
		}
	}
}

// A film finished, then started again, both offline.
func TestFilmAgainOffline(t *testing.T) {
	f := setup(t)
	film := Track{ShowID: "tt5", VideoID: "tt5", Name: "F", Type: "movie"}
	f.set(func() { f.raw, f.code = "down", 503 })
	Mark(film, nil, true)
	advance(time.Hour)
	Progress(film, 700, 5400, true)
	reopen()
	advance(time.Hour)
	f.set(func() { f.raw, f.code = "", 0 })
	Flush(2 * time.Second)
	if s := f.state("tt5"); s.TimesWatched != 1 || s.TimeOffset != 700000 {
		t.Errorf("%v times, at %v", s.TimesWatched, s.TimeOffset)
	}
}

// Only the last place of a title waits, and an expired sign-in keeps it too.
func TestPlaceWithExpiredSignIn(t *testing.T) {
	f := setup(t)
	expired.Store(true)
	t.Cleanup(func() { expired.Store(false) })
	Progress(at(show(), "tt1:1:1"), 300, 1500, true)
	advance(time.Minute)
	Progress(at(show(), "tt1:1:2"), 400, 1500, true)
	if Waiting() != 1 {
		t.Fatalf("%d waiting", Waiting())
	}
	expired.Store(false)
	advance(time.Hour)
	Flush(2 * time.Second)
	if s := f.state("tt1"); deref(s.VideoID) != "tt1:1:2" || s.TimeOffset != 400000 {
		t.Errorf("%s at %v", deref(s.VideoID), s.TimeOffset)
	}
}

// A place that waited gives way to what another device did since: played on,
// ticked that episode or deleted the title.
func TestWaitingPlaceGivesWay(t *testing.T) {
	tr := show()
	field := encodeWatched([]bool{true, false, false, false, false, false}, episodeIDs(tr.Videos))
	for _, c := range []struct {
		name, state string
		off         float64
	}{
		{"played on", `"video_id":"tt1:1:4","timeOffset":900000,"lastWatched":"since"`, 900000},
		{"ticked", `"video_id":"tt1:1:2","timeOffset":1,"watched":"` + field + `","lastWatched":"before"`, 1},
		{"deleted", `"video_id":"tt1:1:1","timeOffset":0,"lastWatched":"before"`, 0},
		{"another ticked", `"video_id":"tt1:1:1","timeOffset":0,"watched":"` + encodeWatched([]bool{false, true, false, false, false, false}, episodeIDs(tr.Videos)) + `","lastWatched":"before"`, 600000},
	} {
		f := setup(t)
		f.set(func() { f.raw, f.code = "down", 503 })
		Progress(at(tr, "tt1:1:1"), 600, 1500, true)
		Flush(100 * time.Millisecond)
		before := iso(now().Add(-time.Hour))
		advance(2 * time.Hour)
		since := iso(now())
		advance(time.Hour)
		s := strings.NewReplacer("since", since, "before", before).Replace(c.state)
		f.set(func() { f.raw, f.code = "", 0; f.items["tt1"] = accItem("tt1", "series", since, "{"+s+"}") })
		Flush(2 * time.Second)
		if got := f.state("tt1").TimeOffset; got != c.off {
			t.Errorf("%s: at %v, want %v", c.name, got, c.off)
		}
	}
}

// A tick that waited leaves the place of what was played since elsewhere.
func TestWaitingTickLeavesNewerPlace(t *testing.T) {
	tr := show()
	film := Track{ShowID: "tt5", VideoID: "tt5", Name: "F", Type: "movie"}
	for _, since := range []bool{true, false} {
		f := setup(t)
		f.set(func() { f.raw, f.code = "down", 503 })
		played := now().Add(-time.Hour)
		Mark(at(tr, "tt1:1:1"), []string{"tt1:1:1"}, true)
		Mark(film, nil, true)
		Flush(100 * time.Millisecond)
		if since {
			played = now().Add(time.Hour)
		}
		advance(3 * time.Hour)
		f.set(func() {
			f.raw, f.code = "", 0
			f.items["tt1"] = accItem("tt1", "series", iso(played), `{"video_id":"tt1:1:1","timeOffset":600000,"lastWatched":"`+iso(played)+`"}`)
			f.items["tt5"] = accItem("tt5", "movie", iso(played), `{"video_id":"tt5","timeOffset":700000,"lastWatched":"`+iso(played)+`"}`)
		})
		Flush(2 * time.Second)
		s, m := f.state("tt1"), f.state("tt5")
		if (s.TimeOffset == 600000) != since || (m.TimeOffset == 700000) != since {
			t.Errorf("played since %v: show at %v, film at %v", since, s.TimeOffset, m.TimeOffset)
		}
		if !ticksOf(s, tr.Videos)[0] || m.TimesWatched != 1 {
			t.Errorf("played since %v: ticks lost", since)
		}
	}
}

// Left part way with an expired sign-in, then watched to the end: the place
// that waits doesn't stand for the tick.
func TestFinishedAfterPlaceWithExpiredSignIn(t *testing.T) {
	for _, film := range []bool{false, true} {
		f := setup(t)
		t.Cleanup(func() { expired.Store(false) })
		tr := show()
		if film {
			tr = Track{ShowID: "tt5", VideoID: "tt5", Name: "F", Type: "movie"}
		}
		expired.Store(true)
		Progress(tr, 484, 1500, true)
		advance(time.Hour)
		Finished(tr, 1500)
		Progress(tr, 1500, 1500, true) // mpv closed
		expired.Store(false)
		Flush(2 * time.Second)
		s := f.state(tr.ShowID)
		ticked := s.TimesWatched == 1
		if !film {
			ticked = ticksOf(s, tr.Videos)[slices.Index(episodeIDs(tr.Videos), tr.VideoID)]
		}
		if !ticked || s.TimeOffset > 1 {
			t.Errorf("film %v: ticked %v, left at %v", film, ticked, s.TimeOffset)
		}
	}
}

// Stremio down for every device: a stop here goes up long after one made later
// on another, or in the next session here. It is dated when it was watched, so
// the later one still wins.
func TestLateStopIsDatedWhenWatched(t *testing.T) {
	f := setup(t)
	send := func(gets int) {
		t.Helper()
		wake()
		for end := time.Now().Add(5 * time.Second); f.count("datastoreGet") < gets || busy.Load(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("not tried %d times", gets)
			}
		}
	}
	tr := show()
	f.fail(1000)
	watched := now()
	Progress(tr, 600, 1500, true)
	send(1)
	advance(20 * time.Second)
	Progress(at(tr, "tt1:1:3"), 900, 1500, true) // again at 50 s
	send(2)
	f.fail(0)
	advance(15 * time.Second)
	send(3)
	if got := f.place("tt1"); got != "tt1:1:2 600" {
		t.Fatalf("the account is at %s", got)
	}
	if got := state(f.last(t))["lastWatched"]; got != stamp(watched) {
		t.Errorf("dated %v, want %s", got, stamp(watched))
	}
	Flush(time.Millisecond) // closed before the second goes
	reopen()
	advance(time.Hour)
	Flush(2 * time.Second)
	if got := f.place("tt1"); got != "tt1:1:3 900" {
		t.Errorf("the account is at %s", got)
	}
}

// Never dated back from what is there, unless that is still to come.
func TestWatchedAt(t *testing.T) {
	t0 := time.Date(2026, 12, 30, 20, 0, 0, 0, time.UTC)
	min := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }
	for _, c := range []struct{ there, moved, want time.Time }{
		{min(0), min(5), min(5)},
		{min(7), min(5), min(7)},
		{min(60), min(5), min(10)},
		{min(0), min(11), min(10)}, // the clock was set back
		{min(0), time.Time{}, min(10)},
	} {
		it := &item{st: itemState{LastWatched: str(stamp(c.there))}}
		if got := it.watchedAt(play{moved: c.moved}, min(10)); !got.Equal(c.want) {
			t.Errorf("there %v, moved %v: %v, want %v", c.there, c.moved, got, c.want)
		}
	}
}
