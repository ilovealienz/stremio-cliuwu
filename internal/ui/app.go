package ui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/download"
	"stremio-cliuwu/internal/player"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// ── Shared context ────────────────────────────────────────────────────────────

// appCtx is the small pile of state every screen needs. A package-level
// pointer beats threading five fields through every constructor.
type appCtx struct {
	cfg        *store.Config
	refs       stremio.AddonList
	addons     []stremio.Addon
	player     *player.Player
	downloader *download.Downloader
	prog       *tea.Program

	loading bool // manifests still being fetched
}

var ctx *appCtx

// StreamAddons returns addons that can actually serve streams.
func (c *appCtx) StreamAddons() []stremio.Addon {
	var out []stremio.Addon
	for _, a := range c.addons {
		if a.Err == nil && a.HasStreams() {
			out = append(out, a)
		}
	}
	return out
}

// ── Screen interface ──────────────────────────────────────────────────────────

type screen interface {
	Init() tea.Cmd
	Update(tea.Msg) (screen, tea.Cmd)
	View() string
	Title() string  // breadcrumb
	Footer() string // key hints
	SetSize(w, h int)
	Typing() bool // suppress global single-key bindings
}

// backHandler lets a screen consume the global back key for its own internal
// navigation instead of being popped off the stack.
type backHandler interface {
	HandleBack() bool
}

// baseScreen supplies the boring half of the interface.
type baseScreen struct{ w, h int }

func (b *baseScreen) SetSize(w, h int) { b.w, b.h = w, h }

func (b *baseScreen) Typing() bool { return false }

func (b *baseScreen) Footer() string { return "" }

// ── Navigation messages ───────────────────────────────────────────────────────

type pushMsg struct{ s screen }

type popMsg struct{ n int }

type popRootMsg struct{}

type replaceMsg struct{ s screen }

type toastMsg struct {
	text  string
	isErr bool
}

type toastExpireMsg struct{ at time.Time }

type reloadAddonsMsg struct{}

// addonsReloadedMsg brings a finished reload back to the UI goroutine.
type addonsReloadedMsg struct {
	gen    int
	refs   stremio.AddonList
	addons []stremio.Addon
}

// themeChangedMsg forces every screen to re-render its rows.
//
// Screens bake styled text into Item.Label when they build their list, so
// swapping the accent styles doesn't touch strings that were rendered
// earlier — the menu would keep its old colour until you navigated away and
// back. Section headers updated immediately because those are rendered live
// in the row painter, which is what made the inconsistency visible.
type themeChangedMsg struct{}

// addonsReadyMsg carries the manifests once the background fetch is done.
type addonsReadyMsg struct{ Addons []stremio.Addon }

func themeChanged() tea.Cmd { return func() tea.Msg { return themeChangedMsg{} } }

// rebuildable is any screen that can regenerate its rows on demand.
type rebuildable interface{ rebuild() }

// resumable is any screen with a load that can stall while buried.
type resumable interface{ resume() tea.Cmd }

// resyncable is any screen with an info panel to refresh.
type resyncable interface{ syncInfo() tea.Cmd }

func push(s screen) tea.Cmd { return func() tea.Msg { return pushMsg{s} } }

func pop() tea.Cmd { return func() tea.Msg { return popMsg{1} } }

func popRoot() tea.Cmd { return func() tea.Msg { return popRootMsg{} } }

func replaceTop(s screen) tea.Cmd { return func() tea.Msg { return replaceMsg{s} } }

func toast(s string) tea.Cmd { return func() tea.Msg { return toastMsg{text: s} } }

// playerStateCmd refreshes the player bar from a screen.
//
// Player methods called from the UI must not emit directly — Send blocks when
// invoked from inside Update. Returning a command hands the message to the
// runtime, which delivers it once the current update has finished.
func playerStateCmd() tea.Cmd {
	return func() tea.Msg { return player.StateMsg{State: ctx.player.State()} }
}

