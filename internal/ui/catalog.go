package ui

import (
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/poster"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// ── Catalog picker ────────────────────────────────────────────────────────────

// catalogPicker lists the catalogs of one kind, grouped by addon. The menu
// skips straight past this when there's only one, so it only shows up when
// there's an actual choice to make.
type catalogPickerScreen struct {
	baseScreen
	kind  string
	refs  []stremio.CatalogRef
	list  listModel
	title string
}

func newCatalogPicker(kind, title string) *catalogPickerScreen {
	l := newList()
	l.Empty = "no catalogs — add an addon that provides them"
	s := &catalogPickerScreen{kind: kind, title: title, list: l}
	s.rebuild()
	return s
}

func (s *catalogPickerScreen) Init() tea.Cmd { return nil }

func (s *catalogPickerScreen) Title() string { return s.title }

func (s *catalogPickerScreen) Typing() bool { return s.list.Typing() }

func (s *catalogPickerScreen) SetSize(w, h int) {
	s.baseScreen.SetSize(w, h)
	s.list.SetSize(w, h)
}

func (s *catalogPickerScreen) Footer() string {
	return withStatus(s.list.Status(),
		keyHint([2]string{"enter", "browse"}, [2]string{"/", "filter"}, [2]string{"b/esc", "back"}))
}

func (s *catalogPickerScreen) rebuild() {
	all := stremio.CatalogsOfKind(ctx.addons, s.kind)

	// Group by addon, with a section label per addon, but only when more than
	// one addon contributes — otherwise the header is just noise.
	multi := false
	if len(all) > 0 {
		first := all[0].AddonName
		for _, c := range all {
			if c.AddonName != first {
				multi = true
				break
			}
		}
	}

	s.refs = nil
	var items []Item
	last := ""
	groups := 0
	for _, c := range all {
		if multi && c.AddonName != last {
			// Keyed off the group counter, not `last != ""` — an addon with an
			// empty name would otherwise swallow the first header entirely.
			if groups > 0 {
				items = append(items, Item{Header: true})
				s.refs = append(s.refs, stremio.CatalogRef{})
			}
			items = append(items, Item{Header: true, Label: c.AddonName})
			s.refs = append(s.refs, stremio.CatalogRef{})
			last = c.AddonName
			groups++
		}
		badge := ""
		if c.Search {
			badge = grey("searchable")
		}
		items = append(items, Item{Label: bold(c.Name), Badge: badge})
		s.refs = append(s.refs, c)
	}
	s.list.SetItems(items)
}

func (s *catalogPickerScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok {
		if consumed, cmd := s.list.Update(msg); consumed {
			return s, cmd
		}
		switch k.String() {
		case "enter":
			if i := s.list.Selected(); i >= 0 && s.refs[i].ID != "" {
				return s, push(newCatalogScreen(s.refs[i]))
			}
		case "esc", "backspace":
			return s, pop()
		case "q":
			return s, popRoot()
		}
	}
	return s, nil
}

func (s *catalogPickerScreen) View() string { return s.list.View() }

// ── Genre picker ──────────────────────────────────────────────────────────────

type genrePickerScreen struct {
	baseScreen
	ref    stremio.CatalogRef
	genres []string // "" first when the catalog can be browsed unfiltered
	list   listModel
	onPick func(string) tea.Cmd
}

func newGenrePicker(ref stremio.CatalogRef, onPick func(string) tea.Cmd) *genrePickerScreen {
	l := newList()
	l.Empty = "this catalog declares no genres"

	genres := []string{}
	if !ref.NeedsGenre {
		genres = append(genres, "") // "all genres"
	}
	genres = append(genres, ref.Genres...)

	s := &genrePickerScreen{ref: ref, genres: genres, list: l, onPick: onPick}

	items := make([]Item, len(genres))
	for i, g := range genres {
		if g == "" {
			items[i] = Item{Label: bold("all genres")}
			continue
		}
		items[i] = Item{Label: bold(g)}
	}
	l.SetItems(items)
	s.list = l
	return s
}

func (s *genrePickerScreen) Init() tea.Cmd { return nil }

func (s *genrePickerScreen) Title() string { return "genre" }

func (s *genrePickerScreen) Typing() bool { return s.list.Typing() }

func (s *genrePickerScreen) Footer() string {
	return withStatus(s.list.Status(),
		keyHint([2]string{"enter", "choose"}, [2]string{"/", "filter"}, [2]string{"b/esc", "back"}))
}

func (s *genrePickerScreen) SetSize(w, h int) {
	s.baseScreen.SetSize(w, h)
	s.list.SetSize(w, h)
}

func (s *genrePickerScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok {
		if consumed, cmd := s.list.Update(msg); consumed {
			return s, cmd
		}
		switch k.String() {
		case "enter":
			if i := s.list.Selected(); i >= 0 {
				return s, tea.Sequence(pop(), s.onPick(s.genres[i]))
			}
		case "esc", "backspace":
			return s, pop()
		case "q":
			return s, popRoot()
		}
	}
	return s, nil
}

func (s *genrePickerScreen) View() string { return s.list.View() }

// ── Catalog browser ───────────────────────────────────────────────────────────

type catalogPageMsg struct {
	id      poster.AsyncID
	metas   []stremio.Meta
	hasMore bool
	err     error
}

type genreMsg struct{ genre string }

type catalogScreen struct {
	baseScreen
	id      poster.AsyncID
	ref     stremio.CatalogRef
	genre   string // "" = every genre
	metas   []stremio.Meta
	hasMore bool

	list        listModel
	busy        busy
	info        infoPane
	loaded      bool
	loadingMore bool

	// awaitingGenre: the catalog needs a genre and the picker was left
	// without choosing one.
	awaitingGenre bool
}

func newCatalogScreen(ref stremio.CatalogRef) *catalogScreen {
	l := newList()
	l.Empty = emptyCatalog
	return &catalogScreen{
		id: poster.NewAsyncID(), ref: ref, list: l,
		busy: newBusy("loading…"), info: newInfoPane(),
	}
}

// layout resizes the list and pane for the current split.
func (s *catalogScreen) layout() {
	h := s.h - 1
	s.list.SetSize(paneLayout(s.w, &s.info), h)
	s.info.SetSize(paneSize(s.w, &s.info), h, !s.info.Split(s.w))
}

// syncInfo loads meta for whatever row the cursor is on.
func (s *catalogScreen) syncInfo() tea.Cmd {
	if !s.info.On() {
		return nil
	}
	i := s.list.Selected()
	if i < 0 || s.moreRow(i) {
		return nil // the load-more row has nothing to describe
	}

	var next []stremio.Meta
	for _, j := range s.list.After(ctx.cfg.PreloadAhead) {
		if !s.moreRow(j) {
			next = append(next, s.metas[j])
		}
	}
	w, h := s.info.w, s.info.h
	s.info.AfterLoad(func() { poster.PreloadAhead(next, ctx.addons, w, h) })

	return s.info.Show(s.metas[i])
}

func (s *catalogScreen) Init() tea.Cmd {
	// Some addons won't serve a catalog at all without a genre, so ask before
	// firing off a request that can only fail.
	if s.ref.NeedsGenre && s.genre == "" && len(s.ref.Genres) > 0 {
		s.awaitingGenre = true
		return s.pickGenre()
	}
	return s.loadPage(0)
}

// resume asks again for a page that was still loading.
func (s *catalogScreen) resume() tea.Cmd {
	if s.awaitingGenre || s.loaded && !s.loadingMore {
		return nil
	}
	return s.loadPage(len(s.metas))
}

const emptyCatalog = "empty catalog"

func (s *catalogScreen) setGenre(g string) tea.Cmd {
	s.genre = g
	s.loaded = false
	s.metas = nil
	s.hasMore = false
	s.list.Empty = emptyCatalog // it may say why the last one didn't load
	s.list.SetItems(nil)
	return s.loadPage(0)
}

func (s *catalogScreen) pickGenre() tea.Cmd {
	return push(newGenrePicker(s.ref, func(g string) tea.Cmd {
		return func() tea.Msg { return genreMsg{g} }
	}))
}

func (s *catalogScreen) loadPage(skip int) tea.Cmd {
	s.id = poster.NewAsyncID()
	s.loadingMore = skip > 0
	s.awaitingGenre = false
	id, ref, genre := s.id, s.ref, s.genre
	what := ref.Name
	if genre != "" {
		what += " · " + genre
	}
	return tea.Batch(
		s.busy.start("loading "+what+"…"),
		func() tea.Msg {
			metas, more, err := stremio.FetchCatalog(ref, skip, genre)
			return catalogPageMsg{id: id, metas: metas, hasMore: more, err: err}
		},
	)
}

func (s *catalogScreen) Title() string { return s.ref.Name }

func (s *catalogScreen) Typing() bool { return s.list.Typing() }

func (s *catalogScreen) SetSize(w, h int) {
	s.baseScreen.SetSize(w, h)
	s.info.AutoFit(w)
	s.layout()
}

func (s *catalogScreen) Footer() string {
	pairs := [][2]string{{"enter", "open"}, {"i", "toggle info"}, {"f", "favourite"}, {"/", "filter"}}
	if s.info.On() {
		// Handled by the info pane rather than the screen, but listed here:
		// the ? overlay is built from what the footer declares, so a key the
		// screen does not mention is a key nobody finds.
		pairs = append(pairs,
			[2]string{"p", "open full poster"},
			[2]string{"I", "imdb"})
	}
	if s.info.CanScroll() {
		pairs = append(pairs, [2]string{"J/K", "scroll the panel"})
	}
	if len(s.ref.Genres) > 0 {
		pairs = append(pairs, [2]string{"g", "pick genre"})
	}
	pairs = append(pairs, [2]string{"b/esc", "back"})
	return withStatus(s.list.Status(), keyHint(pairs...))
}

func (s *catalogScreen) rebuild() {
	items := make([]Item, 0, len(s.metas)+1)
	for _, m := range s.metas {
		items = append(items, metaItem(m))
	}

	// A row rather than a keybinding: reaching the bottom of a list and being
	// expected to know about `m` isn't discoverable, and the row can say what
	// it's going to do.
	if s.hasMore {
		if s.loadingMore {
			items = append(items, Item{
				Label: stHint.Render("loading…"),
				Dim:   true,
			})
		} else {
			// Spelled out as an instruction rather than a label: "load more…"
			// reads as a status line, and there's nothing to suggest the row
			// is something you act on.
			items = append(items, Item{
				Label: stHint.Render("press ") + stKey.Render("enter") + stHint.Render(" to load more"),
				Badge: grey(fmt.Sprintf("%d loaded", len(s.metas))),
			})
		}
	}
	s.list.SetItems(items)
}

// moreRow reports whether an index is the load-more row rather than a title.
func (s *catalogScreen) moreRow(i int) bool { return i >= len(s.metas) }

func (s *catalogScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch m := msg.(type) {
	case genreMsg:
		return s, s.setGenre(m.genre)

	case catalogPageMsg:
		if m.id != s.id {
			return s, nil
		}
		s.busy.stop()
		s.loaded = true
		if m.err != nil {
			if len(s.metas) == 0 {
				s.list.Empty = "couldn't load — " + m.err.Error()
			}
			s.loadingMore = false // or the row stays on loading… and enter can't ask again
			s.rebuild()
			return s, toastErr(m.err.Error())
		}
		was := len(s.metas)
		onMore := s.moreRow(s.list.Selected())

		// Skip anything already in the list. Addons page by an offset they
		// interpret themselves, and some round it or reorder between
		// requests, so a page can repeat the item before it.
		seen := make(map[string]bool, len(s.metas))
		for _, mt := range s.metas {
			seen[mt.ID] = true
		}
		for _, mt := range m.metas {
			if mt.ID == "" || seen[mt.ID] {
				continue
			}
			seen[mt.ID] = true
			s.metas = append(s.metas, mt)
		}
		s.hasMore = m.hasMore && len(s.metas) > was // an addon that ignores skip sends the same page again
		s.loadingMore = false
		s.rebuild()

		// Land on the first of the new rows, so loading more continues where
		// you were reading rather than dumping you back at the top. Not if
		// you've moved off the load more row since.
		if was > 0 && len(s.metas) > was && onMore {
			s.list.Focus(was)
		}
		return s, s.syncInfo()

	case tea.WindowSizeMsg:
		return s, tea.Batch(s.syncInfo(), s.info.Update(msg))

	case tea.KeyMsg:
		if !s.list.Typing() {
			// Checked before the list sees it — but never while the filter is
			// open, or typing "g" would jump to the genre picker.
			if m.String() == "g" && len(s.ref.Genres) > 0 {
				return s, s.pickGenre()
			}
			if cmd, done := infoKeys(&s.info, s.w, s.h, m); done {
				return s, cmd
			}
		}
		if consumed, cmd := s.list.Update(msg); consumed {
			// Cursor may have moved — refresh the pane for the new row.
			cmds := []tea.Cmd{cmd, s.syncInfo()}

			// Reaching the load more row fetches without the keypress. The
			// row stays where it is, so scrolling past it on the way
			// somewhere else can't trigger a fetch you didn't want.
			if ctx.cfg.AutoLoadMore && s.hasMore && !s.loadingMore {
				if i := s.list.Selected(); i >= 0 && s.moreRow(i) {
					cmds = append(cmds, s.loadPage(len(s.metas)))
				}
			}
			return s, tea.Batch(cmds...)
		}
		switch m.String() {
		case "i":
			s.info.Toggle()
			s.layout()
			return s, s.syncInfo()
		case "enter":
			i := s.list.Selected()
			if i < 0 {
				return s, nil
			}
			if s.moreRow(i) {
				if s.loadingMore {
					return s, nil
				}
				return s, s.loadPage(len(s.metas))
			}
			return s, push(openMeta(s.metas[i], noSeason))
		case "f":
			if i := s.list.Selected(); i >= 0 && !s.moreRow(i) {
				mt := s.metas[i]
				if toggleFav(store.Favourite{Name: mt.Name, ID: mt.ID, Type: mt.Type, Source: mt.Source, Year: mt.Year, Base: mt.Base}) {
					return s, toast("favourited " + mt.Name)
				}
				return s, toast("removed " + mt.Name + " from favourites")
			}
		case "esc", "backspace":
			return s, pop()
		case "q":
			return s, popRoot()
		}
	}
	return s, tea.Batch(s.busy.update(msg), s.info.Update(msg))
}

func (s *catalogScreen) View() string {
	if !s.loaded {
		if s.awaitingGenre {
			return "\n" + fitLine("  "+stHint.Render("this catalog needs a genre — g to pick one, esc to go back"), s.w)
		}
		return s.busy.view()
	}
	what := s.ref.AddonName
	if s.genre != "" {
		what += "  ·  " + s.genre
	} else if len(s.ref.Genres) > 0 {
		what += "  ·  all genres"
	}
	head := fitLine("  "+stSub.Render(what), s.w) + "\n"
	if s.info.On() && !s.info.Split(s.w) {
		return head + s.info.View() // too narrow to split — info takes over
	}
	return head + joinPane(s.list.View(), paneLayout(s.w, &s.info), &s.info)
}

// ── Search ────────────────────────────────────────────────────────────────────

type searchMsg struct {
	id    poster.AsyncID
	metas []stremio.Meta
	err   error // every search failed
}

type searchScreen struct {
	baseScreen
	id    poster.AsyncID
	query string
	metas []stremio.Meta
	shown []int // indices into metas after the category filter

	cats   []string // "all" plus each category present in the results
	catIdx int

	// Set from the command line: preselect a category, and optionally open
	// the first result without waiting for a keypress.
	wantCat  string
	autoOpen bool
	autoDone bool

	list   listModel
	busy   busy
	info   infoPane
	loaded bool
}

func newSearchScreen(query string) *searchScreen {
	return newSearchScreenWith(query, "", false)
}

// newSearchScreenWith backs the -s / -sf command line flags.
func newSearchScreenWith(query, kind string, autoOpen bool) *searchScreen {
	l := newList()
	l.Empty = "nothing found"
	return &searchScreen{
		id: poster.NewAsyncID(), query: query, list: l,
		busy: newBusy("searching…"), info: newInfoPane(),
		wantCat: kind, autoOpen: autoOpen,
	}
}

func (s *searchScreen) layout() {
	h := s.h - 2
	s.list.SetSize(paneLayout(s.w, &s.info), h)
	s.info.SetSize(paneSize(s.w, &s.info), h, !s.info.Split(s.w))
}

func (s *searchScreen) syncInfo() tea.Cmd {
	if !s.info.On() {
		return nil
	}
	i := s.list.Selected()
	if i < 0 || i >= len(s.shown) {
		return nil
	}

	var next []stremio.Meta
	for _, j := range s.list.After(ctx.cfg.PreloadAhead) {
		if j < len(s.shown) {
			next = append(next, s.metas[s.shown[j]])
		}
	}
	w, h := s.info.w, s.info.h
	s.info.AfterLoad(func() { poster.PreloadAhead(next, ctx.addons, w, h) })

	return s.info.Show(s.metas[s.shown[i]])
}

func (s *searchScreen) Init() tea.Cmd {
	if ctx.loading {
		return s.busy.start("loading addons…") // resume searches
	}
	id, q := s.id, s.query
	addons := ctx.addons
	return tea.Batch(
		s.busy.start("searching…"),
		func() tea.Msg {
			metas, err := stremio.Search(addons, q)
			return searchMsg{id: id, metas: metas, err: err}
		},
	)
}

// resume searches again if the answer hadn't come yet.
func (s *searchScreen) resume() tea.Cmd {
	if s.loaded {
		return nil
	}
	return s.Init()
}

func (s *searchScreen) Title() string { return "search" }

func (s *searchScreen) Typing() bool { return s.list.Typing() }

func (s *searchScreen) SetSize(w, h int) {
	s.baseScreen.SetSize(w, h)
	s.info.AutoFit(w)
	s.layout()
}

func (s *searchScreen) Footer() string {
	return withStatus(s.list.Status(), keyHint(
		[2]string{"enter", "open"},
		[2]string{"i", "toggle info"},
		[2]string{"J/K", "scroll the panel"},
		[2]string{"tab", "filter by type"},
		[2]string{"f", "favourite"},
		[2]string{"/", "filter"},
		[2]string{"p", "open full poster"},
		[2]string{"I", "imdb"},
		[2]string{"b/esc", "back"},
	))
}

func (s *searchScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch m := msg.(type) {
	case searchMsg:
		if m.id != s.id || s.loaded {
			return s, nil
		}
		s.busy.stop()
		s.loaded = true
		s.metas = m.metas
		if m.err != nil {
			s.list.Empty = "couldn't search — " + m.err.Error()
		}
		s.collectCats()

		// Preselected category, if that kind came back at all.
		var none tea.Cmd
		if s.wantCat != "" {
			if i := slices.Index(s.cats, s.wantCat); i > 0 {
				s.catIdx = i
			} else if len(s.metas) > 0 {
				s.autoDone = true // the first hit is another kind
				none = toast("no " + s.wantCat + " found, showing everything")
			}
		}
		s.rebuild()

		if s.autoOpen && !s.autoDone && len(s.shown) > 0 {
			s.autoDone = true
			return s, push(openMeta(s.metas[s.shown[0]], noSeason))
		}
		return s, tea.Batch(none, s.syncInfo())

	case tea.WindowSizeMsg:
		return s, tea.Batch(s.syncInfo(), s.info.Update(msg))

	case addonsReadyMsg:
		return s, s.resume()

	case tea.KeyMsg:
		if !s.list.Typing() {
			if cmd, done := infoKeys(&s.info, s.w, s.h, m); done {
				return s, cmd
			}
		}
		if consumed, cmd := s.list.Update(msg); consumed {
			return s, tea.Batch(cmd, s.syncInfo())
		}
		switch m.String() {
		case "i":
			s.info.Toggle()
			s.layout()
			return s, s.syncInfo()
		case "enter":
			if i := s.list.Selected(); i >= 0 && i < len(s.shown) {
				return s, push(openMeta(s.metas[s.shown[i]], noSeason))
			}
		case "f":
			if i := s.list.Selected(); i >= 0 && i < len(s.shown) {
				mt := s.metas[s.shown[i]]
				if toggleFav(store.Favourite{Name: mt.Name, ID: mt.ID, Type: mt.Type, Source: mt.Source, Year: mt.Year, Base: mt.Base}) {
					return s, toast("favourited " + mt.Name)
				}
				return s, toast("removed " + mt.Name + " from favourites")
			}
		case "tab":
			if len(s.cats) > 1 {
				s.catIdx = (s.catIdx + 1) % len(s.cats)
				s.rebuild()
				return s, s.syncInfo()
			}
		case "shift+tab":
			if len(s.cats) > 1 {
				s.catIdx = (s.catIdx - 1 + len(s.cats)) % len(s.cats)
				s.rebuild()
				return s, s.syncInfo()
			}
		case "esc", "backspace":
			return s, pop()
		case "q":
			return s, popRoot()
		}
	}
	return s, tea.Batch(s.busy.update(msg), s.info.Update(msg))
}

// collectCats builds the category tabs from whatever the search returned, so
// you only ever see categories that have results behind them.
func (s *searchScreen) collectCats() {
	s.cats = []string{"all"}
	seen := map[string]bool{}
	for _, m := range s.metas {
		if m.Source == "" || seen[m.Source] {
			continue
		}
		seen[m.Source] = true
		s.cats = append(s.cats, m.Source)
	}
	if s.catIdx >= len(s.cats) {
		s.catIdx = 0
	}
}

func (s *searchScreen) catFilter() string {
	if s.catIdx <= 0 || s.catIdx >= len(s.cats) {
		return ""
	}
	return s.cats[s.catIdx]
}

func (s *searchScreen) rebuild() {
	want := s.catFilter()

	s.shown = s.shown[:0]
	var items []Item
	for i, m := range s.metas {
		if want != "" && m.Source != want {
			continue
		}
		s.shown = append(s.shown, i)
		items = append(items, metaItem(m))
	}
	s.list.SetItems(items)
}

func (s *searchScreen) catBar() string {
	if len(s.cats) <= 2 {
		return ""
	}
	var parts []string
	for i, c := range s.cats {
		n := 0
		if i == 0 {
			n = len(s.metas)
		} else {
			for _, m := range s.metas {
				if m.Source == c {
					n++
				}
			}
		}
		label := fmt.Sprintf("%s %d", c, n)
		if i == s.catIdx {
			parts = append(parts, stCursor.Render("["+label+"]"))
		} else {
			parts = append(parts, stHint.Render(" "+label+" "))
		}
	}
	return "  " + strings.Join(parts, stHint.Render("·")) + "   " + stHint.Render("tab")
}

func (s *searchScreen) View() string {
	if !s.loaded {
		return s.busy.view()
	}
	n := len(stremio.SearchCatalogs(ctx.addons))
	out := fitLine("  "+stSub.Render(fmt.Sprintf("%q across %d searchable catalog(s)", s.query, n)), s.w) + "\n"
	if bar := s.catBar(); bar != "" {
		out += fitLine(bar, s.w) + "\n"
	}
	if s.info.On() && !s.info.Split(s.w) {
		return out + s.info.View()
	}
	return out + joinPane(s.list.View(), paneLayout(s.w, &s.info), &s.info)
}

func searchPrompt(kind string, first bool) *promptScreen {
	n := len(stremio.SearchCatalogs(ctx.addons))
	help := fmt.Sprintf("queries %d searchable catalog(s) from your addons", n)
	if n == 0 {
		help = "none of your addons expose a searchable catalog"
	}
	return newPrompt("search", "title…", "", func(q string) tea.Cmd {
		if q == "" {
			return nil
		}
		return push(newSearchScreenWith(q, kind, first))
	}, help)
}

// ── Shared ────────────────────────────────────────────────────────────────────

// openMeta picks the right next screen for a title.
func openMeta(m stremio.Meta, season int) screen {
	switch m.Type {
	case "movie":
		return newStreamScreen(store.StreamTarget{
			Meta:      m,
			MediaType: "movie",
			VideoID:   m.ID,
			Label:     m.Name,
		})
	case "series", "anime":
		return newSeasonScreen(m, season)
	}
	// "other" and anything else: a debrid library entry, whose meta carries
	// the playable files directly.
	return newFileListScreen(m)
}

// browseKind opens the catalogs for a menu bucket, skipping the picker when
// there's only one catalog to pick.
func browseKind(kind, title string) tea.Cmd {
	refs := stremio.CatalogsOfKind(ctx.addons, kind)
	switch len(refs) {
	case 0:
		return toastErr("no " + title + " catalogs — check your addons")
	case 1:
		return push(newCatalogScreen(refs[0]))
	}
	return push(newCatalogPicker(kind, title))
}
