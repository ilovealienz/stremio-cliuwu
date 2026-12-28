package ui

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/player"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// autoPickMsg carries autoplay's pick for the next episode, made off the UI
// loop: reading every release name takes a while on a long list.
type autoPickMsg struct {
	prev   player.PlayRequest
	target store.StreamTarget
	pick   stremio.Stream
	others []stremio.Stream // to try next if the pick doesn't load
	why    string           // no pick because of this; "" when there is one
}

// autoFetch loads the streams for the episode after prev, retrying like the
// stream list does when every addon failed. A patient fetch, made while the
// current episode still has a while to go, also retries failed addons when
// other streams came back: the one that failed may be the one the last
// episode played from.
func autoFetch(prev player.PlayRequest, patient bool) tea.Cmd {
	t, ok := nextTarget(prev.Queue)
	if !ok {
		return nil
	}
	addons := ctx.StreamAddons()
	cfg := *ctx.cfg
	return func() tea.Msg {
		streams, failed := stremio.GetStreams(addons, t.MediaType, t.FetchID())
		for _, d := range streamRetryDelays {
			if failed == 0 || !patient && hasPlayable(streams) {
				break
			}
			time.Sleep(d)
			retry := stremio.RetryStreams
			if !hasPlayable(streams) {
				retry = stremio.RetryAllStreams
			}
			streams, failed = retry(addons, t.MediaType, t.FetchID())
		}
		st, why := pickWhy(streams, prev, cfg)
		m := autoPickMsg{prev: prev, target: t, pick: st, why: why}
		if why == "" && cfg.RetryLoads {
			m.others = runnersUp(streams, st, prev, cfg)
		}
		return m
	}
}

// runnersUp is what autoplay would pick with st gone, and again with that
// gone. Copies of a file already tried are left out: they'd fail alike.
func runnersUp(streams []stremio.Stream, st stremio.Stream, prev player.PlayRequest, cfg store.Config) []stremio.Stream {
	var out []stremio.Stream
	for len(out) < 2 {
		name := stremio.ReleaseName(st)
		streams = slices.DeleteFunc(slices.Clone(streams), func(o stremio.Stream) bool {
			return o.URL == st.URL || name != "" && stremio.ReleaseName(o) == name
		})
		var why string
		if st, why = pickWhy(streams, prev, cfg); why != "" {
			break
		}
		out = append(out, st)
	}
	return out
}

func hasPlayable(streams []stremio.Stream) bool {
	for _, st := range streams {
		if st.URL != "" {
			return true
		}
	}
	return false
}

// pickStream chooses the next episode's stream the way prev was chosen. The
// addon tab and filter narrow the list first; a tab or filter that matches
// nothing means no pick, so the list opens.
//
// A stream flagged not cached is never picked. The rest follows Sonarr:
// candidates are the streams at least as cached as the top stream, those
// sharing prev's bingeGroup first.
// Releases that name another episode, or are a special or a batch when prev
// wasn't, are dropped. The rest are compared field by field in order
// (variant and language, the same show, the same title words, resolution,
// HDR, group, source and service, codec, audio) and the first difference
// decides. A tie goes to the same addon, then the most alike name, then the
// nearer size, then list order. A different variant, like audio description, a dub or another
// language, is never autoplayed.
func pickStream(streams []stremio.Stream, prev player.PlayRequest, cfg store.Config) (stremio.Stream, bool) {
	st, why := pickWhy(streams, prev, cfg)
	return st, why == ""
}

