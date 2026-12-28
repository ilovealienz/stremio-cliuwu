package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"stremio-cliuwu/internal/player"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

func newTestStreamScreen(t *testing.T) *streamScreen {
	saved := ctx
	t.Cleanup(func() { ctx = saved })
	ctx = &appCtx{cfg: &store.Config{}, player: player.New(store.Config{})}
	return newStreamScreen(store.StreamTarget{MediaType: "movie", VideoID: "tt1"})
}

func TestStreamRetryGivesUpAfterThree(t *testing.T) {
	s := newTestStreamScreen(t)
	for i := 1; i <= len(streamRetryDelays); i++ {
		_, cmd := s.Update(streamsMsg{id: s.id, failed: 1})
		if !s.retrying || s.tries != i || s.loaded || cmd == nil {
			t.Fatalf("try %d: retrying=%v tries=%d loaded=%v", i, s.retrying, s.tries, s.loaded)
		}
	}
	s.Update(streamsMsg{id: s.id, failed: 1})
	if s.retrying || !s.loaded {
		t.Fatalf("after last try: retrying=%v loaded=%v", s.retrying, s.loaded)
	}
}

func TestStreamRetryOnlyWhenAddonsFailed(t *testing.T) {
	s := newTestStreamScreen(t)
	s.Update(streamsMsg{id: s.id}) // everyone answered, with nothing
	if s.retrying || !s.loaded {
		t.Fatalf("retrying=%v loaded=%v", s.retrying, s.loaded)
	}

	s = newTestStreamScreen(t)
	s.Update(streamsMsg{id: s.id, failed: 1, streams: []stremio.Stream{{URL: "http://x/a"}}})
	if s.retrying || len(s.streams) != 1 {
		t.Fatalf("retrying=%v streams=%d", s.retrying, len(s.streams))
	}
}

func TestStreamRetryBackStops(t *testing.T) {
	s := newTestStreamScreen(t)
	s.Update(streamsMsg{id: s.id, failed: 1})
	old := s.id
	if !s.HandleBack() {
		t.Fatal("back during retry should be consumed")
	}
	if s.retrying || !s.loaded {
		t.Fatalf("retrying=%v loaded=%v", s.retrying, s.loaded)
	}
	if _, cmd := s.Update(streamsRetryMsg{id: old}); cmd != nil {
		t.Fatal("stale retry still fetched")
	}
	if s.HandleBack() {
		t.Fatal("back after stopping should leave the screen")
	}
}

func TestStreamResumeAfterBuried(t *testing.T) {
	s := newTestStreamScreen(t)
	s.Update(streamsMsg{id: s.id, failed: 1})
	old := s.id
	if cmd := s.resume(); cmd == nil || s.id == old || !s.retrying {
		t.Fatalf("resume while retrying: id changed=%v retrying=%v", s.id != old, s.retrying)
	}
	s.Update(streamsMsg{id: s.id, streams: []stremio.Stream{{URL: "http://x/a"}}})
	if cmd := s.resume(); cmd != nil {
		t.Fatal("resume after loading should do nothing")
	}
}

func TestPlayRequest(t *testing.T) {
	newTestStreamScreen(t)
	q := &stremio.EpQueue{
		Show:   stremio.Meta{ID: "tt9", Name: "Show", Type: "series"},
		Season: 1,
		Episodes: []stremio.Video{
			{ID: "tt9:1:1", Season: 1, Episode: 1, Title: "One"},
			{ID: "tt9:1:2", Season: 1, Episode: 2, Title: "Two"},
		},
	}
	target := store.StreamTarget{Meta: q.Show, MediaType: "series", VideoID: "tt9:1:1", Label: "Show · S01E01", Queue: q}
	st := stremio.Stream{URL: "http://x/a"}
	st.BehaviorHints.Filename = "a.mkv"

	req := playRequest(target, st, 42)
	e := req.Entry
	if req.URL != st.URL || req.Resume != 42 || req.Filename != "a.mkv" || req.Queue != q {
		t.Fatalf("request = %+v", req)
	}
	if e.Season != 1 || e.Episode != 1 || e.EpTitle != "One" || e.EpisodeTotal != 2 ||
		e.NextVideoID != "tt9:1:2" || e.NextEpisode != 2 {
		t.Fatalf("entry = %+v", e)
	}

	// Load failures are retried, except for a link that isn't cached yet.
	for name, want := range map[string]bool{"[RD+] Torrentio": true, "Direct": true, "[RD download] Torrentio": false} {
		if got := playRequest(target, stremio.Stream{URL: "u", Name: name}, 0).Retry; got != want {
			t.Errorf("%s: retry %v", name, got)
		}
	}
}