func toastErr(s string) tea.Cmd { return func() tea.Msg { return toastMsg{text: s, isErr: true} } }

// ── Root model ────────────────────────────────────────────────────────────────

type app struct {
	stack  []screen
	w, h   int
	pstate player.State

	toastText string
	toastErr  bool
	toastAt   time.Time

	autoOffAt time.Time // autoplay was turned off; shown in red for a moment

	startup func() tea.Cmd

	reloadGen int  // so an older reload finishing late is dropped
	reloaded  bool // one has finished
}

func newApp(root screen) *app { return &app{stack: []screen{root}} }

// startup runs once the addons are loaded: used to jump straight to a search
// or a catalog from the command line, both of which need them.
func (a *app) setStartup(f func() tea.Cmd) { a.startup = f }

func (a *app) top() screen { return a.stack[len(a.stack)-1] }

func (a *app) Init() tea.Cmd { return a.top().Init() }

// awayFor without a key counts as having been away. Not every terminal tells
// when it gets focus.
const awayFor = 5 * time.Minute

func (a *app) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch m := msg.(type) {
	case tea.FocusMsg:
		return a, a.cameBack()
	case tea.KeyMsg:
		// Letters that arrive together, typed fast or over a slow link, are
		// text: "up" isn't the up key. Pasted text is never taken for a key.
		if m.Type == tea.KeyRunes && len(m.Runes) > 1 && a.top().Typing() {
			m.Paste = true
			msg = m
		}
		now := time.Now()
		was := time.Unix(0, lastInput.Swap(now.UnixNano()))
		if d := now.Sub(was); d < 0 || d > awayFor {
			// The key first: it was meant for the rows as they were.
			next, cmd := a.update(msg)
			return next, tea.Batch(cmd, a.cameBack())
		}
	}
	return a.update(msg)
}

// cameBack catches up after hours away: dates have moved on, and another
// device may have been used.
func (a *app) cameBack() tea.Cmd {
	if ctx.loading {
		return nil // just started
	}
	return tea.Batch(a.refreshTop(), pullCmd())
}

