package player

import (
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
)

// mpv stays open after a file. What you change meanwhile isn't undone by
// closing it.
func TestRealMpvUntickAfterTheEndThenClose(t *testing.T) {
	p := realMpv(t)
	req := episodeReq(vid(56, 1), clip(t, 200))
	req.Resume = 160
	p.play(req)
	waitFor(t, "position past 160", 10*time.Second, func() bool { return p.State().Pos >= 160 })
	p.command("set_property", "time-pos", 200)
	waitFor(t, "the end", 10*time.Second, func() bool { _, _, w := store.GetPosition(vid(56, 1)); return w })
	store.SetWatchedByEpisode(req.Entry, false)
	p.Stop()()
	if pos, _, w := store.GetPosition(vid(56, 1)); w || pos != 0 {
		t.Fatalf("closing mpv put it back: watched %v at %v", w, pos)
	}
}

// Unticked while paused in the credits: it stays so, until it plays on.
func TestRealMpvUntickWhilePaused(t *testing.T) {
	p := realMpv(t)
	req := episodeReq(vid(59, 1), clip(t, 1000))
	req.Resume = 950
	p.play(req)
	waitFor(t, "the tick", 10*time.Second, func() bool { _, _, w := store.GetPosition(vid(59, 1)); return w })
	p.command("set_property", "pause", true)
	time.Sleep(2500 * time.Millisecond) // the last position is in
	store.SetWatchedByEpisode(req.Entry, false)
	time.Sleep(2500 * time.Millisecond)
	if pos, _, w := store.GetPosition(vid(59, 1)); w || pos != 0 {
		t.Fatalf("ticked again while paused: watched %v at %v", w, pos)
	}
	p.command("set_property", "pause", false)
	waitFor(t, "the tick again", 5*time.Second, func() bool { _, _, w := store.GetPosition(vid(59, 1)); return w })
}

// Another file opened in the mpv window by hand isn't the episode.
func TestRealMpvOwnFileIsNotTheEpisode(t *testing.T) {
	p := realMpv(t)
	req, own, short := episodeReq(vid(57, 1), clip(t, 1000)), clip(t, 200), clip(t, 60)
	req.Resume, req.Retry = 100, true
	p.cfg.RetryLoads = true
	p.play(req)
	waitFor(t, "position past 100", 10*time.Second, func() bool { return p.State().Pos >= 101 })
	p.command("loadfile", own, "replace")
	waitFor(t, "the other file", 10*time.Second, func() bool { d := p.State().Duration; return d > 0 && d < 300 })
	p.command("set_property", "time-pos", 200)
	time.Sleep(1500 * time.Millisecond)
	p.command("loadfile", short, "replace")
	time.Sleep(1500 * time.Millisecond)
	if st := p.State(); st.ErrorClip || st.Duration > 100 {
		t.Errorf("a short one was taken for a failed stream: %+v", st)
	}
	p.Stop()()
	if pos, dur, w := store.GetPosition(vid(57, 1)); w || dur < 900 || pos < 100 || pos > 110 {
		t.Fatalf("saved as the episode: %v of %v, watched %v", pos, dur, w)
	}
}

// Starting the same file over in mpv is saved as usual.
func TestRealMpvStartedOverIsSaved(t *testing.T) {
	p := realMpv(t)
	req := episodeReq(vid(58, 1), clip(t, 1000))
	req.Resume = 100
	p.play(req)
	waitFor(t, "position past 100", 10*time.Second, func() bool { return p.State().Pos >= 101 })
	p.command("loadfile", req.URL, "replace")
	waitFor(t, "a low position", 10*time.Second, func() bool { return p.State().Pos < 50 })
	p.command("set_property", "time-pos", 300)
	waitFor(t, "position past 300", 10*time.Second, func() bool { return p.State().Pos >= 300 })
	p.Stop()()
	if pos, _, _ := store.GetPosition(vid(58, 1)); pos < 300 {
		t.Fatalf("left at %v", pos)
	}
}
