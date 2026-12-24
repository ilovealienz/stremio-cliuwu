package ui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"stremio-cliuwu/internal/download"
	"stremio-cliuwu/internal/player"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

type menuEntry struct {
	key   string // accelerator, "" for a section label
	label string
	sub   string
	badge string
	head  string // non-empty => section label row
	open  func() tea.Cmd
}

type menuScreen struct {
	moved bool // a key has been pressed, so the cursor is yours
	baseScreen
	list    listModel
	entries []menuEntry
	resume  *store.ContinueItem
	panel   continuePanel
	fetched string // videoID the panel's episode info belongs to
}

func newMenuScreen() *menuScreen {
	s := &menuScreen{list: newList(), panel: newContinuePanel()}
	s.rebuild()
	return s
}

func (s *menuScreen) layout() {
	s.list.SetSize(continuePanelLayout(s.w, &s.panel), s.h)
	s.panel.SetSize(PaneWidth(s.w), s.h)
}

func (s *menuScreen) Init() tea.Cmd { return s.fetchTargetInfo() }

// syncInfo satisfies resyncable, so returning to the menu reloads the panel's
// synopsis. Deleting a history entry changes what w resumes, and without this
// the new target sat there with a title and no summary until something else
// happened to trigger a fetch.
func (s *menuScreen) syncInfo() tea.Cmd {
	if s.panel.epKey != s.fetched {
		s.fetched = "" // the answer went to another screen
	}
	return s.fetchTargetInfo()
}

// fetchTargetInfo loads the synopsis for whatever w would resume, once per
// title. Returns nil when the panel already has the right one, so this can be
// called from anywhere without worrying about repeat requests.
func (s *menuScreen) fetchTargetInfo() tea.Cmd {
	e, ok := s.panel.NextEntry()
	if !ok {
		return nil
	}

	// Same key the panel uses to decide whether a result belongs to what's
	// on screen — if these two disagreed, the fetch would fire and the result
	// would then be rejected as stale.
	key := targetKey(e)
	if key == "" || key == s.fetched {
		return nil
	}

	s.fetched = key
	return FetchTargetInfo(e)
}

func (s *menuScreen) Title() string { return "" }

func (s *menuScreen) Typing() bool { return false }

func (s *menuScreen) SetSize(w, h int) {
	s.baseScreen.SetSize(w, h)
	s.panel.AutoFit(w)
	s.layout()
	cur := s.list.Selected()
	s.rebuild() // the resume row fits itself to the width
	if cur >= 0 {
		s.list.Focus(cur)
	}
}

// menuLabelW is the columns a menu row uses besides its sub: the cursor, key,
// label and gaps, and the list's right margin.
const menuLabelW = 24

// resumeSub is the resume row's text in w columns. The show and episode names
// give way first, so the episode number and progress always show.
func resumeSub(name, ep, title, detail string, w int) string {
	fixed := "   ·   " + detail
	if ep != "" {
		fixed = " · " + ep + fixed
	}
	if w <= 0 { // not sized yet
		out := name
		if ep != "" {
			out += " · " + ep
		}
		if title != "" {
			out += " — " + title
		}
		return out + "   ·   " + detail
	}
	free := w - lipgloss.Width(fixed)
	if title != "" {
		free -= lipgloss.Width(" — ")
	}
	// Short of room the episode title goes first, then the show's name.
	if title != "" && free < 12 {
		title, free = "", free+lipgloss.Width(" — ")
	}
	if free < 6 {
		if ep != "" {
			return ep + "   ·   " + detail
		}
		return detail
	}

	nw, tw := lipgloss.Width(name), lipgloss.Width(title)
	if nw+tw > free {
		// Each gets half, and whatever the other doesn't need.
		half := free / 2
		switch {
		case nw <= half:
			tw = free - nw
		case tw <= half:
			nw = free - tw
		default:
			nw, tw = half, free-half
		}
	}
	out := ellipsize(name, nw)
	if ep != "" {
		out += " · " + ep
	}
	if title != "" {
		out += " — " + ellipsize(title, tw)
	}
	return out + fixed[strings.Index(fixed, "   ·   "):]
}

func (s *menuScreen) Footer() string {
	pairs := [][2]string{{"enter", "open"}}
	if n := s.panel.Count(); n > 0 && s.panel.On() {
		pairs = append(pairs, [2]string{fmt.Sprintf("1-%d", min(n, 9)), "resume from the panel"})
	}
	pairs = append(pairs, [2]string{"i", "toggle panel"}, [2]string{"ctrl+q", "quit"})
	return keyHint(pairs...)
}