func (a *app) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch m := msg.(type) {

	case tea.WindowSizeMsg:
		a.w, a.h = m.Width, m.Height
		a.resize()
		// Screens may need to react — the info pane opens itself on a wide
		// enough terminal and then wants meta for the highlighted row.
		next, cmd := a.top().Update(msg)
		a.stack[len(a.stack)-1] = next
		return a, cmd

	case player.StateMsg:
		a.pstate = m.State
		a.resize()
		// Fall through to the top screen as well: episode lists and the main
		// menu redraw their progress readouts off this.
		next, cmd := a.top().Update(msg)
		a.stack[len(a.stack)-1] = next
		return a, cmd

	case player.NoticeMsg:
		return a, toast(m.Text)

	case installedMsg:
		next, cmd := a.top().Update(msg)
		a.stack[len(a.stack)-1] = next
		return a, tea.Batch(cmd, installedToast(m))

	case download.TickMsg:
		next, cmd := a.top().Update(msg)
		a.stack[len(a.stack)-1] = next
		a.resize()
		return a, cmd

	case download.DoneMsg:
		if m.Err != nil {
			return a, toastErr("download failed — " + m.Err.Error())
		}
		return a, toast("downloaded " + m.Label)

	case player.PrefetchNextMsg:
		// Something's already lined up — don't pull the rug out from under a
		// decision that's been made.
		if ctx.player.Queued() != nil {
			return a, nil
		}
		return a, a.next(a.asShown(m.Prev), true)

	case player.EpisodeEndedMsg:
		if ctx.player.Queued() != nil {
			return a, nil
		}
		return a, a.next(a.asShown(m.Prev), false)

	case autoPickMsg:
		return a, a.autoPicked(m)

	case player.ErrorClipMsg:
		id := m.Prev.FetchID
		if id == "" {
			id = m.Prev.VideoID
		}
		stremio.InvalidateStreams(id) // so the list asks the addons again
		return a, toastErr("that was an addon error clip (not cached or removed) — pick another stream")

	case player.ErrMsg:
		if m.Err != nil {
			return a, toastErr(m.Err.Error())
		}
		return a, nil

	case toastMsg:
		a.toastText, a.toastErr, a.toastAt = m.text, m.isErr, time.Now()
		at := a.toastAt
		a.resize()
		return a, tea.Tick(4*time.Second, func(time.Time) tea.Msg {
			return toastExpireMsg{at: at}
		})

	case toastExpireMsg:
		if m.at.Equal(a.toastAt) {
			a.toastText = ""
			a.resize()
		}
		return a, nil

	case autoplayChangedMsg:
		a.autoOffAt = time.Time{}
		if !ctx.cfg.Autoplay {
			a.autoOffAt = time.Now()
			at := a.autoOffAt
			return a, tea.Tick(autoOffShown, func(time.Time) tea.Msg { return autoplayOffExpireMsg{at: at} })
		}
		return a, nil

	case autoplayOffExpireMsg:
		if m.at.Equal(a.autoOffAt) {
			a.autoOffAt = time.Time{}
		}
		return a, nil

	case pushMsg:
		m.s.SetSize(a.w, a.bodyHeight())
		a.stack = append(a.stack, m.s)
		return a, m.s.Init()

	case popMsg:
		for i := 0; i < m.n && len(a.stack) > 1; i++ {
			// Cleared, not just sliced off. Shrinking a slice leaves the
			// element in the backing array, so a popped catalog screen keeps
			// its metas, its info pane and its poster state reachable until
			// something happens to be pushed into that slot.
			a.stack[len(a.stack)-1] = nil
			a.stack = a.stack[:len(a.stack)-1]
		}
		a.resize()
		return a, tea.Batch(a.returnToTop(), pullCmd())

	case popRootMsg:
		clear(a.stack[1:])
		a.stack = a.stack[:1]
		a.resize()
		return a, tea.Batch(a.returnToTop(), pullCmd())

	case pulledMsg:
		return a, a.refreshTop()

	case signedOutMsg:
		return a, tea.Batch(a.refreshTop(), toast("signed out · this account's titles removed"))

	case syncedMsg:
		syncing.Store(false)
		if m.err != nil {
			return a, tea.Batch(a.refreshTop(), toastErr("stremio: "+m.err.Error()))
		}
		return a, tea.Batch(a.refreshTop(), toast(fmt.Sprintf("synced · %d in, %d out", m.in, m.out)))

	case uploadAskMsg:
		return a, tea.Batch(a.refreshTop(), askUpload(m.titles, m.key))

	case replaceMsg:
		m.s.SetSize(a.w, a.bodyHeight())
		a.stack[len(a.stack)-1] = m.s
		return a, m.s.Init()

	case addonsReadyMsg:
		if !a.reloaded { // it has newer addons than this
			ctx.addons = m.Addons
		}
		ctx.loading = false
		for _, sc := range a.stack {
			if r, ok := sc.(rebuildable); ok {
				r.rebuild()
			}
		}
		// Delegated as well as broadcast: anything that tried to fetch before
		// the addons existed got nothing back, and needs telling to try again.
		next, cmd := a.top().Update(msg)
		a.stack[len(a.stack)-1] = next
		if a.startup != nil {
			cmd = tea.Batch(cmd, a.startup())
			a.startup = nil
		}
		return a, cmd

	case linkMsg, linkPollMsg, linkReadMsg, signedInMsg:
		// The sign-in goes on under help or a prompt.
		for i, sc := range a.stack {
			if as, ok := sc.(*accountScreen); ok {
				next, cmd := as.Update(msg)
				a.stack[i] = next
				return a, cmd
			}
		}
		return a, nil

	case profilesMsg, profileOpenedMsg:
		for i, sc := range a.stack {
			if ps, ok := sc.(*profilesScreen); ok {
				next, cmd := ps.Update(msg)
				a.stack[i] = next
				return a, cmd
			}
		}
		if m, ok := msg.(profileOpenedMsg); ok && m.err == nil {
			account.EndProfile(m.s) // left before it opened
		}
		return a, nil

	case signedInAsMsg:
		// Help or a prompt can be on top of the screens that are done.
		a.stack = slices.DeleteFunc(a.stack, func(sc screen) bool {
			switch sc.(type) {
			case *profilesScreen, *accountScreen:
				return true
			}
			return false
		})
		a.resize()
		return a, tea.Batch(a.refreshTop(), toast(m.text), syncProfile(m.first))

	case themeChangedMsg:
		for _, sc := range a.stack {
			if r, ok := sc.(rebuildable); ok {
				r.rebuild()
			}
		}
		return a, nil

	case reloadAddonsMsg:
		// Off the UI goroutine: fetching every manifest takes seconds.
		a.reloadGen++
		gen := a.reloadGen
		return a, func() tea.Msg {
			refs := store.LoadAddonRefs()
			return addonsReloadedMsg{gen: gen, refs: refs, addons: store.LoadAddons(refs)}
		}

	case addonsReloadedMsg:
		if m.gen != a.reloadGen {
			return a, nil
		}
		a.reloaded = true
		ctx.refs, ctx.addons = m.refs, m.addons
		metaAddons.Store(&m.addons)
		account.AddonsChanged()
		// An edited addon url or a newly enabled addon should be asked straight away.
		// So should one put back, for details nobody had while it was gone.
		stremio.ClearCaches()
		for _, sc := range a.stack {
			if r, ok := sc.(rebuildable); ok {
				r.rebuild()
			}
		}
		return a, nil

	case tea.KeyMsg:
		if cmd, handled := a.globalKey(m); handled {
			return a, cmd
		}
	}

	next, cmd := a.top().Update(msg)
	a.stack[len(a.stack)-1] = next
	return a, cmd
}

