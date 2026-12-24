package player

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
)

// Picking twice before mpv is up starts one mpv, not two.
func TestRealMpvTwoPicksOneMpv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs pgrep")
	}
	p := realMpv(t)
	file := clip(t, 300)
	arg := "input-ipc-server=" + socketPath()
	t.Cleanup(func() { exec.Command("pkill", "-f", arg).Run() }) // one left over has no socket to quit it by

	var wg sync.WaitGroup
	for e := 1; e <= 2; e++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.play(episodeReq(vid(50, e), file))
		}()
	}
	wg.Wait()
	out, err := exec.Command("pgrep", "-f", arg).Output()
	if err != nil {
		t.Skipf("pgrep: %v", err)
	}
	if n := len(strings.Fields(string(out))); n != 1 {
		t.Fatalf("%d mpvs running", n)
	}
}

// Stopping and picking another at once plays the new one, not into the mpv
// that is closing.
func TestRealMpvPlayRightAfterStop(t *testing.T) {
	p := realMpv(t)
	file := clip(t, 300)
	for range 3 {
		p.play(episodeReq(vid(51, 1), file))
		waitFor(t, "playing", 10*time.Second, func() bool { return p.State().Duration > 0 && !p.State().Loading })
		p.Stop()()
		p.play(episodeReq(vid(51, 2), file))
		waitFor(t, "the new pick", 10*time.Second, func() bool {
			st := p.State()
			return st.VideoID == vid(51, 2) && st.Duration > 0 && !st.Loading
		})
	}
}

// An mpv that's slow to close, as scripts can make it, doesn't lose the pick
// that follows.
func TestRealMpvPlayWhileClosing(t *testing.T) {
	p := realMpv(t)
	slowToClose()
	file := clip(t, 300)
	p.play(episodeReq(vid(53, 1), file))
	waitFor(t, "playing", 10*time.Second, func() bool { return p.State().Duration > 0 && !p.State().Loading })
	p.Stop()()
	p.play(episodeReq(vid(53, 2), file))
	waitFor(t, "the new pick", 10*time.Second, func() bool {
		st := p.State()
		return st.VideoID == vid(53, 2) && st.Duration > 0 && !st.Loading
	})
}

func slowToClose() {
	dir := filepath.Join(os.Getenv("MPV_HOME"), "scripts")
	os.MkdirAll(dir, 0755)
	os.WriteFile(filepath.Join(dir, "slow.lua"), []byte(`mp.register_event("shutdown", function()
	local e = mp.get_time() + 1
	while mp.get_time() < e do end
end)`), 0644)
}

// The same for an mpv another cliuwu left closing.
func TestRealMpvPlayWhileOldOneCloses(t *testing.T) {
	old := realMpv(t)
	slowToClose()
	file := clip(t, 300)
	old.play(episodeReq(vid(54, 1), file))
	waitFor(t, "playing", 10*time.Second, func() bool { return old.State().Duration > 0 && !old.State().Loading })
	old.Quit()
	time.Sleep(200 * time.Millisecond)

	p := New(old.cfg)
	t.Cleanup(p.Quit)
	p.play(episodeReq(vid(54, 2), file))
	waitFor(t, "the new pick", 10*time.Second, func() bool {
		st := p.State()
		return st.VideoID == vid(54, 2) && st.Duration > 0 && !st.Loading
	})
}

// Skipping to the end finishes the file, and closing mpv afterwards doesn't
// put its position back to where you skipped from.
func TestRealMpvSkipToEndThenClose(t *testing.T) {
	p := realMpv(t)
	req := episodeReq(vid(52, 1), clip(t, 200))
	req.Resume = 160
	p.play(req)
	waitFor(t, "position past 160", 10*time.Second, func() bool { return p.State().Pos >= 160 })
	p.command("set_property", "time-pos", 200)
	waitFor(t, "the end", 10*time.Second, func() bool { _, _, w := store.GetPosition(vid(52, 1)); return w })
	time.Sleep(100 * time.Millisecond)
	p.Stop()()
	if pos, dur, _ := store.GetPosition(vid(52, 1)); store.HasResumePoint(pos, dur) {
		t.Fatalf("finished, but left at %v of %v", pos, dur)
	}
}
