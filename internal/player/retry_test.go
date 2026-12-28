package player

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/store"
)

// watch collects the player's errors and notices. retried is set once the
// player says it's trying again.
func watch(p *Player) (got func() (errs, notes []string), retried *atomic.Bool) {
	cfg := p.cfg
	cfg.RetryLoads = true
	p.SetConfig(cfg)
	var mu sync.Mutex
	var e, n []string
	retried = &atomic.Bool{}
	p.sink = func(msg tea.Msg) {
		mu.Lock()
		defer mu.Unlock()
		switch m := msg.(type) {
		case ErrMsg:
			e = append(e, m.Err.Error())
		case NoticeMsg:
			n = append(n, m.Text)
			retried.Store(true)
		}
	}
	return func() ([]string, []string) {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), e...), append([]string(nil), n...)
	}, retried
}

// flaky answers with first until the player retries, then with the file.
func flaky(t *testing.T, retried *atomic.Bool, first http.HandlerFunc, file string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !retried.Load() {
			first(w, r)
			return
		}
		http.ServeFile(w, r, file)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/ep.mkv"
}

// A link that fails to open the first time and works the second plays.
func TestRealMpvRetriesAFailedLoad(t *testing.T) {
	p := realMpv(t)
	got, retried := watch(p)
	url := flaky(t, retried, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }, clip(t, 200))

	req := episodeReq(vid(30, 1), url)
	req.Retry = true
	p.play(req)
	waitFor(t, "the episode", 15*time.Second, func() bool { return p.State().Duration > 180 })
	if e, notes := got(); len(e) > 0 || len(notes) != 1 {
		t.Fatalf("errors %v, notices %v", e, notes)
	}
}

// A status clip in place of the file is replaced by the file on the second
// try, before the clip plays out.
func TestRealMpvRetriesAStatusClip(t *testing.T) {
	p := realMpv(t)
	got, retried := watch(p)
	status := clip(t, 30)
	url := flaky(t, retried, func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, status) }, clip(t, 200))

	req := episodeReq(vid(31, 1), url)
	req.Retry = true
	p.play(req)
	waitFor(t, "the episode", 10*time.Second, func() bool { return p.State().Duration > 180 })
	if p.clip || p.ended {
		t.Fatalf("clip %v, ended %v", p.clip, p.ended)
	}
	if e, _ := got(); len(e) > 0 {
		t.Fatalf("errors %v", e)
	}
}

// Only once: a link that keeps failing ends in the error, and one that's not
// to be retried (an uncached one) fails straight away.
func TestRealMpvRetriesOnce(t *testing.T) {
	p := realMpv(t)
	got, _ := watch(p)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	req := episodeReq(vid(32, 1), srv.URL+"/a.mkv")
	req.Retry = true
	p.play(req)
	waitFor(t, "the error", 15*time.Second, func() bool { e, _ := got(); return len(e) > 0 })
	if _, notes := got(); len(notes) != 1 {
		t.Fatalf("notices %v, want one retry", notes)
	}

	p.play(episodeReq(vid(32, 2), srv.URL+"/b.mkv"))
	waitFor(t, "the second error", 15*time.Second, func() bool { e, _ := got(); return len(e) > 1 })
	if _, notes := got(); len(notes) != 1 {
		t.Fatalf("retried a link marked not to: %v", notes)
	}
}

// The retry keeps the resume point and the request, and a second clip is
// left to play.
func TestRetryKeepsTheRequest(t *testing.T) {
	ep := episode("show9", "show9:1:1")
	ep.Resume, ep.Retry, ep.URL = 300, true, "u"
	p := New(store.Config{Autoplay: true, RetryLoads: true})
	started := starts(t, p)

	playing(p, ep)
	p.onProperty("duration", 30.0)
	p.onFileLoaded() // more of the clip's events before the reload
	p.onProperty("duration", 30.0)
	p.onEndFile("eof")
	time.Sleep(50 * time.Millisecond)
	if len(started()) != 1 || started()[0].Resume != 300 || started()[0].URL != "u" || started()[0].Retry || p.clip {
		t.Fatalf("started %+v, clip %v", started(), p.clip)
	}

	playing(p, started()[0])
	p.replacing = false // the reload has loaded
	p.onProperty("duration", 30.0)
	if len(started()) != 1 || !p.clip {
		t.Fatalf("retried twice: %d", len(started()))
	}
}

// starts catches what p loads, with no wait to speak of before a retry.
func starts(t *testing.T, p *Player) func() []PlayRequest {
	saved := retryWait
	retryWait = time.Millisecond
	t.Cleanup(func() { retryWait = saved })
	var mu sync.Mutex
	var got []PlayRequest
	p.start = func(req PlayRequest) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, req)
	}
	return func() []PlayRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]PlayRequest(nil), got...)
	}
}