// pickWhy is pickStream with the reason there's no pick, "" when there is.
func pickWhy(streams []stremio.Stream, prev player.PlayRequest, cfg store.Config) (stremio.Stream, string) {
	var cands []stremio.Stream
	for _, st := range streams {
		if st.URL != "" && !stremio.StreamBlocked(st, cfg.Blocked) {
			cands = append(cands, st)
		}
	}
	cands = stremio.SortStreams(cands, cfg.PreferredQuality, cfg.CachedFirst)

	keep := func(match func(stremio.Stream) bool) {
		var out []stremio.Stream
		for _, st := range cands {
			if match(st) {
				out = append(out, st)
			}
		}
		cands = out
	}
	if len(cands) == 0 {
		return stremio.Stream{}, "no streams"
	}
	if prev.AddonTab != "" {
		keep(func(st stremio.Stream) bool { return st.Addon == prev.AddonTab })
		if len(cands) == 0 {
			return stremio.Stream{}, "nothing from " + prev.AddonTab
		}
	}
	if q := strings.ToLower(strings.TrimSpace(prev.Filter)); q != "" {
		keep(func(st stremio.Stream) bool {
			return strings.Contains(strings.ToLower(stripANSI(FmtStream(st))), q)
		})
		if len(cands) == 0 {
			return stremio.Stream{}, "nothing matches " + strconv.Quote(prev.Filter)
		}
	}
	// Addons sometimes answer with other episodes: another week of a daily
	// show, or a mislabelled file. A name that says which episode it is
	// has to say this one.
	nextTitle := ""
	if nq, ok := prev.Queue.Next(cfg.NextSeason); ok {
		v, was := nq.Episodes[nq.Index], prev.Queue.Episodes[prev.Queue.Index]
		nextTitle = v.Title
		aired, _ := stremio.ParseRelease(v.Released) // OMDb sends a plain date
		extra := stremio.Extra(prev.Release)
		file := stremio.NamesFile(prev.Release)
		keep(func(st stremio.Stream) bool {
			name := stremio.ReleaseName(st)
			if file && name == prev.Release {
				return false // the file that just played
			}
			return !otherEpisode(name, v, was, aired) && (extra || !stremio.Extra(name))
		})
	}
	if len(cands) == 0 {
		return stremio.Stream{}, "only other episodes or batches"
	}
	// One flagged not cached plays the addon's "downloading" clip instead.
	all := cands
	keep(func(st stremio.Stream) bool { return stremio.StreamCached(st) >= 0 })
	if len(cands) == 0 {
		return stremio.Stream{}, "your version isn't cached yet"
	}

	var group []stremio.Stream
	if g := prev.BingeGroup; g != "" {
		for _, st := range cands {
			if st.BehaviorHints.BingeGroup == g {
				group = append(group, st)
			}
		}
	}
	top := stremio.StreamCached(cands[0])
	cached := func(st stremio.Stream) bool { return stremio.StreamCached(st) >= top }
	keep(cached)
	n := 0
	for _, st := range group {
		if cached(st) {
			group[n] = st
			n++
		}
	}
	group = group[:n]
	if prev.Release == "" {
		if len(group) > 0 {
			return group[0], ""
		}
		return cands[0], ""
	}

	// Episode titles are part of release names; they mustn't read as tags.
	show, original := "", ""
	if prev.Queue != nil {
		show = prev.Queue.Show.Name
		if prev.Queue.Show.Source == "anime" {
			original = "jp" // Japanese audio is the original, tagged or not
		}
	}
	parsed := map[string]stremio.ReleaseInfo{} // each stream is read once, by URL
	parse := func(st stremio.Stream) stremio.ReleaseInfo {
		if r, ok := parsed[st.URL]; ok {
			return r
		}
		r := stremio.ParseReleaseNameTitled(stremio.ReleaseName(st), show, nextTitle).
			WithLangs(stremio.FlagLangs(st.Name + "\n" + st.Title + "\n" + st.Description)).Original(original)
		parsed[st.URL] = r
		return r
	}
	want := stremio.ParseReleaseNameTitled(prev.Release, show, epTitle(prev.Queue, 0)).WithLangs(prev.Langs).Original(original)
	shape := stremio.NameShape(prev.Release, show, epTitle(prev.Queue, 0))
	alike := map[string]float64{}
	likeness := func(st stremio.Stream) float64 {
		if l, ok := alike[st.URL]; ok {
			return l
		}
		l := stremio.ShapeLikeness(shape, stremio.NameShape(stremio.ReleaseName(st), show, nextTitle))
		alike[st.URL] = l
		return l
	}
	// The show as the last release named it, or as the metadata does: Torrentio
	// mixes in other shows' releases from the same group.
	title, showTitle := stremio.TitleWords(prev.Release, epTitle(prev.Queue, 0)), stremio.TitleWords(show)
	keys := map[string][10]bool{}
	key := func(st stremio.Stream) [10]bool {
		if k, ok := keys[st.URL]; ok {
			return k
		}
		m := want.Matches(parse(st))
		t := stremio.TitleWords(stremio.ReleaseName(st), nextTitle)
		same := stremio.SameTitle(title, t) || stremio.SameTitle(showTitle, t)
		k := [10]bool{m[0], same, stremio.EqualTitle(title, t), m[1], m[2], m[3], m[4], m[5], m[6], m[7]}
		keys[st.URL] = k
		return k
	}
	pick := func(pool []stremio.Stream) (stremio.Stream, bool) {
		best, bestKey := pool[0], key(pool[0])
		for _, st := range pool[1:] {
			if k := key(st); better(k, bestKey) || k == bestKey && closer(st, best, prev, likeness) {
				best, bestKey = st, k
			}
		}
		return best, bestKey[0] // false: only a different variant is left
	}

	// The same binge group first. If that only has a different variant, the
	// rest of the list may still have the right one.
	if len(group) > 0 {
		if st, ok := pick(group); ok {
			return st, ""
		}
	}
	if st, ok := pick(cands); ok {
		return st, ""
	}
	for _, st := range all {
		if key(st)[0] {
			return stremio.Stream{}, "your version isn't cached yet"
		}
	}
	return stremio.Stream{}, "only other versions"
}

// epTitle is the title of the episode delta away in q, or "".
func epTitle(q *stremio.EpQueue, delta int) string {
	if nq, ok := q.Step(delta); ok {
		return nq.Episodes[nq.Index].Title
	}
	return ""
}

// closer breaks a tie between two streams that match prev equally well: the
// same addon as last time, as Stremio only binge-plays within one, then the
// name shaped most like the last one, then the nearer size. Otherwise list
// order stands.
func closer(a, b stremio.Stream, prev player.PlayRequest, likeness func(stremio.Stream) float64) bool {
	if prev.Addon != "" && (a.Addon == prev.Addon) != (b.Addon == prev.Addon) {
		return a.Addon == prev.Addon
	}
	if la, lb := likeness(a), likeness(b); la != lb {
		return la > lb
	}
	return sizeStep(stremio.StreamBytes(a), prev.Size) < sizeStep(stremio.StreamBytes(b), prev.Size)
}