// globalHints are the keys that work on every screen, listed in the overlay
// because the footer only mentions them when they apply.
func (a *app) globalHints() [][2]string {
	out := [][2]string{{"?", "this list"}, {"ctrl+q", "quit"}}
	if a.pstate.Alive {
		out = append(out,
			[2]string{"S", "subtitles"},
			[2]string{"X", "stop mpv"})
	}
	return out
}

func (a *app) globalKey(k tea.KeyMsg) (tea.Cmd, bool) {
	if k.String() == "ctrl+c" {
		return tea.Quit, true
	}
	if a.top().Typing() {
		return nil, false
	}

	switch k.String() {
	case "b":
		// Back, from anywhere. Typing() above keeps this out of text fields.
		//
		// A screen with its own internal hierarchy — the folder browser — gets
		// first refusal, so `b` walks up a directory before leaving.
		if bh, ok := a.top().(backHandler); ok && bh.HandleBack() {
			return nil, true
		}
		if len(a.stack) > 1 {
			return pop(), true
		}
	case "?":
		// Snapshotted before the push: the overlay's own footer calls
		// keyHint, which would otherwise replace the list it is meant to be
		// showing.
		if _, already := a.top().(*keysScreen); already {
			return nil, false
		}
		// Globals the screen already lists are not repeated: the menu names
		// ctrl+q itself, being the one place quitting is the obvious thing
		// to do.
		keys := append([][2]string{}, footerKeys...)
		seen := map[string]bool{}
		for _, p := range keys {
			seen[p[0]] = true
		}
		for _, p := range a.globalHints() {
			if !seen[p[0]] {
				keys = append(keys, p)
			}
		}
		return push(newKeysScreen(a.top().Title(), keys)), true

	case "ctrl+q":
		if c, ok := a.top().(*confirmScreen); ok && c.title == "quit" {
			return nil, true // asked already
		}
		return quitCmd(), true
	// Pause and seek are deliberately absent: mpv already owns those, and
	// having two sets of bindings for the same thing just invites drift.
	case "X":
		if a.pstate.Alive {
			return ctx.player.Stop(), true
		}
	case "S":
		// Global on purpose: you realise you want subtitles a minute into an
		// episode, by which point the stream list is several screens back.
		if _, open := a.top().(*subsScreen); open {
			return nil, false
		}
		if now := ctx.player.Now(); now != nil {
			return push(newSubsScreen(now.Label, stremio.SubsQuery{
				MediaType: now.MediaType,
				VideoID:   now.VideoID,
				Hash:      now.VideoHash,
				Size:      now.VideoSize,
				Filename:  now.Filename,
			}, now.Subs)), true
		}
	}
	return nil, false
}

