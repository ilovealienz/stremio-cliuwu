package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"

	"stremio-cliuwu/internal/player"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

func stream(addon, name, group string) stremio.Stream {
	st := stremio.Stream{Addon: addon, Name: name, URL: "http://x/" + name}
	st.BehaviorHints.BingeGroup = group
	return st
}

func TestPickStream(t *testing.T) {
	streams := []stremio.Stream{
		stream("Torrentio", "720p", "torrentio|720p"),
		stream("Torrentio", "1080p", "torrentio|1080p"),
		stream("Comet", "1080p-comet", "comet|1080p"),
		stream("Comet", "cam", "comet|cam"),
		{Addon: "Torrentio", Name: "nourl"},
	}
	cfg := store.Config{Blocked: []string{"cam"}}

	for _, c := range []struct {
		name string
		prev player.PlayRequest
		want string // "" for no pick
	}{
		{"top of list", player.PlayRequest{}, "720p"},
		{"same bingeGroup", player.PlayRequest{BingeGroup: "torrentio|1080p"}, "1080p"},
		{"group gone, top", player.PlayRequest{BingeGroup: "gone"}, "720p"},
		{"addon tab", player.PlayRequest{AddonTab: "Comet"}, "1080p-comet"},
		{"tab then group", player.PlayRequest{AddonTab: "Comet", BingeGroup: "torrentio|1080p"}, "1080p-comet"},
		{"filter", player.PlayRequest{Filter: "1080"}, "1080p"},
		{"filter and group", player.PlayRequest{Filter: "1080", BingeGroup: "comet|1080p"}, "1080p-comet"},
		{"blocked group not used", player.PlayRequest{BingeGroup: "comet|cam"}, "720p"},
		{"tab with nothing", player.PlayRequest{AddonTab: "Gone"}, ""},
		{"filter with nothing", player.PlayRequest{Filter: "2160"}, ""},
	} {
		st, ok := pickStream(streams, c.prev, cfg)
		got := ""
		if ok {
			got = st.Name
		}
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if _, ok := pickStream(nil, player.PlayRequest{}, cfg); ok {
		t.Error("picked from an empty list")
	}
}

func TestToggleAutoplay(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_DATA_HOME", dir)
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("APPDATA", dir)
	s := newTestStreamScreen(t)
	s.target.Queue = &stremio.EpQueue{Episodes: []stremio.Video{{ID: "tt1"}}}

	if s.Footer() == "" || ctx.cfg.Autoplay {
		t.Fatal("autoplay should start off")
	}
	toggleAutoplay()
	if !ctx.cfg.Autoplay || !store.LoadConfig().Autoplay {
		t.Fatal("autoplay not turned on and saved")
	}
	ctx.player.QueueAuto(player.PlayRequest{VideoID: "tt1:2"}, "")
	ctx.player.Queue(player.PlayRequest{VideoID: "x"}) // stand-in now playing
	ctx.player.ClearAuto()

	toggleAutoplay()
	if ctx.cfg.Autoplay {
		t.Fatal("autoplay not turned off")
	}
	if ctx.player.Queued() == nil {
		t.Fatal("turning autoplay off removed a hand-queued stream")
	}
	if cmd := (&app{}).autoPicked(autoPickMsg{pick: stremio.Stream{URL: "http://x/a"}}); cmd != nil {
		t.Fatal("a pick that landed after turning autoplay off still did something")
	}
}

func TestPickStreamPrefersSameRelease(t *testing.T) {
	mk := func(file string) stremio.Stream {
		st := stream("AIOStreams", "1080p", "aio|1080p|kitsune")
		st.URL = "http://x/" + file
		st.BehaviorHints.Filename = file
		return st
	}
	ad := mk("Rick and Morty S09E06 Ricktional Mortpoon with Audio Description 1080p AMZN WEB-DL DDP5 1 H 264-Kitsune.mkv")
	plain := mk("Rick and Morty S09E06 Ricktional Mortpoon 1080p AMZN WEB-DL DDP5 1 H 264-Kitsune.mkv")
	streams := []stremio.Stream{ad, plain}

	prev := player.PlayRequest{
		BingeGroup: "aio|1080p|kitsune",
		Filter:     "kitsune",
		Release:    "Rick and Morty S09E05 Jer Bud 1080p AMZN WEB-DL DDP5 1 H 264-Kitsune.mkv",
	}
	if st, _ := pickStream(streams, prev, store.Config{}); st.URL != plain.URL {
		t.Fatalf("picked %q", st.BehaviorHints.Filename)
	}

	prev.Release = "Rick and Morty S09E05 Jer Bud with Audio Description 1080p AMZN WEB-DL DDP5 1 H 264-Kitsune.mkv"
	if st, _ := pickStream(streams, prev, store.Config{}); st.URL != ad.URL {
		t.Fatalf("watching the AD release, picked %q", st.BehaviorHints.Filename)
	}
}

func TestPickStreamWithoutGroup(t *testing.T) {
	file := func(name, f string) stremio.Stream {
		st := stream("A", name, "")
		st.BehaviorHints.Filename = f
		return st
	}
	prev := player.PlayRequest{Release: "Show S01E01 1080p AMZN WEB-DL DDP5 1 H 264-Kitsune.mkv"}

	// Same cached state: the closer release wins over list order.
	other := file("other", "Show S01E02 1080p WEB-DL-OTHER.mkv")
	same := file("same", "Show S01E02 1080p AMZN WEB-DL DDP5 1 H 264-Kitsune.mkv")
	if st, _ := pickStream([]stremio.Stream{other, same}, prev, store.Config{}); st.Name != "same" {
		t.Fatalf("closer release should win, got %q", st.Name)
	}

	// A cached stream at the top isn't traded for an uncached closer one.
	cached := file("cached ⚡", "Show S01E02 1080p WEB-DL-OTHER.mkv")
	uncached := file("uncached ⏳", "Show S01E02 1080p AMZN WEB-DL DDP5 1 H 264-Kitsune.mkv")
	uncachedOther := file("uncached other ⏳", "Show S01E02 1080p WEB-DL-OTHER.mkv")
	cachedSame := file("cached same ⚡", "Show S01E02 1080p AMZN WEB-DL DDP5 1 H 264-Kitsune.mkv")
	if st, _ := pickStream([]stremio.Stream{cached, uncached}, prev, store.Config{CachedFirst: true}); st.Name != "cached ⚡" {
		t.Fatalf("traded a cached stream for an uncached one: %q", st.Name)
	}

	// An uncached stream at the top doesn't shut out a closer cached one.
	if st, _ := pickStream([]stremio.Stream{uncachedOther, cachedSame}, prev, store.Config{}); st.Name != "cached same ⚡" {
		t.Fatalf("a closer cached stream was left out: %q", st.Name)
	}
}

func TestPickStreamWontAutoplayOtherVariant(t *testing.T) {
	ad := stream("AIOStreams", "1080p", "aio|1080p|kitsune")
	ad.BehaviorHints.Filename = "Show S01E06 with Audio Description 1080p AMZN WEB-DL DDP5 1 H 264-Kitsune.mkv"
	prev := player.PlayRequest{
		BingeGroup: "aio|1080p|kitsune",
		Release:    "Show S01E05 1080p AMZN WEB-DL DDP5 1 H 264-Kitsune.mkv",
	}
	if st, ok := pickStream([]stremio.Stream{ad}, prev, store.Config{}); ok {
		t.Fatalf("autoplayed a different variant: %q", st.BehaviorHints.Filename)
	}

	dub := stream("A", "1080p", "")
	dub.URL = "http://x/dub"
	dub.BehaviorHints.Filename = "[Erai-raws] Show - 06 [1080p][Dual Audio].mkv"
	sub := stream("A", "1080p", "")
	sub.URL = "http://x/sub"
	sub.BehaviorHints.Filename = "[Erai-raws] Show - 06 [1080p].mkv"
	prev = player.PlayRequest{Release: "[Erai-raws] Show - 05 [1080p].mkv"}
	if st, _ := pickStream([]stremio.Stream{dub, sub}, prev, store.Config{}); st.URL != sub.URL {
		t.Fatalf("picked the dual audio release after a sub-only one")
	}
}

func TestAutoplayTag(t *testing.T) {
	newTestStreamScreen(t)
	a := &app{stack: []screen{&menuScreen{}}}
	now := time.Now()

	ctx.cfg.Autoplay = true
	if got := a.autoplayTag(now); got != "" {
		t.Fatalf("on but on the home screen: %q", stripANSI(got))
	}
	a.pstate = player.State{Alive: true, QueueLen: 12}
	if got := stripANSI(a.autoplayTag(now)); got != "[AUTOPLAY ON]" {
		t.Fatalf("on while a show plays: %q", got)
	}
	a.pstate = player.State{Alive: true}
	if got := a.autoplayTag(now); got != "" {
		t.Fatalf("on while a movie plays: %q", stripANSI(got))
	}
	a.stack = append(a.stack, &episodeScreen{})
	if got := stripANSI(a.autoplayTag(now)); got != "[AUTOPLAY ON]" {
		t.Fatalf("on, on the episode list: %q", got)
	}
	ctx.cfg.Autoplay = false
	if got := a.autoplayTag(now); got != "" {
		t.Fatalf("off and never toggled should show nothing: %q", stripANSI(got))
	}
	a.autoOffAt = now
	if got := stripANSI(a.autoplayTag(now.Add(time.Second))); got != "[AUTOPLAY OFF]" {
		t.Fatalf("just turned off: %q", got)
	}
	if got := a.autoplayTag(now.Add(autoOffShown + time.Millisecond)); got != "" {
		t.Fatalf("off tag should go after %v: %q", autoOffShown, stripANSI(got))
	}
}

func TestAlignRight(t *testing.T) {
	tag := good("[AUTOPLAY ON]")
	for _, w := range []int{120, 40, 16} {
		line := alignRight("  enter=play  b/esc=back  S=subtitles  X=stop mpv  ?=keys", tag, w)
		if lw := lipgloss.Width(line); lw != w-1 {
			t.Errorf("width %d: line is %d columns, want %d", w, lw, w-1)
		}
		if !strings.HasSuffix(stripANSI(line), "[AUTOPLAY ON]") {
			t.Errorf("width %d: tag not at the right edge: %q", w, stripANSI(line))
		}
	}
	if alignRight("hints", "", 40) != "hints" {
		t.Error("no tag should leave the line alone")
	}
	if got := alignRight("hints", tag, 10); lipgloss.Width(got) > 10 || strings.Contains(stripANSI(got), "AUTOPLAY") {
		t.Errorf("too narrow for the tag should drop it: %q", stripANSI(got))
	}
}

func TestPickStreamAfterExtendedEpisode(t *testing.T) {
	next := stream("A", "1080p", "")
	next.BehaviorHints.Filename = "Show S01E11 1080p AMZN WEB-DL DDP5 1 H 264-NTb.mkv"
	prev := player.PlayRequest{Release: "Show S01E10 Extended 1080p AMZN WEB-DL DDP5 1 H 264-NTb.mkv"}
	if _, ok := pickStream([]stremio.Stream{next}, prev, store.Config{}); !ok {
		t.Fatal("an extended episode stopped autoplay for a normal one")
	}
}

func TestPickStreamIgnoresEpisodeTitles(t *testing.T) {
	aired := "2020-01-01T00:00:00.000Z"
	q := &stremio.EpQueue{Season: 1, Index: 0, Episodes: []stremio.Video{
		{ID: "tt1:1:1", Season: 1, Episode: 1, Title: "Dubbed", Released: aired},
		{ID: "tt1:1:2", Season: 1, Episode: 2, Title: "The Director's Cut", Released: aired},
	}}
	next := stream("A", "1080p", "")
	next.BehaviorHints.Filename = "Show S01E02 The Directors Cut 1080p AMZN WEB-DL DDP5 1 H 264-NTb.mkv"
	prev := player.PlayRequest{Queue: q, Release: "Show S01E01 Dubbed 1080p AMZN WEB-DL DDP5 1 H 264-NTb.mkv"}
	st, ok := pickStream([]stremio.Stream{next}, prev, store.Config{})
	if !ok || st.BehaviorHints.Filename != next.BehaviorHints.Filename {
		t.Fatal("an episode titled Dubbed stopped autoplay")
	}

	// A real dub of the next episode is still a different variant.
	dub := stream("A", "1080p", "")
	dub.BehaviorHints.Filename = "Show S01E02 The Directors Cut DUBBED 1080p AMZN WEB-DL DDP5 1 H 264-NTb.mkv"
	if _, ok := pickStream([]stremio.Stream{dub}, prev, store.Config{}); ok {
		t.Fatal("autoplayed a dub after a sub")
	}
}

func TestPlayerBarAfterErrorClip(t *testing.T) {
	a := &app{w: 120}
	a.pstate = player.State{Alive: true, Label: "Show · S01E01", Pos: 30, Duration: 30, ErrorClip: true}
	bar := stripANSI(a.playerBar())
	if !strings.Contains(bar, "addon error clip") || strings.Contains(bar, "00:30") {
		t.Fatalf("bar shows the clip's progress: %q", bar)
	}
	a.pstate.ErrorClip = false
	if !strings.Contains(stripANSI(a.playerBar()), "00:30") {
		t.Fatal("normal file lost its progress")
	}
}

func TestPickStreamKeepsLanguage(t *testing.T) {
	mk := func(name, title string) stremio.Stream {
		st := stream("Torrentio", name, "")
		st.Title = title
		st.URL = "http://x/" + name
		return st
	}
	ita := mk("ita", "Show.S01E06.1080p.WEB.h264-GRP\n👤 40 💾 1.2 GB\n🇮🇹")
	eng := mk("eng", "Show.S01E06.1080p.WEB.h264-GRP\n👤 90 💾 1.2 GB")
	prev := player.PlayRequest{Release: "Show.S01E05.1080p.WEB.h264-GRP"}

	if st, _ := pickStream([]stremio.Stream{ita, eng}, prev, store.Config{}); st.Name != "eng" {
		t.Fatalf("picked %q after an english episode", st.Name)
	}
	if st, ok := pickStream([]stremio.Stream{ita}, prev, store.Config{}); ok {
		t.Fatalf("autoplayed a dub in another language: %q", st.Name)
	}
	prev.Langs = []string{"it"} // watching the italian one
	if st, _ := pickStream([]stremio.Stream{eng, ita}, prev, store.Config{}); st.Name != "ita" {
		t.Fatalf("picked %q after an italian episode", st.Name)
	}
}

func TestPickStreamLooksPastWrongVariantGroup(t *testing.T) {
	ad := stream("A", "1080p", "aio|1080p|kitsune")
	ad.BehaviorHints.Filename = "Show S01E06 with Audio Description 1080p AMZN WEB-DL DDP5 1 H 264-Kitsune.mkv"
	plain := stream("B", "1080p", "other|1080p")
	plain.URL = "http://x/plain"
	plain.BehaviorHints.Filename = "Show S01E06 1080p AMZN WEB-DL DDP5 1 H 264-Kitsune.mkv"
	prev := player.PlayRequest{
		BingeGroup: "aio|1080p|kitsune",
		Release:    "Show S01E05 1080p AMZN WEB-DL DDP5 1 H 264-Kitsune.mkv",
	}
	st, ok := pickStream([]stremio.Stream{ad, plain}, prev, store.Config{})
	if !ok || st.URL != plain.URL {
		t.Fatalf("ok=%v picked %q", ok, st.BehaviorHints.Filename)
	}
}

func TestPickStreamTiebreaks(t *testing.T) {
	mk := func(addon, name, size string) stremio.Stream {
		st := stream(addon, name, "")
		st.URL = "http://x/" + name
		st.Title = "Show.S01E06.1080p.WEB.h264-GRP\n👤 9 💾 " + size
		return st
	}
	prev := player.PlayRequest{Release: "Show.S01E05.1080p.WEB.h264-GRP", Addon: "Torrentio", Size: 1200 << 20}

	if st, _ := pickStream([]stremio.Stream{mk("Comet", "other", "1.2 GB"), mk("Torrentio", "same", "1.2 GB")}, prev, store.Config{}); st.Name != "same" {
		t.Fatalf("same addon should win a tie, got %q", st.Name)
	}
	prev.Addon = ""
	if st, _ := pickStream([]stremio.Stream{mk("A", "big", "4.5 GB"), mk("A", "near", "1.3 GB")}, prev, store.Config{}); st.Name != "near" {
		t.Fatalf("nearer size should win a tie, got %q", st.Name)
	}
	if st, _ := pickStream([]stremio.Stream{mk("A", "first", "1.25 GB"), mk("A", "second", "1.18 GB")}, prev, store.Config{}); st.Name != "first" {
		t.Fatalf("a small size difference shouldn't override list order, got %q", st.Name)
	}
	if st, _ := pickStream([]stremio.Stream{mk("A", "unknown", ""), mk("A", "known", "1.1 GB")}, prev, store.Config{}); st.Name != "known" {
		t.Fatalf("a known nearby size should beat an unknown one, got %q", st.Name)
	}
	// A better match still beats a closer size.
	far := mk("A", "far", "4.5 GB")
	worse := mk("A", "worse", "1.2 GB")
	worse.Title = "Show.S01E06.720p.WEB.h264-GRP\n💾 1.2 GB"
	if st, _ := pickStream([]stremio.Stream{worse, far}, prev, store.Config{}); st.Name != "far" {
		t.Fatalf("size overrode resolution, got %q", st.Name)
	}
}

func TestPickStreamKeepsDualAudio(t *testing.T) {
	file := func(name string) stremio.Stream {
		st := stream("A", "1080p", "")
		st.URL = "http://x/" + name
		st.BehaviorHints.Filename = name
		return st
	}
	subOnly := []stremio.Stream{
		file("[SubsPlease] Show - 06 (1080p) [A1B2C3D4].mkv"),
		file("[Erai-raws] Show - 06 [1080p][Multiple Subtitle][ENG][POR-BR][SPA-LA][FRE][GER][ITA].mkv"),
		file("Show S01E06 1080p CR WEB-DL AAC2.0 H 264-VARYG.mkv"),
		file("Show (English Dub) - 06 [1080p].mkv"),
	}
	duals := []string{
		"[Judas] Show - S01E05 [1080p][HEVC x265 10bit][Dual-Audio][Multi-Subs].mkv",
		"[DB] Show - 05 [Dual Audio 10bit 1080p][HEVC-x265].mkv",
		"[EMBER] Show S01E05 [1080p] [Dual Audio HEVC WEBRip DDP].mkv",
		"Show S01E05 1080p CR WEB-DL DUAL AAC2.0 H 264-VARYG.mkv",
		"Show S01E05 1080p WEB-DL [ENG+JPN] [Multi-Sub].mkv",
		"Show S01E05 1080p WEB-DL [JPN-ENG].mkv",
		"Show.S01E05.MULTi.1080p.WEB.H264-GRP.mkv",
	}
	for _, prevName := range duals {
		for _, next := range duals {
			// The dual release for the next episode, from whichever group, at the bottom.
			want := file(strings.Replace(strings.Replace(next, "S01E05", "S01E06", 1), " - 05", " - 06", 1))
			streams := append(append([]stremio.Stream{}, subOnly...), want)
			st, ok := pickStream(streams, player.PlayRequest{Release: prevName}, store.Config{})
			if !ok || st.URL != want.URL {
				t.Errorf("after %q\n  wanted %q\n  got    %q (ok=%v)", prevName, want.BehaviorHints.Filename, st.BehaviorHints.Filename, ok)
			}
		}
		// With no dual release for the next episode, it stops rather than play a sub-only one.
		if st, ok := pickStream(subOnly, player.PlayRequest{Release: prevName}, store.Config{}); ok {
			t.Errorf("after %q autoplayed sub-only %q", prevName, st.BehaviorHints.Filename)
		}
	}

	// The other way round: after a sub-only episode, dual audio and dubs are skipped.
	sub := file("[SubsPlease] Show - 06 (1080p) [A1B2C3D4].mkv")
	for _, d := range duals {
		dual := file(strings.Replace(strings.Replace(d, "S01E05", "S01E06", 1), " - 05", " - 06", 1))
		streams := []stremio.Stream{dual, file("Show (English Dub) - 06 [1080p].mkv"), sub}
		if st, _ := pickStream(streams, player.PlayRequest{Release: "[SubsPlease] Show - 05 (1080p) [9F8E7D6C].mkv"}, store.Config{}); st.URL != sub.URL {
			t.Errorf("after sub-only, picked %q over the sub-only release", st.BehaviorHints.Filename)
		}
	}
}

func TestPickStreamGroupStaysCached(t *testing.T) {
	aired := "2020-01-01T00:00:00.000Z"
	q := &stremio.EpQueue{Season: 1, Episodes: []stremio.Video{
		{ID: "a", Season: 1, Episode: 1, Released: aired}, {ID: "b", Season: 1, Episode: 2, Released: aired}}}
	mk := func(name, group, f string) stremio.Stream {
		st := stream("A", name, group)
		st.BehaviorHints.Filename = f
		return st
	}
	same := mk("same ⏳", "g", "Show S01E02 1080p AMZN WEB-DL DDP5 1 H 264-NTb.mkv")
	other := mk("other ⚡", "h", "Show S01E02 1080p WEB-DL x264-OTHER.mkv")
	prev := player.PlayRequest{Queue: q, BingeGroup: "g", Release: "Show S01E01 1080p AMZN WEB-DL DDP5 1 H 264-NTb.mkv"}
	if st, _ := pickStream([]stremio.Stream{same, other}, prev, store.Config{CachedFirst: true}); st.Name != "other ⚡" {
		t.Fatalf("picked the uncached binge group stream: %q", st.Name)
	}
	sameCached := mk("same ⚡", "g", "Show S01E02 1080p AMZN WEB-DL DDP5 1 H 264-NTb.mkv")
	if st, _ := pickStream([]stremio.Stream{other, sameCached}, prev, store.Config{CachedFirst: true}); st.Name != "same ⚡" {
		t.Fatalf("binge group lost to list order: %q", st.Name)
	}
}

func TestPickStreamIgnoresNextSeasonTitle(t *testing.T) {
	aired := "2020-01-01T00:00:00.000Z"
	fin := stremio.Video{ID: "a", Season: 1, Episode: 12, Title: "Finale", Released: aired}
	q := &stremio.EpQueue{Season: 1, Episodes: []stremio.Video{fin},
		All: []stremio.Video{fin, {ID: "b", Season: 2, Episode: 1, Title: "Dubbed", Released: aired}}}
	next := stream("A", "1080p", "")
	next.BehaviorHints.Filename = "Show S02E01 Dubbed 1080p AMZN WEB-DL DDP5 1 H 264-NTb.mkv"
	prev := player.PlayRequest{Queue: q, Release: "Show S01E12 Finale 1080p AMZN WEB-DL DDP5 1 H 264-NTb.mkv"}
	if _, ok := pickStream([]stremio.Stream{next}, prev, store.Config{NextSeason: true}); !ok {
		t.Fatal("a season premiere titled Dubbed stopped autoplay")
	}
}

// A daily show's next episode skips a release dated another week, whichever
// way the air date is written: addons send a timestamp, OMDb a plain date.
func TestPickStreamDailyDate(t *testing.T) {
	for _, aired := range []string{"2024-03-05T00:00:00.000Z", "2024-03-05"} {
		q := &stremio.EpQueue{Season: 2024, Episodes: []stremio.Video{
			{ID: "a", Season: 2024, Episode: 40, Released: "2024-03-04"},
			{ID: "b", Season: 2024, Episode: 41, Released: aired}}}
		mk := func(f string) stremio.Stream {
			st := stream("A", "1080p", "")
			st.URL, st.BehaviorHints.Filename = "http://x/"+f, f
			return st
		}
		wrong := mk("The.Daily.Show.2024.03.12.1080p.WEB.h264-GRP.mkv")
		right := mk("The.Daily.Show.2024.03.05.1080p.WEB.h264-OTHER.mkv")
		prev := player.PlayRequest{Queue: q, Release: "The.Daily.Show.2024.03.04.1080p.WEB.h264-GRP.mkv"}
		if st, _ := pickStream([]stremio.Stream{wrong, right}, prev, store.Config{}); st.URL != right.URL {
			t.Errorf("aired %q: picked %q", aired, st.BehaviorHints.Filename)
		}
	}
}

// Haikyuu's season 1 titles, which Kitsune puts in its release names.
var haikyuTitles = []string{"The End & the Beginning", "Karasuno High School Volleyball Club", "The Formidable Ally", "The View From the Summit", "A Coward's Anxiety", "An Interesting Team", "Versus the Great King", `He Who Is Called "Ace"`, "A Toss to the Ace", "Yearning", "Decision", "The Neko-Karasu Reunion", "Rival", "Formidable Opponents", "Revival", "Winners and Losers", "The Iron Wall", "Guarding Your Back", "Conductors", "Oikawa Toru Is Not a Genius", "Senpai's True Abilities", "Evolution", "The Point That Changes the Momentum", `Removing the "Solitary King"`, "The Third Day"}

// tioStream is a Torrentio TorBox result, cached or not.
func tioStream(cached bool, title, file string) stremio.Stream {
	tag := "[TB download] Torrentio\n1080p"
	if cached {
		tag = "[TB+] Torrentio\n1080p"
	}
	st := stremio.Stream{Addon: "Torrentio TB", Name: tag, Title: title + "\n👤 9 💾 1.43 GB ⚙️ ThePirateBay", URL: "http://x/" + file}
	st.BehaviorHints.Filename = file
	st.BehaviorHints.BingeGroup = "torrentio|1080p|WEB-DL|DUAL|h264"
	return st
}

// haikyuStreams is episode e of season 1 as Torrentio lists it: Kitsune's
// dual-audio WEB-DL, a cached BD pack and a cached subbed release.
func haikyuStreams(e int, kitsuneCached bool) []stremio.Stream {
	k := fmt.Sprintf("Haikyu S01E%02d %s 1080p CR WEB-DL DUAL DDP2 0 H 264-Kitsune", e, haikyuTitles[e-1])
	return []stremio.Stream{
		tioStream(true, "[Judas] Haikyuu!! (Seasons 1-4 + OADs) [BD 1080p][HEVC x265 10bit][Dual-Audio][Eng-Subs]", fmt.Sprintf("[Judas] Haikyuu!! - S01E%02d.mkv", e)),
		tioStream(kitsuneCached, k, k+".mkv"),
		tioStream(true, fmt.Sprintf("[SubsPlease] Haikyuu!! - %02d (1080p) [ABCD1234]", e), fmt.Sprintf("[SubsPlease] Haikyuu!! - %02d (1080p) [ABCD1234].mkv", e)),
	}
}

// haikyuPrev is Kitsune's episode e having been picked from tab and filter.
func haikyuPrev(e int, tab, filter string) player.PlayRequest {
	var eps []stremio.Video
	for n := 1; n <= 25; n++ {
		eps = append(eps, stremio.Video{ID: fmt.Sprintf("tt3398540:1:%d", n), Season: 1, Episode: n, Title: haikyuTitles[n-1], Released: "2014-04-06T00:00:00.000Z"})
	}
	q := &stremio.EpQueue{Show: stremio.Meta{ID: "tt3398540", Name: "Haikyuu!!", Type: "series"}, Season: 1, Episodes: eps, Index: e - 1}
	t, _ := queueTarget(q, true)
	req := playRequest(t, haikyuStreams(e, true)[1], 0)
	req.Filter, req.AddonTab = filter, tab
	return req
}

// When autoplay can't pick, it says why, so the "next up" toast tells you.
func TestPickWhy(t *testing.T) {
	cfg := store.Config{Autoplay: true, CachedFirst: true, PreferredQuality: "1080p"}
	useCtx(t, &appCtx{cfg: &cfg})
	kitsune := func(why string) func(stremio.Stream, string) bool {
		return func(st stremio.Stream, got string) bool {
			return got == why && (why != "" || strings.Contains(st.URL, "Kitsune"))
		}
	}
	other := stremio.Stream{Addon: "AIOStreams", Name: "AIO 1080p", Title: "x", URL: "http://x/aio"}
	for _, c := range []struct {
		name    string
		prev    player.PlayRequest
		streams []stremio.Stream
		ok      func(stremio.Stream, string) bool
	}{
		{"cached", haikyuPrev(15, "Torrentio TB", ""), haikyuStreams(16, true), kitsune("")},
		{"not cached yet", haikyuPrev(15, "Torrentio TB", ""), haikyuStreams(16, false), kitsune("your version isn't cached yet")},
		{"filter leaves only uncached", haikyuPrev(15, "Torrentio TB", "kitsune"), haikyuStreams(16, false), kitsune("your version isn't cached yet")},
		{"filter keeps cached", haikyuPrev(15, "Torrentio TB", "kitsune"), haikyuStreams(16, true), kitsune("")},
		{"filter finds nothing", haikyuPrev(15, "", "kitsune"), haikyuStreams(16, true)[:1], kitsune(`nothing matches "kitsune"`)},
		{"tab finds nothing", haikyuPrev(15, "Torrentio TB", ""), []stremio.Stream{other}, kitsune("nothing from Torrentio TB")},
		{"other episode", haikyuPrev(15, "", ""), haikyuStreams(17, true)[1:2], kitsune("only other episodes or batches")},
		{"no streams", haikyuPrev(15, "", ""), nil, kitsune("no streams")},
	} {
		st, why := pickWhy(c.streams, c.prev, cfg)
		if !c.ok(st, why) {
			t.Errorf("%s: got %q, %q", c.name, st.BehaviorHints.Filename, why)
		}
	}
}

// Autoplay goes by the filter and tab on the playing episode's list.
func TestAutoplayUsesTheListShown(t *testing.T) {
	cfg := store.Config{}
	useCtx(t, &appCtx{cfg: &cfg})
	prev := haikyuPrev(15, "Torrentio TB", "kitsune")
	s := newStreamScreen(store.StreamTarget{VideoID: prev.VideoID})
	s.loaded = true
	s.providers, s.provIdx = []string{"all", "Torrentio TB", "AIOStreams"}, 2
	s.list.SetQuery("dual")
	a := &app{stack: []screen{s}}

	if got := a.asShown(prev); got.Filter != "dual" || got.AddonTab != "AIOStreams" {
		t.Fatalf("got filter %q tab %q", got.Filter, got.AddonTab)
	}
	s.list.SetQuery("") // esc cleared it
	s.provIdx = 0
	if got := a.asShown(prev); got.Filter != "" || got.AddonTab != "" {
		t.Fatalf("cleared, got filter %q tab %q", got.Filter, got.AddonTab)
	}
	s.target.VideoID = "another episode"
	if got := a.asShown(prev); got.Filter != "kitsune" || got.AddonTab != "Torrentio TB" {
		t.Fatal("took another episode's list")
	}
}

// A big Torrentio list: 300 streams, a third of them Kitsune-like, picked from
// the way autoplay does near the end of an episode.
func BenchmarkPickWhy(b *testing.B) {
	cfg := store.Config{Autoplay: true, CachedFirst: true, PreferredQuality: "1080p"}
	saved := ctx
	ctx = &appCtx{cfg: &cfg}
	defer func() { ctx = saved }()
	prev := haikyuPrev(15, "", "")
	var streams []stremio.Stream
	for i := range 100 {
		for _, st := range haikyuStreams(16, i%2 == 0) {
			st.URL += fmt.Sprint(i)
			streams = append(streams, st)
		}
	}
	b.ReportAllocs()
	for range b.N {
		pickWhy(streams, prev, cfg)
	}
}

// A name whose episode range runs backwards is a bad name, not a range: it
// matches no episode, so autoplay skips it.
func TestBackwardsRangeIsSkipped(t *testing.T) {
	v, was := stremio.Video{Season: 1, Episode: 5}, stremio.Video{Season: 1, Episode: 4}
	for name, other := range map[string]bool{
		"Show.S01E05E03.1080p.mkv": true,
		"Show.S01E05-03.1080p.mkv": true,
		"Show.S01E05E06.1080p.mkv": false,
		"Show.S01E05.1080p.mkv":    false,
	} {
		if got := otherEpisode(name, v, was, time.Time{}); got != other {
			t.Errorf("%s: other episode %v, want %v", name, got, other)
		}
	}
}

func TestMultiEpisodeOnlyForFirst(t *testing.T) {
	was := stremio.Video{Season: 1, Episode: 5}
	for _, name := range []string{
		"Show.S01E05-E07.1080p.mkv", "Show.S01E05-07.1080p.mkv",
		"Show.S01E05E06E07.1080p.mkv", "Show.S01E05.E06.1080p.mkv",
	} {
		for ep, other := range map[int]bool{5: false, 6: true, 7: true} {
			v := stremio.Video{Season: 1, Episode: ep}
			if got := otherEpisode(name, v, was, time.Time{}); got != other {
				t.Errorf("%s for E%02d: other episode %v, want %v", name, ep, got, other)
			}
		}
	}
}

// Subtitle flags don't hide the same release in the next season. The texts
// are AIOStreams' and Torrentio's own.
func TestPickStreamPastSubtitleFlags(t *testing.T) {
	cfg := store.Config{Autoplay: true, CachedFirst: true, NextSeason: true}
	useCtx(t, &appCtx{cfg: &cfg})
	mk := func(name, title, file string) stremio.Stream {
		st := stremio.Stream{Addon: "A", Name: name, Title: title, URL: "http://x/" + file}
		st.BehaviorHints.Filename = file
		return st
	}
	subs := "🇬🇧 / 🇸🇦 / 🇧🇬 / 🇨🇳 / 🇨🇿 / 🇩🇰 / 🇩🇪 / 🇬🇷 / 💃 / 🇪🇸 / 🇪🇪 / 🇫🇮 / 🇫🇷 / 🇮🇱 / 🇮🇳 / 🇭🇺"
	for _, c := range []struct {
		show              string
		prev, want, other stremio.Stream
	}{
		{"Silo",
			mk("[TB+] ComeTorz 1080p \nSilo.S02E10.mkv \n🇬🇧 Subs / "+subs, "", "Silo.S02E10.Into.the.Fire.1080p.ATVP.WEB-DL.DDP5.1.H.264-NTb.mkv"),
			mk("[TB+] ComeTorz 1080p \nSilo.S03E01.mkv \n🇬🇧 Subs / 🇬🇧 / 🇵🇱", "", "Silo.S03E01.PLSUB.1080p.ATVP.WEB-DL.DDPA5.1.H.264-NTb.mkv"),
			mk("[TB+] ComeTorz 2160p \nSilo.S03E01.mkv \n🇬🇧 Subs / "+subs, "", "Silo.S03E01.Who.Are.You.2160p.ATVP.WEB-DL.DDP5.1.H.265-NTb.mkv")},
		{"Silo",
			mk("[TB+] ComeTorz 1080p \nSilo.S02E10.mkv \n🇬🇧 Subs / "+subs, "", "Silo.S02E10.Into.the.Fire.1080p.ATVP.WEB-DL.DDP5.1.H.264-NTb.mkv"),
			mk("[TB+] Torrentio\n1080p", "Silo S03E01\n"+subs, "Silo S03E01 Who Are You 1080p ATVP WEB-DL DDP5 1 H 264-NTb.mkv"),
			mk("[TB+] Torrentio\n720p", "Silo S03E01", "Silo.S03E01.720p.WEB.H264-GRP.mkv")},
		{"Jujutsu Kaisen",
			mk("[TB+] Torrentio\n1080p", "[Judas] Jujutsu Kaisen (Season 1) [1080p][HEVC x265 10bit][Multi-Subs] (Batch)\nMulti Subs", "[Judas] Jujutsu Kaisen - S02E10.mkv"),
			mk("[TB+] Torrentio\n1080p", "[Judas] Jujutsu Kaisen (Season 2) [1080p][HEVC x265 10bit][Dual-Audio][Multi-Subs] (Batch)\nDubbed / Multi Subs / Dual Audio / 🇬🇧 / 🇷🇺 / 🇮🇹 / 🇵🇹 / 🇪🇸 / 🇲🇽 / 🇫🇷 / 🇩🇪 / 🇸🇦", "[Judas] Jujutsu Kaisen - S03E01v2.mkv"),
			mk("[TB+] Torrentio\n1080p", "[EMBER] Jujutsu Kaisen\nDubbed / Dual Audio", "S03E01-Hidden Inventory [9F191130].mkv")},
	} {
		aired := "2020-01-01T00:00:00.000Z"
		last := stremio.Video{ID: "tt7:2:10", Season: 2, Episode: 10, Released: aired}
		first := stremio.Video{ID: "tt7:3:1", Season: 3, Episode: 1, Released: aired}
		q := &stremio.EpQueue{Show: stremio.Meta{ID: "tt7", Name: c.show, Type: "series"}, Season: 2,
			Episodes: []stremio.Video{last}, All: []stremio.Video{last, first}}
		target, _ := queueTarget(q, true)
		st, why := pickWhy([]stremio.Stream{c.other, c.want}, playRequest(target, c.prev, 0), cfg)
		if st.URL != c.want.URL {
			t.Errorf("got %q (%s), want %q", st.BehaviorHints.Filename, why, c.want.BehaviorHints.Filename)
		}
	}
}

func TestRunnersUp(t *testing.T) {
	cfg := store.Config{RetryLoads: true}
	mk := func(url, file string) stremio.Stream {
		st := stremio.Stream{Addon: "A", Name: "1080p", URL: "http://x/" + url}
		st.BehaviorHints.Filename = file
		return st
	}
	streams := []stremio.Stream{
		mk("1", "Show.S01E02.1080p.WEB.h264-GRP.mkv"),
		mk("2", "Show.S01E02.1080p.WEB.h264-GRP.mkv"), // the same file elsewhere
		mk("3", "Show.S01E02.ITA.1080p.WEB.h264-GRP.mkv"),
		mk("4", "Show.S01E02.720p.WEB.h264-ABC.mkv"),
		mk("5", "Show.S01E02.1080p.WEB.h264-ABC.mkv"),
		mk("6", "Show.S01E02.480p.WEB.h264-ABC.mkv"),
	}
	prev := player.PlayRequest{Release: "Show.S01E01.1080p.WEB.h264-GRP.mkv"}
	st, _ := pickWhy(streams, prev, cfg)
	var got []string
	for _, o := range append([]stremio.Stream{st}, runnersUp(streams, st, prev, cfg)...) {
		got = append(got, strings.TrimPrefix(o.URL, "http://x/"))
	}
	if strings.Join(got, "") != "154" {
		t.Errorf("tried in order %v, want 1 5 4", got)
	}
	if len(streams) != 6 || streams[1].URL != "http://x/2" {
		t.Error("the list itself was changed")
	}
	if more := runnersUp(streams[:3], st, prev, cfg); len(more) != 0 {
		t.Errorf("offered another variant: %v", more)
	}
}

// One bad link doesn't leave the rest of the season on its stand-in's version.
func TestNextGoesByThePickNotItsStandIn(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{}})
	mk := func(ep, res string) stremio.Stream {
		st := stream("A", res, "a|"+res)
		st.URL = "http://x/" + ep + res
		st.BehaviorHints.Filename = "Show.S01" + ep + "." + res + ".WEB.h264-GRP.mkv"
		return st
	}
	m := autoPickMsg{pick: mk("E02", "1080p"), others: []stremio.Stream{mk("E02", "720p")}}
	played := m.request().Others[0]
	if played.URL != "http://x/E02720p" {
		t.Fatalf("stand-in is %s", played.URL)
	}
	st, why := pickWhy([]stremio.Stream{mk("E03", "720p"), mk("E03", "1080p")}, played, *ctx.cfg)
	if st.Name != "1080p" {
		t.Errorf("after a 720p stand-in picked %q %s, want 1080p", st.Name, why)
	}
}