func TestStreamListMarksUpNext(t *testing.T) {
	s := newTestStreamScreen(t)
	streams := []stremio.Stream{{URL: "http://x/a", Name: "A"}, {URL: "http://x/b", Name: "B"}}
	s.Update(streamsMsg{id: s.id, streams: streams})
	badges := func() (out []string) {
		for _, it := range s.list.items {
			out = append(out, stripANSI(it.Badge))
		}
		return
	}
	if b := badges(); b[0] != "" || b[1] != "" {
		t.Fatalf("marked before queueing: %q", b)
	}

	ctx.player.Queue(player.PlayRequest{VideoID: "tt1", URL: "http://x/b"})
	s.Update(player.StateMsg{})
	if b := badges(); b[0] != "" || b[1] != "▶ up next" {
		t.Fatalf("after queueing: %q", b)
	}

	ctx.player.Queue(player.PlayRequest{VideoID: "other", URL: "http://x/a"})
	s.Update(player.StateMsg{})
	if b := badges(); b[0] != "" || b[1] != "" {
		t.Fatalf("marked a stream queued for another episode: %q", b)
	}
}

func TestStreamFilterIgnoresWidth(t *testing.T) {
	s := newTestStreamScreen(t)
	st := stremio.Stream{Addon: "AIOStreams", Name: "1080p", URL: "http://x/a"}
	st.BehaviorHints.Filename = "Rick and Morty S09E05 Jer Bud 1080p AMZN WEB-DL DDP5 1 H 264-Kitsune.mkv"
	s.Update(streamsMsg{id: s.id, streams: []stremio.Stream{st}})

	for _, w := range []int{50, 80, 200} {
		s.SetSize(w, 20)
		s.list.SetQuery("kitsune")
		if len(s.list.view) != 1 {
			t.Fatalf("width %d: filter hid the stream", w)
		}
		for _, line := range strings.Split(s.View(), "\n") {
			if lipgloss.Width(line) > w {
				t.Fatalf("width %d: line overflows: %q", w, stripANSI(line))
			}
		}
	}
	s.list.SetQuery("nothere")
	if !strings.Contains(stripANSI(s.list.View()), "nothing matches the filter") {
		t.Fatal("empty filter result should say so")
	}
}

func TestStreamHeaderFitsWidth(t *testing.T) {
	s := newTestStreamScreen(t)
	ctx.cfg.AutoResume = true
	s.target.Label = "Rick and Morty · S09E05"
	s.target.Resume = 1325
	s.target.Queue = &stremio.EpQueue{Episodes: make([]stremio.Video, 10), Index: 4}
	var streams []stremio.Stream
	for _, a := range []string{"Torrentio TB", "AIOStreams", "DMM Cast for TorBox"} {
		for i := 0; i < 3; i++ {
			streams = append(streams, stremio.Stream{Addon: a, Name: "1080p", URL: "http://x/" + a + string(rune('a'+i))})
		}
	}
	s.Update(streamsMsg{id: s.id, streams: streams})

	for _, w := range []int{40, 60, 90} {
		s.SetSize(w, 20)
		lines := strings.Split(s.View(), "\n")
		for _, line := range lines {
			if lipgloss.Width(line) > w {
				t.Fatalf("width %d: line overflows: %q", w, stripANSI(line))
			}
		}
		if len(lines) > 20 {
			t.Fatalf("width %d: %d lines for a 20 line screen", w, len(lines))
		}
	}
}