// asShown takes the filter and addon tab from the list of the episode that's
// playing, when it's open: autoplay goes by what you see, not by what was set
// when the stream was opened.
func (a *app) asShown(prev player.PlayRequest) player.PlayRequest {
	if cur, ok := a.top().(*streamScreen); ok && cur.loaded && cur.target.VideoID == prev.VideoID {
		prev.Filter, prev.AddonTab = cur.list.Query(), cur.providerFilter()
	}
	return prev
}

// next is autoplay's pick when it's on, otherwise the next episode's list.
// patient is for a prefetch, when there's time to wait out failed addons.
func (a *app) next(prev player.PlayRequest, patient bool) tea.Cmd {
	if ctx.cfg.Autoplay {
		if cmd := autoFetch(prev, patient); cmd != nil {
			return cmd
		}
	}
	return a.advanceTo(prev, "next up — ")
}

// advanceTo moves on to the next episode.
//
// It only takes over the screen if you're already sitting on the stream list
// for the episode that just played — otherwise you'd get yanked out of the
// menu, or out of a completely different show, mid-browse. When you're
// elsewhere the streams are fetched in the background instead, so they're
// warm when you do go looking, and the menu's "next up" entry points at them.
func (a *app) advanceTo(prev player.PlayRequest, prefix string) tea.Cmd {
	t, ok := nextTarget(prev.Queue)
	if !ok {
		return toast("finished — " + prev.Label)
	}

	if cur, isStreams := a.top().(*streamScreen); isStreams && cur.target.VideoID == prev.VideoID {
		return tea.Sequence(
			toast(prefix+t.Label),
			replaceTop(newStreamScreenFiltered(t, cur.list.Query(), cur.chosen)),
		)
	}

	addons := ctx.StreamAddons()
	go stremio.GetStreams(addons, t.MediaType, t.FetchID()) // warm the cache, don't navigate

	return toast(prefix + t.Label + " · ready when you are")
}

// refreshTop rebuilds whichever screen we've just come back to.
//
// Screens cache their rows, and only the top screen receives messages — so a
// buried screen misses everything that happened while it was buried. The main
// menu is the obvious casualty: it sits at the bottom of the stack from
// startup, so its continue-watching entry stayed frozen at whatever it said
// when the app launched, even though history was being written correctly all
// along.
func (a *app) refreshTop() tea.Cmd {
	if r, ok := a.top().(rebuildable); ok {
		r.rebuild()
	}
	// Panels are refreshed too: a screen that was skipped past on the way in
	// never got to load its own info, and one that sat buried may be showing
	// something stale.
	if r, ok := a.top().(resyncable); ok {
		return r.syncInfo()
	}
	return nil
}

// returnToTop is refreshTop for a screen that was just uncovered, whose load
// may have answered while another screen had the messages.
func (a *app) returnToTop() tea.Cmd {
	if r, ok := a.top().(resumable); ok {
		if cmd := r.resume(); cmd != nil {
			if rb, ok := a.top().(rebuildable); ok {
				rb.rebuild()
			}
			return cmd
		}
	}
	return a.refreshTop()
}