// padPlain pads to n columns measured on the text with escapes stripped.
func padPlain(s string, n int) string {
	w := len([]rune(stripANSI(s)))
	if w >= n {
		return s
	}
	return s + strings.Repeat(" ", n-w)
}

func downloadsSub() string {
	if n := ctx.downloader.Pending(); n > 0 {
		return fmt.Sprintf("%d in progress", n)
	}
	return "saved files"
}

func section(name string) menuEntry { return menuEntry{head: name} }

func spacer() menuEntry { return menuEntry{head: " "} }

func (s *menuScreen) rebuild() {
	s.entries = nil
	s.resume = store.ContinueTarget()

	if c := s.resume; c != nil {
		e := c.Entry

		ep := ""
		if e.Episode > 0 {
			ep = stremio.FmtEp(e.Season, e.Episode, e.VideoID)
		}

		label := "continue"
		var detail string

		if c.NextUp {
			label = "next up"
			detail = "finished " + c.LastLabel
			if c.Total > 0 {
				detail += fmt.Sprintf(" · %d/%d", c.Index, c.Total)
			}

			// Caught up rather than finished: say when it lands, so a season
			// you're up to date with doesn't look like one you've completed.
			if c.Airing != "" {
				label = "waiting"
				detail = "airs " + fmtRelease(c.Airing)
				if when := untilRelease(c.Airing); when != "" {
					detail += " · " + when
				}
			}
		} else {
			pos, dur := c.Position, c.Duration
			if live := ctx.player.State(); live.Alive && live.VideoID == e.VideoID && live.Duration > 0 && !live.ErrorClip {
				pos, dur = live.Pos, live.Duration
			}
			if dur > 0 && pos > 0 {
				detail = progressGlyph(pos, dur)
			} else {
				detail = "not started"
			}
			if c.Total > 0 && e.Episode > 0 {
				detail += fmt.Sprintf(" · %d/%d", c.Index, c.Total)
			}
		}

		entry := e
		s.entries = append(s.entries,
			section("resume"),
			menuEntry{
				// Progress sits inline after the title rather than pinned to
				// the far right, where it read as unrelated to the row.
				key:   "w",
				label: label,
				sub:   resumeSub(e.Name, ep, e.EpTitle, detail, continuePanelLayout(s.w, &s.panel)-menuLabelW),
				open:  func() tea.Cmd { return push(resumeScreen(entry)) },
			},
			spacer(),
		)
	}

	s.entries = append(s.entries,
		section("browse"),
	)

	// Browse entries come from the installed addons now, so only offer the
	// buckets that actually have catalogs behind them.
	// A header, so the cursor skips it and there's nothing to press.
	if ctx.loading {
		s.entries = append(s.entries, menuEntry{head: "loading addons…"})
	}
	counts := stremio.KindsAvailable(ctx.addons)
	for _, b := range []struct{ key, kind, label string }{
		{"m", "movie", "movies"},
		{"s", "show", "shows"},
		{"a", "anime", "anime"},
		{"d", "other", "library"}, // debrid libraries: DMM, torrentio cloud
	} {
		n := counts[b.kind]
		if n == 0 {
			continue
		}
		sub := fmt.Sprintf("%d catalog", n)
		if n > 1 {
			sub += "s"
		}
		kind, label := b.kind, b.label
		s.entries = append(s.entries, menuEntry{
			key: b.key, label: label, sub: sub,
			open: func() tea.Cmd { return browseKind(kind, label) },
		})
	}

	searchable := len(stremio.SearchCatalogs(ctx.addons))
	s.entries = append(s.entries,
		menuEntry{key: "/", label: "search", sub: fmt.Sprintf("%d searchable catalog(s)", searchable),
			open: func() tea.Cmd { return push(searchPrompt("", false)) }},
		spacer(),

		section("yours"),
		menuEntry{key: "f", label: "favourites", sub: "saved titles",
			open: func() tea.Cmd { return push(newFavsScreen()) }},
		menuEntry{key: "h", label: "history", sub: "recently watched",
			open: func() tea.Cmd { return push(newHistoryScreen()) }},
		menuEntry{key: "D", label: "downloads", sub: downloadsSub(),
			open: func() tea.Cmd { return push(newDownloadsScreen()) }},
		spacer(),

		section("setup"),
		menuEntry{key: "A", label: "addons", sub: "manifest urls",
			open: func() tea.Cmd { return push(newAddonsScreen()) }},
		menuEntry{key: "c", label: "settings", sub: "mpv, quality, autoplay",
			open: func() tea.Cmd { return push(newSettingsScreen()) }},
	)

	items := make([]Item, len(s.entries))
	for i, e := range s.entries {
		if e.head != "" {
			items[i] = Item{Header: true, Label: strings.TrimSpace(e.head)}
			continue
		}
		items[i] = Item{
			Label: stKey.Render(padPlain(e.key, 2)) + " " + padPlain(bold(e.label), 12),
			Sub:   e.sub,
			Badge: e.badge,
		}
	}
	s.list.SetItems(items)
	s.panel.Refresh()
}