// A file from the debrid library is in your account, so it's cached and
// gets the same retry as a cached stream.
func TestLibraryFileRetries(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{}})
	s := newFileListScreen(stremio.Meta{ID: "lib1", Name: "Pack"})
	v := FileVideo{ID: "lib1:1", Title: "ep1.mkv"}
	v.Streams = []stremio.Stream{{URL: "u"}}
	v.Streams[0].BehaviorHints.ProxyHeaders = stremio.Headers{"Referer": "r"}
	s.videos = []FileVideo{v}
	if s.request(0).Headers["Referer"] != "r" || source(v.stream()).Headers["Referer"] != "r" {
		t.Error("library file lost its headers")
	}
	if got := source(stremio.Stream{Title: "1.5 GB"}).Size; got != 3<<29 {
		t.Errorf("size %d", got)
	}
	if playRequest(store.StreamTarget{}, v.stream(), 0).Headers["Referer"] != "r" {
		t.Error("stream lost its headers")
	}
	if !s.request(0).Retry {
		t.Fatal("library file not retried")
	}
}

// Marking an episode from its stream list keeps the show in continue
// watching, at the next episode.
func TestWatchedFromStreamListKeepsNextUp(t *testing.T) {
	store.ClearAllHistory()
	r := smokeApp(t, 120, 30)
	r.keys("s")
	r.waitView("A Show")
	r.keys("enter")
	r.waitView("season 1")
	r.keys("enter")
	r.waitView("Episode 1 with a title")
	r.keys("enter")
	r.waitView("1080P")
	r.keys("w")
	l := store.ContinueList(5)
	if len(l) != 1 || l[0].Entry.VideoID != "tt200:1:2" || l[0].LastLabel != "S01E01" {
		t.Fatalf("continue watching: %+v", l)
	}
	if n := store.LoadHistory().Items[0].EpisodeTotal; n != 12 {
		t.Fatalf("season of %d", n)
	}
}

// The subtitle list can outlive mpv. That isn't the subtitle's fault.
func TestSubtitlesWithNothingPlaying(t *testing.T) {
	smokeApp(t, 100, 30)
	s := newSubsScreen("Film", stremio.SubsQuery{VideoID: "tt100"}, nil)
	s.SetSize(100, 28)
	s.Update(subsLoadedMsg{id: s.id, subs: []stremio.Subtitle{{ID: "1", URL: "http://x/1.srt", Lang: "eng"}}})
	_, cmd := s.Update(key("enter"))
	if cmd == nil {
		t.Fatal("no answer")
	}
	if m, ok := cmd().(toastMsg); !ok || m.text != "nothing is playing" {
		t.Fatalf("%+v", m)
	}
}

// R asks for the subtitles afresh: what an addon no longer lists goes, and
// what came with the stream stays.
func TestSubtitleRefetchReplaces(t *testing.T) {
	smokeApp(t, 100, 30)
	stremio.ClearCaches()
	n := 0
	stremio.HTTPClient.Transport = answer(func() any {
		n++ // a new link each time, as signed ones are
		return map[string]any{"subtitles": []any{map[string]any{"id": "1", "url": fmt.Sprint("http://x/1.srt?sig=", n), "lang": "eng"}}}
	})
	s := newSubsScreen("Film", stremio.SubsQuery{MediaType: "movie", VideoID: "tt100"},
		[]stremio.Subtitle{{URL: "http://x/own.srt", Lang: "eng"}})
	s.SetSize(100, 28)
	load := func(cmd tea.Cmd) {
		t.Helper()
		for _, c := range cmd().(tea.BatchMsg) {
			if m, ok := c().(subsLoadedMsg); ok {
				s.Update(m)
			}
		}
		if len(s.subs) != 2 {
			t.Fatalf("%+v", s.subs)
		}
	}
	load(s.Init())
	_, cmd := s.Update(key("R"))
	load(cmd)
	if n != 2 {
		t.Fatalf("asked %d times", n)
	}
}

type answer func() any

func (a answer) RoundTrip(*http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	json.NewEncoder(rec).Encode(a())
	return rec.Result(), nil
}