// quitCmd confirms first when something is playing, since quitting takes mpv
// with it under the default settings, and when downloads are still running,
// since the queue lives in this process and goes with it.
func quitCmd() tea.Cmd {
	playing := ctx.player.State().Alive
	pending := 0
	if ctx.downloader != nil {
		pending = ctx.downloader.Pending()
	}

	if !playing && pending == 0 {
		return tea.Quit
	}

	var msg, noLabel string
	switch {
	case playing && pending > 0:
		// The part files survive, so this is interrupted rather than lost.
		msg = fmt.Sprintf("stop watching and quit? %s still downloading.", plural(pending, "file"))
		noLabel = "keep watching"
		if !ctx.cfg.CloseMpvOnExit {
			msg = fmt.Sprintf("quit? mpv keeps playing, but %s still downloading.", plural(pending, "file"))
			noLabel = "stay"
		}
	case pending > 0:
		msg = fmt.Sprintf("quit? %s still downloading — enter on the downloads screen resumes them.", plural(pending, "file"))
		noLabel = "stay"
	default:
		msg = "stop watching and quit?"
		noLabel = "keep watching"
		if !ctx.cfg.CloseMpvOnExit {
			msg = "quit? mpv will keep playing."
			noLabel = "stay"
		}
	}

	return push(newChoice("quit", msg, "quit", noLabel,
		func() tea.Cmd { return tea.Quit },
		nil,
	))
}

// ── Layout ────────────────────────────────────────────────────────────────────

// chromeLayout decides what fits.
//
// The body used to be floored at 3 rows, which meant View emitted more lines
// than the terminal had on a short window: the alt screen scrolled and the
// header disappeared off the top with no way back. Nothing can be floored —
// if the space isn't there, something has to go.
type chromeLayout struct {
	compact      bool // title only, no rules or blank line
	showRule     bool // divider above the footer
	showToast    bool
	showPlayer   bool
	showDownload bool
	body         int
}

func (c chromeLayout) headerLines() int {
	if c.compact {
		return 1
	}
	return 4 // rule, title, rule, blank
}

func (c chromeLayout) footerLines() int {
	n := 1 // key hints
	if c.showRule {
		n++
	}
	if c.showToast {
		n++
	}
	if c.showPlayer {
		n += 2 // now-playing line + progress bar
	}
	if c.showDownload {
		n++
	}
	return n
}

// chrome drops decoration until the body has at least one row, in order of
// what's least painful to lose.
func (a *app) chrome() chromeLayout {
	c := chromeLayout{
		showRule:     true,
		showToast:    a.toastText != "",
		showPlayer:   a.pstate.Alive,
		showDownload: ctx != nil && ctx.downloader != nil && ctx.downloader.Pending() > 0,
	}

	for range 5 {
		if a.h >= c.headerLines()+c.footerLines()+1 {
			break
		}
		switch {
		case c.showDownload:
			c.showDownload = false
		case c.showPlayer:
			c.showPlayer = false
		case c.showToast:
			c.showToast = false
		case !c.compact:
			c.compact = true
		case c.showRule:
			c.showRule = false
		}
	}

	c.body = max(1, a.h-c.headerLines()-c.footerLines())
	return c
}

func (a *app) bodyHeight() int { return a.chrome().body }

func (a *app) resize() {
	bh := a.bodyHeight()
	for _, s := range a.stack {
		s.SetSize(a.w, bh)
	}
}