// sizeStep is how many 1.5x steps (AIOStreams' size buckets) n is from
// want, so small differences don't override list order. Unknown sizes come
// last; with nothing to compare to, it's a tie.
func sizeStep(n, want int64) int {
	if want <= 0 {
		return 0
	}
	if n <= 0 {
		return math.MaxInt
	}
	return int(math.Abs(math.Round(math.Log(float64(n)/float64(want)) / math.Log(1.5))))
}

// otherEpisode reports whether a release name says it's a different episode
// from v: another number in the same season, one from the season just
// finished up to was, or a date days off its airing. A multi-episode file
// counts only for its first.
func otherEpisode(name string, v, was stremio.Video, aired time.Time) bool {
	if s, first, last, ok := stremio.NameEpisode(name); ok {
		if s == v.Season && (v.Episode != first || last < first) {
			return true
		}
		if s != v.Season && s == was.Season && first <= was.Episode {
			return true
		}
	}
	if d, ok := stremio.NameDate(name); ok && !aired.IsZero() {
		return d.Sub(aired).Abs() > 3*24*time.Hour
	}
	return false
}

// better compares two match lists in order; the first difference decides.
func better(a, b [10]bool) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i]
		}
	}
	return false
}

// request is the pick, with the others behind it.
func (m autoPickMsg) request() player.PlayRequest {
	of := func(st stremio.Stream) player.PlayRequest {
		req := playRequest(m.target, st, 0)
		req.Filter, req.AddonTab = m.prev.Filter, m.prev.AddonTab
		return req
	}
	req := of(m.pick)
	for _, st := range m.others {
		o := of(st)
		// The episode after goes by the pick again, not by its stand-in.
		o.BingeGroup, o.Release, o.Langs, o.Addon, o.Size = req.BingeGroup, req.Release, req.Langs, req.Addon, req.Size
		req.Others = append(req.Others, o)
	}
	return req
}

// autoPicked queues the pick, or falls back to opening the list.
func (a *app) autoPicked(m autoPickMsg) tea.Cmd {
	if !ctx.cfg.Autoplay {
		return nil // turned off while the streams loaded
	}
	if m.why != "" {
		return a.advanceTo(m.prev, "autoplay: "+m.why+" — next up ")
	}
	queued, started := ctx.player.QueueAuto(m.request(), m.prev.VideoID)
	if !queued {
		return nil // something else is lined up, or you cleared it
	}
	note := toast("next: " + m.target.Label + " (auto)")
	if started {
		note = toast("playing " + m.target.Label + " (auto)")
	}

	// Sitting on the list for the episode that's playing: show the next one's,
	// with the pick marked, as "open next episode" does.
	if cur, isStreams := a.top().(*streamScreen); isStreams && cur.target.VideoID == m.prev.VideoID {
		return tea.Sequence(note, playerStateCmd(),
			replaceTop(newStreamScreenFiltered(m.target, cur.list.Query(), cur.chosen)))
	}
	return tea.Batch(note, playerStateCmd())
}

// flipAutoplay toggles the setting; turning it off drops an auto pick.
func flipAutoplay() {
	ctx.cfg.Autoplay = !ctx.cfg.Autoplay
	if !ctx.cfg.Autoplay {
		ctx.player.ClearAuto()
	}
}

// toggleAutoplay flips the setting from the stream list.
func toggleAutoplay() tea.Cmd {
	flipAutoplay()
	store.SaveConfig(*ctx.cfg)
	ctx.player.SetConfig(*ctx.cfg)
	return tea.Batch(autoplayChanged, playerStateCmd())
}

// autoplayChangedMsg tells the app to update the footer tag.
type autoplayChangedMsg struct{}

type autoplayOffExpireMsg struct{ at time.Time }

func autoplayChanged() tea.Msg { return autoplayChangedMsg{} }

// autoOffShown is how long [AUTOPLAY OFF] stays up after turning it off.
const autoOffShown = 3 * time.Second

// autoplayTag is the footer's autoplay state: while on, on the screens it
// applies to or while a show plays; briefly after turning it off.
func (a *app) autoplayTag(now time.Time) string {
	switch {
	case ctx.cfg.Autoplay && (a.onShowScreen() || a.pstate.Alive && a.pstate.QueueLen > 0):
		return good("[AUTOPLAY ON]")
	case !a.autoOffAt.IsZero() && now.Sub(a.autoOffAt) < autoOffShown:
		return bad("[AUTOPLAY OFF]")
	}
	return ""
}

// onShowScreen is whether the top screen is one autoplay applies to.
func (a *app) onShowScreen() bool {
	if len(a.stack) == 0 {
		return false
	}
	switch a.top().(type) {
	case *streamScreen, *seasonScreen, *episodeScreen, *specialsScreen:
		return true
	}
	return false
}