// accel handles the single-key shortcuts. Checked before the list gets the
// key, so `/` opens search rather than the list's filter — the menu is ten
// items, it doesn't need filtering.
func (s *menuScreen) accel(k string) tea.Cmd {
	for _, e := range s.entries {
		if e.open != nil && e.key == k {
			return e.open()
		}
	}
	return nil
}

func (s *menuScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch m := msg.(type) {
	case tea.WindowSizeMsg:
		// The panel is off until AutoFit runs during the first resize, so at
		// Init there's no target to fetch for yet — this is the first moment
		// there is one.
		return s, s.fetchTargetInfo()

	case addonsReadyMsg:
		// The panel's fetch runs at startup, before the addons exist, and
		// comes back empty. Clearing the key lets it run again now there's
		// something to ask.
		s.fetched = ""
		if !s.moved { // the rows just loaded pushed it down
			s.list.cursor = 0
			s.list.clampCursor()
		}
		return s, s.fetchTargetInfo()

	case targetInfoMsg:
		s.panel.SetTargetInfo(m)
		return s, nil

	case download.TickMsg:
		cur := s.list.Selected()
		s.rebuild()
		if cur >= 0 {
			s.list.Focus(cur)
		}
		return s, nil

	case player.StateMsg:
		cur := s.list.Selected()
		s.rebuild()
		if cur >= 0 {
			s.list.Focus(cur)
		}
		return s, s.fetchTargetInfo()

	case tea.KeyMsg:
		s.moved = true
		// Numbers open a panel entry directly, so there's no second cursor to
		// move around and no focus to switch between halves.
		if k := m.String(); len(k) == 1 && k[0] >= '1' && k[0] <= '9' && s.panel.On() {
			if sc, ok := s.panel.At(int(k[0] - '0')); ok {
				return s, push(sc)
			}
			return s, nil
		}
		if m.String() == "i" {
			s.panel.Toggle()
			s.layout()
			cur := s.list.Selected()
			s.rebuild() // the resume row fits itself to the new width
			if cur >= 0 {
				s.list.Focus(cur)
			}
			return s, s.fetchTargetInfo()
		}
		if cmd := s.accel(m.String()); cmd != nil {
			return s, cmd
		}
		if consumed, cmd := s.list.Update(msg); consumed {
			return s, cmd
		}
		switch m.String() {
		case "enter":
			if i := s.list.Selected(); i >= 0 && s.entries[i].open != nil {
				return s, s.entries[i].open()
			}
		case "q", "esc":
			return s, quitCmd()
		}
	}
	return s, nil
}

func (s *menuScreen) View() string {
	if s.panel.On() && !s.panel.Split(s.w) {
		return s.list.View() // too narrow to split; the menu wins
	}
	return joinContinuePanel(s.list.View(), continuePanelLayout(s.w, &s.panel), &s.panel)
}

// ── Continue watching ─────────────────────────────────────────────────────────

// resumeScreen opens a history entry where you left off.
//
// For a series this goes in via the season screen rather than jumping straight
// to the stream picker. Both intermediate screens load asynchronously and push
// the next one themselves, so the stack ends up
// menu › show › season › streams — meaning `b` out of the stream picker lands
// on the episode list, the way the old client behaved.
func resumeScreen(e store.HistoryEntry) screen {
	m := stremio.Meta{ID: e.ID, Type: e.Type, Name: e.Name, Year: e.Year, Source: e.Source, Base: e.Base}

	// Episode number, not season: a special sits in season 0 and would
	// otherwise be resumed as if it were a film.
	if e.Type == "series" && (e.Episode > 0 || e.Season > 0) {
		s := newSeasonScreen(m, e.Season)
		s.autoEpisode = e.Episode
		s.autoResume = e.Position
		return s
	}

	// A library entry has no streams to pick from — its files are the
	// content, so go back to the list rather than to a stream picker that
	// would ask an addon about a file id and get nothing.
	if e.Type == "other" {
		s := newFileListScreen(m)
		s.last = e
		return s
	}

	videoID := e.ID
	if e.VideoID != "" {
		videoID = e.VideoID
	}
	return newStreamScreen(store.StreamTarget{
		Meta:      m,
		MediaType: "movie",
		VideoID:   videoID,
		Label:     e.Name,
		Resume:    e.Position,
	})
}