// An autoplay pick that fails twice gives way to the next best streams, one
// after the other, and then to the error.
func TestAutoplayTriesTheNextBest(t *testing.T) {
	ep := episode("show11", "show11:1:1")
	ep.URL = "a"
	b, c := ep, ep
	b.URL, c.URL = "b", "c"
	ep.Others = []PlayRequest{b, c}
	p := New(store.Config{Autoplay: true, RetryLoads: true})
	started := starts(t, p)
	fails := []func(){func() { p.onEndFile("error") }, func() { p.onProperty("duration", 30.0) }}
	cur := ep
	for i, fail := range fails {
		playing(p, cur)
		p.replacing = false
		fail()
		p.onFileLoaded() // the clip's own events
		p.onProperty("duration", 30.0)
		if got := started(); len(got) != i+1 || got[i].URL != ep.Others[i].URL || len(got[i].Others) != 1-i || !got[i].Auto || p.clip {
			t.Fatalf("after %d failures started %+v, clip %v", i+1, got, p.clip)
		}
		cur = started()[i]
	}
	playing(p, cur)
	p.replacing = false
	p.onProperty("duration", 30.0)
	if len(started()) != 2 || !p.clip {
		t.Fatalf("carried on past the last: %d, clip %v", len(started()), p.clip)
	}
}

// Autoplay turned off since: the pick that failed isn't replaced.
func TestNoNextBestWithAutoplayOff(t *testing.T) {
	ep := episode("show12", "show12:1:1")
	ep.Others = []PlayRequest{ep}
	p := New(store.Config{RetryLoads: true})
	started := starts(t, p)
	playing(p, ep)
	p.onProperty("duration", 30.0)
	if len(started()) != 0 || !p.clip {
		t.Fatalf("started %d, clip %v", len(started()), p.clip)
	}
}

// Another stream picked while a retry waits is left alone.
func TestRetryDroppedForAnotherPick(t *testing.T) {
	ep := episode("show13", "show13:1:1")
	ep.Retry = true
	p := New(store.Config{RetryLoads: true})
	started := starts(t, p)
	retryWait = 30 * time.Millisecond
	playing(p, ep)
	p.onProperty("duration", 30.0)
	p.mu.Lock()
	playing(p, episode("show13", "show13:1:2"))
	p.mu.Unlock()
	time.Sleep(100 * time.Millisecond)
	if n := len(started()); n != 0 {
		t.Fatalf("the old retry started anyway")
	}
}

// The real thing: the pick keeps failing, the next best plays.
func TestRealMpvAutoplayTriesTheNextBest(t *testing.T) {
	p := realMpv(t)
	got, _ := watch(p)
	p.cfg.Autoplay = true
	status, file := clip(t, 30), clip(t, 200)
	req, good := episodeReq(vid(33, 1), status), episodeReq(vid(33, 1), file)
	req.Retry, req.Others = true, []PlayRequest{good}
	p.play(req)
	waitFor(t, "the episode", 15*time.Second, func() bool { return p.State().Duration > 180 })
	if e, notes := got(); len(e) > 0 || len(notes) != 2 {
		t.Fatalf("errors %v, notices %v", e, notes)
	}
}

// What was lined up, or cleared, while a failed stream is replaced stays so.
func TestRetryKeepsUpNext(t *testing.T) {
	p := realMpv(t)
	_, retried := watch(p)
	url := flaky(t, retried, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }, clip(t, 200))
	req, next := episodeReq(vid(34, 1), url), episodeReq(vid(34, 2), "next")
	req.Retry = true
	p.play(req)
	waitFor(t, "the retry", 10*time.Second, retried.Load)
	p.Queue(next)
	waitFor(t, "the episode", 15*time.Second, func() bool { return p.State().Duration > 180 })
	if q := p.Queued(); q == nil || q.URL != "next" || p.State().NextLabel != next.Label {
		t.Fatalf("up next is %+v, shown as %q", q, p.State().NextLabel)
	}

	p.play(req)
	if q := p.Queued(); q != nil {
		t.Fatalf("a new pick kept up next: %+v", q)
	}
}

// Turned off in settings, nothing is retried.
func TestRetryOff(t *testing.T) {
	ep := episode("show10", "show10:1:1")
	ep.Retry = true
	p := New(store.Config{})
	var started []PlayRequest
	p.start = func(req PlayRequest) { started = append(started, req) }
	playing(p, ep)
	p.onProperty("duration", 30.0)
	if len(started) != 0 || !p.clip {
		t.Fatalf("retried with the setting off: %d", len(started))
	}
}