func (a *app) View() string {
	if a.w == 0 {
		return "\n  starting…\n"
	}

	c := a.chrome()
	var b strings.Builder

	// Header
	crumbs := []string{stBrand.Render("stremio-cli") + stTitle.Render("uwu")}
	for _, s := range a.stack[1:] {
		if t := s.Title(); t != "" {
			crumbs = append(crumbs, stTitle.Render(t))
		}
	}
	title := " " + strings.Join(crumbs, stCrumb.Render(" › "))

	if c.compact {
		b.WriteString(clamp(title, a.w) + "\n")
	} else {
		bar := stRule.Render(strings.Repeat("▓", a.w))
		b.WriteString(bar + "\n" + clamp(title, a.w) + "\n" + bar + "\n\n")
	}

	// Body, padded to exactly c.body lines
	lines := strings.Split(a.top().View(), "\n")
	if len(lines) > c.body {
		lines = lines[:c.body]
	}
	b.WriteString(strings.Join(lines, "\n"))
	b.WriteString(strings.Repeat("\n", c.body-len(lines)+1))

	// Footer
	if c.showRule {
		b.WriteString(rule(a.w) + "\n")
	}

	hints := a.top().Footer()
	if a.pstate.Alive {
		hints += keyHintMore([2]string{"S", "subtitles"}, [2]string{"X", "stop mpv"})
	}

	// Last on the line, after the globals, so it sits in the same place on
	// every screen. The overlay itself says "? close" instead.
	if _, onKeys := a.top().(*keysScreen); !onKeys {
		hints += keyHintMore([2]string{"?", "keys"})
	}
	b.WriteString(alignRight(hints, a.autoplayTag(time.Now()), a.w))

	if c.showToast {
		st := stToast
		if a.toastErr {
			st = stErr
		}
		b.WriteString("\n " + clamp(st.Render(a.toastText), a.w-1))
	}

	if c.showDownload {
		b.WriteString("\n" + a.downloadBar())
	}
	if c.showPlayer {
		b.WriteString("\n" + a.playerBar())
	}
	return dropColour(b.String())
}

// downloadBar is a single line: enough to know something's happening and
// roughly how far along, without leaving the screen you're on.
func (a *app) downloadBar() string {
	d, ok := ctx.downloader.Active()
	if !ok {
		return " " + stHint.Render(fmt.Sprintf("%d download(s) queued", ctx.downloader.Pending()))
	}

	right := fmt.Sprintf("%s / %s", download.FmtBytes(d.Done), download.FmtBytes(d.Total))
	if d.Speed > 0 {
		right += "  " + download.FmtBytes(d.Speed) + "/s"
	}
	if n := ctx.downloader.Pending(); n > 1 {
		right = fmt.Sprintf("+%d  ", n-1) + right
	}

	left := " " + stKey.Render("↓") + " " + stSelected.Render(d.Label)
	pad := a.w - lipgloss.Width(left) - lipgloss.Width(right) - 1
	if pad < 1 {
		left = clamp(left, a.w-lipgloss.Width(right)-2)
		pad = max(1, a.w-lipgloss.Width(left)-lipgloss.Width(right)-1)
	}
	return left + strings.Repeat(" ", pad) + stSub.Render(right) + cReset
}

func (a *app) playerBar() string {
	s := a.pstate

	glyph := stBarFill.Render("▶")
	switch {
	case s.Loading:
		glyph = stWarn.Render("◌")
	case s.Buffering:
		glyph = stWarn.Render("⣾")
	case s.Paused:
		glyph = stWarn.Render("❚❚")
	}

	label := s.Label
	if label == "" {
		label = s.Title
	}

	right := progressGlyph(s.Pos, s.Duration)
	frac := s.Frac()
	if s.ErrorClip {
		// Its own length, not the episode's progress.
		right, frac = stWarn.Render("addon error clip"), 0
	}
	if s.QueueLen > 1 {
		right = stHint.Render(itoa(s.QueuePos)+"/"+itoa(s.QueueLen)) + "  " + right
	}
	if s.NextLabel != "" {
		right += "   " + stKey.Render("next: ") + stSub.Render(s.NextLabel)
	}

	left := " " + glyph + " " + stSelected.Render(label)
	pad := a.w - lipgloss.Width(left) - lipgloss.Width(right) - 1
	if pad < 1 {
		left = clamp(left, a.w-lipgloss.Width(right)-2)
		pad = max(1, a.w-lipgloss.Width(left)-lipgloss.Width(right)-1)
	}

	line := left + strings.Repeat(" ", pad) + stSub.Render(right)
	return line + "\n" + progressBar(frac, a.w)
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var buf [20]byte
	p := len(buf)
	for i > 0 {
		p--
		buf[p] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		p--
		buf[p] = '-'
	}
	return string(buf[p:])
}
