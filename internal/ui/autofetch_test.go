package ui

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"stremio-cliuwu/internal/player"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// onceDown fails the first request to flaky.test, then answers.
type onceDown struct {
	mu    sync.Mutex
	flaky int
}

func (o *onceDown) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	o.mu.Lock()
	if r.URL.Host == "flaky.test" {
		o.flaky++
		if o.flaky == 1 {
			o.mu.Unlock()
			rec.WriteHeader(http.StatusBadGateway)
			return rec.Result(), nil
		}
	}
	o.mu.Unlock()
	rec.WriteString(`{"streams":[{"name":"` + r.URL.Host + `","url":"http://x/` + r.URL.Host + `"}]}`)
	return rec.Result(), nil
}

func TestAutoFetchPatientRetriesFailedAddons(t *testing.T) {
	savedDelays, savedTransport, savedCtx := streamRetryDelays, stremio.HTTPClient.Transport, ctx
	t.Cleanup(func() {
		streamRetryDelays, stremio.HTTPClient.Transport, ctx = savedDelays, savedTransport, savedCtx
		stremio.ClearStreams()
	})
	streamRetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}

	addon := func(host string) stremio.Addon {
		return stremio.Addon{
			TransportURL: "http://" + host + "/manifest.json",
			Manifest:     stremio.Manifest{Name: host, Resources: []any{"stream"}},
		}
	}
	aired := "2020-01-01T00:00:00.000Z"
	prev := player.PlayRequest{Queue: &stremio.EpQueue{Season: 1, Episodes: []stremio.Video{
		{ID: "tt9:1:1", Season: 1, Episode: 1, Released: aired},
		{ID: "tt9:1:2", Season: 1, Episode: 2, Released: aired},
	}}}

	// The flaky addon comes first in addon order, so it's picked once it answers.
	for _, c := range []struct {
		patient bool
		want    string
	}{{false, "good.test"}, {true, "flaky.test"}} {
		stremio.ClearStreams()
		stremio.HTTPClient.Transport = &onceDown{}
		ctx = &appCtx{cfg: &store.Config{}, player: player.New(store.Config{}),
			addons: []stremio.Addon{addon("flaky.test"), addon("good.test")}}
		m := autoFetch(prev, c.patient)().(autoPickMsg)
		if m.why != "" || m.pick.Addon != c.want {
			t.Errorf("patient=%v: picked %q from %q, want %q", c.patient, m.pick.Name, m.pick.Addon, c.want)
		}
	}
}

func TestAutoFetchCrossesSeasonsWhenOn(t *testing.T) {
	savedTransport, savedCtx := stremio.HTTPClient.Transport, ctx
	t.Cleanup(func() { stremio.HTTPClient.Transport, ctx = savedTransport, savedCtx; stremio.ClearStreams() })
	stremio.HTTPClient.Transport = &onceDown{}
	aired := "2020-01-01T00:00:00.000Z"
	fin := stremio.Video{ID: "tt8:1:12", Season: 1, Episode: 12, Released: aired}
	prev := player.PlayRequest{Queue: &stremio.EpQueue{Season: 1, Episodes: []stremio.Video{fin},
		All: []stremio.Video{fin, {ID: "tt8:2:1", Season: 2, Episode: 1, Released: aired}}}}
	addon := stremio.Addon{TransportURL: "http://good.test/manifest.json",
		Manifest: stremio.Manifest{Name: "good", Resources: []any{"stream"}}}

	for _, cross := range []bool{false, true} {
		ctx = &appCtx{cfg: &store.Config{NextSeason: cross}, player: player.New(store.Config{}), addons: []stremio.Addon{addon}}
		cmd := autoFetch(prev, false)
		if (cmd != nil) != cross {
			t.Fatalf("cross=%v: fetch started %v", cross, cmd != nil)
		}
		if cross {
			if m := cmd().(autoPickMsg); m.why != "" || m.target.VideoID != "tt8:2:1" {
				t.Errorf("picked %q for %q", m.pick.Name, m.target.VideoID)
			}
		}
	}
}

// slowOnce never answers the first request, then does.
type slowOnce struct{ hits atomic.Int32 }

func (s *slowOnce) RoundTrip(r *http.Request) (*http.Response, error) {
	if s.hits.Add(1) == 1 {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	rec := httptest.NewRecorder()
	rec.WriteString(`{"streams":[{"name":"x","url":"http://x/1"}]}`)
	return rec.Result(), nil
}

// With nothing to play, a retry asks an addon that timed out again rather
// than skipping it as down.
func TestRetryAsksTimedOutAddon(t *testing.T) {
	savedDelays, savedTransport, savedTimeout, savedCtx := streamRetryDelays, stremio.HTTPClient.Transport, stremio.HTTPClient.Timeout, ctx
	t.Cleanup(func() {
		streamRetryDelays, stremio.HTTPClient.Transport, stremio.HTTPClient.Timeout, ctx = savedDelays, savedTransport, savedTimeout, savedCtx
		stremio.ClearCaches()
	})
	streamRetryDelays = []time.Duration{time.Millisecond}
	stremio.HTTPClient.Timeout = 200 * time.Millisecond
	ctx = &appCtx{cfg: &store.Config{}, player: player.New(store.Config{}), addons: []stremio.Addon{{
		TransportURL: "http://slow.test/manifest.json",
		Manifest:     stremio.Manifest{Name: "slow", Resources: []any{"stream"}}}}}
	aired := "2020-01-01T00:00:00.000Z"
	q := &stremio.EpQueue{Season: 1, Episodes: []stremio.Video{
		{ID: "tt7:1:1", Season: 1, Episode: 1, Released: aired},
		{ID: "tt7:1:2", Season: 1, Episode: 2, Released: aired},
	}}

	stremio.ClearCaches()
	stremio.HTTPClient.Transport = &slowOnce{}
	if m := autoFetch(player.PlayRequest{Queue: q}, false)().(autoPickMsg); m.why != "" {
		t.Errorf("autoplay: %s", m.why)
	}

	stremio.ClearCaches()
	stremio.HTTPClient.Transport = &slowOnce{}
	s := newStreamScreen(store.StreamTarget{MediaType: "series", VideoID: "tt7:1:2", Queue: q})
	s.Update(s.fetch(stremio.GetStreams)())
	if !s.retrying {
		t.Fatal("not retrying")
	}
	_, cmd := s.Update(streamsRetryMsg{id: s.id})
	s.Update(cmd())
	if len(s.streams) != 1 {
		t.Errorf("stream list: %d streams after the retry", len(s.streams))
	}
}
