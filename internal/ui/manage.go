package ui

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/download"
	"stremio-cliuwu/internal/player"
	"stremio-cliuwu/internal/poster"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
	"stremio-cliuwu/internal/update"
)

// ── Favourites ────────────────────────────────────────────────────────────────

type favsScreen struct {
	baseScreen
	list listModel
	favs []store.Favourite
}

func newFavsScreen() *favsScreen {
	l := newList()
	l.Empty = "no favourites yet — press f on any title"
	s := &favsScreen{list: l}
	s.rebuild()
	return s
}

func (s *favsScreen) Init() tea.Cmd { return nil }

func (s *favsScreen) Title() string { return "favourites" }

func (s *favsScreen) Typing() bool { return s.list.Typing() }

func (s *favsScreen) SetSize(w, h int) {
	s.baseScreen.SetSize(w, h)
	s.list.SetSize(w, h)
}

func (s *favsScreen) Footer() string {
	return withStatus(s.list.Status(), keyHint(
		[2]string{"enter", "open"},
		[2]string{"d", "remove entry"},
		[2]string{"/", "filter"},
		[2]string{"b/esc", "back"},
	))
}

func (s *favsScreen) rebuild() {
	old := s.favs
	s.favs = store.LoadFavs().Items
	items := make([]Item, len(s.favs))
	recent := store.LoadHistory().Items
	for i, f := range s.favs {
		items[i] = FavItem(f, recent)
	}
	setRows(&s.list, items, old, s.favs, func(f store.Favourite) string { return fmt.Sprint(f.ID, " ", f.Season) })
}

// setRows replaces a list's rows, leaving the cursor on the title it was on: a
// sync or the next episode can add rows above it, and d removes without asking.
func setRows[T any](l *listModel, items []Item, old, rows []T, key func(T) string) {
	i := l.Selected()
	l.SetItems(items)
	if i < 0 || i >= len(old) {
		return
	}
	was := key(old[i])
	if j := slices.IndexFunc(rows, func(r T) bool { return key(r) == was }); j >= 0 {
		l.Focus(j)
	}
}

func (s *favsScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok {
		if consumed, cmd := s.list.Update(msg); consumed {
			return s, cmd
		}
		switch k.String() {
		case "enter":
			if i := s.list.Selected(); i >= 0 {
				f := s.favs[i]
				m := stremio.Meta{ID: f.ID, Type: f.Type, Name: f.Name, Year: f.Year, Source: f.Source, Base: f.Base}
				return s, push(openMeta(m, func() int {
					// A favourited show has season 0 meaning "the whole
					// thing", not the specials season.
					if f.Season == 0 {
						return noSeason
					}
					return f.Season
				}()))
			}
		case "d":
			if i := s.list.Selected(); i >= 0 {
				f := s.favs[i]
				remove := func() tea.Cmd {
					libraryPush(f, false)
					store.RemoveFav(f)
					s.rebuild()
					return toast("removed " + f.Name)
				}
				if account.Current().Key != "" && f.Season == 0 {
					// A held d would empty the account's Library.
					return s, push(newDestructive("remove favourite", "remove "+f.Name+" from favourites? (on stremio too)", "remove", remove))
				}
				return s, remove()
			}
		case "esc", "backspace":
			return s, pop()
		case "q":
			return s, popRoot()
		}
	}
	return s, nil
}

func (s *favsScreen) View() string { return s.list.View() }

// ── History ───────────────────────────────────────────────────────────────────

type historyScreen struct {
	baseScreen
	list    listModel
	entries []store.HistoryEntry
	shows   []store.ShowSummary

	// Grouped by title rather than one row per episode. Clearing a show you
	// finished months ago otherwise means deleting thirty rows by hand.
	grouped bool
}

func newHistoryScreen() *historyScreen {
	l := newList()
	l.Empty = "nothing watched yet"
	s := &historyScreen{list: l}
	s.rebuild()
	return s
}

func (s *historyScreen) Init() tea.Cmd { return nil }

func (s *historyScreen) Title() string {
	if s.grouped {
		return "history · by title"
	}
	return "history"
}

func (s *historyScreen) Typing() bool { return s.list.Typing() }

func (s *historyScreen) SetSize(w, h int) {
	s.baseScreen.SetSize(w, h)
	s.list.SetSize(w, h)
}

func (s *historyScreen) Footer() string {
	remove := "remove"
	if s.grouped {
		remove = "remove title"
	}
	return withStatus(s.list.Status(), keyHint(
		[2]string{"enter", "resume"},
		[2]string{"d", remove},
		[2]string{"tab", "episodes/titles"},
		[2]string{"D", "clear all"},
		[2]string{"b/esc", "back"},
	))
}

func (s *historyScreen) rebuild() {
	if s.grouped {
		old := s.shows
		s.shows = store.HistoryShows()
		items := make([]Item, len(s.shows))
		for i, sh := range s.shows {
			items[i] = ShowHistoryItem(sh)
		}
		setRows(&s.list, items, old, s.shows, func(sh store.ShowSummary) string { return sh.ID })
		return
	}

	old := s.entries
	s.entries = store.LoadHistory().Items
	items := make([]Item, len(s.entries))
	for i, e := range s.entries {
		items[i] = HistoryItem(e)
	}
	setRows(&s.list, items, old, s.entries, func(e store.HistoryEntry) string { return e.ID + " " + e.VideoID })
}

func (s *historyScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	if _, ok := msg.(player.StateMsg); ok {
		s.rebuild()
		return s, nil
	}
	if k, ok := msg.(tea.KeyMsg); ok {
		if consumed, cmd := s.list.Update(msg); consumed {
			return s, cmd
		}
		switch k.String() {
		case "tab":
			s.grouped = !s.grouped
			s.rebuild()
			s.list.Focus(0)
			return s, nil

		case "enter":
			i := s.list.Selected()
			if i < 0 {
				return s, nil
			}
			if s.grouped {
				if i >= len(s.shows) {
					return s, nil
				}
				sh := s.shows[i]
				return s, push(openMeta(stremio.Meta{
					ID: sh.ID, Type: sh.Type, Name: sh.Name,
					Year: sh.Year, Source: sh.Source, Base: sh.Base,
				}, noSeason))
			}
			if i >= len(s.entries) {
				return s, nil
			}
			return s, push(resumeScreen(s.entries[i]))

		case "d":
			i := s.list.Selected()
			if i < 0 {
				return s, nil
			}

			// A title takes everything with it, so it asks first — the
			// difference between losing one episode and losing a season is
			// worth a keypress.
			if s.grouped {
				if i >= len(s.shows) {
					return s, nil
				}
				sh := s.shows[i]
				question := "remove " + sh.Name + "?"
				if sh.Type != "movie" && sh.Episodes > 0 { // ticks from the account go too, which Episodes doesn't count
					question = "remove " + sh.Name + " and everything watched of it?"
				}
				return s, s.remove("remove title", question, true,
					func() tea.Cmd {
						store.ClearShow(sh.ID)
						store.InvalidateInProgress()
						s.rebuild()
						return toast("removed " + sh.Name)
					},
					func() { account.Wipe(account.Track{ShowID: sh.ID, VideoID: sh.ID, Name: sh.Name, Type: sh.Type}) })
			}

			if i >= len(s.entries) {
				return s, nil
			}
			e := s.entries[i]
			return s, s.remove("remove", "remove "+entryLabel(e)+"?", false,
				func() tea.Cmd {
					store.ClearHistoryEntry(e)
					store.InvalidateInProgress()
					s.rebuild()
					return toast("removed")
				},
				func() { forgetEpisode(e, ctx.addons) })
		case "D":
			key := account.Current().Key
			clear := func() tea.Cmd {
				if account.Current().Key != key { // "remove" got done: it's another history
					return toastErr("signed out meanwhile, nothing was cleared")
				}
				store.ClearAllHistory()
				s.rebuild()
				return toast("history cleared")
			}
			question := "clear the entire watch history? favourites stay."
			if account.Expired() {
				question = "clear the entire watch history on this device only? stremio's stays, the sign-in there expired."
			}
			if !accountOn() {
				return s, push(newDestructive("clear history", question, "clear", clear))
			}
			return s, push(newPick("clear history", question,
				pickOption{label: "on this device", do: clear},
				pickOption{label: "on this device and on stremio for " + account.Current().Label(), wait: accountWait, do: func() tea.Cmd {
					if account.Current().Key != key {
						return clear()
					}
					writing.Add(1)
					return tea.Batch(clear(), func() tea.Msg {
						defer writing.Add(-1)
						if err := account.WipeAll(); err != nil {
							return toastMsg{text: "stremio: " + err.Error(), isErr: true}
						}
						return toastMsg{text: "cleared on stremio too"}
					})
				}}))
		case "esc", "backspace":
			return s, pop()
		case "q":
			return s, popRoot()
		}
	}
	return s, nil
}

func (s *historyScreen) View() string { return s.list.View() }

// accountWait holds back a delete on the stremio account, which can't be undone.
const accountWait = 5 * time.Second

func accountOn() bool { return account.Current().Key != "" && !account.Expired() }

// remove deletes from history here, and on the account as the setting says.
// confirm asks first even when it stays on this device: what goes from the
// account always asks, or a held d would empty it.
func (s *historyScreen) remove(title, question string, confirm bool, local func() tea.Cmd, remote func()) tea.Cmd {
	both := func() tea.Cmd { remote(); return local() }
	mode := ctx.cfg.AccountDeletes
	switch {
	case account.Current().Key == "" || mode == "never": // expired, it waits
		if confirm {
			return push(newDestructive(title, question, "remove", local))
		}
		return local()
	case mode == "always":
		return push(newDestructive(title, question+" (on stremio too)", "remove", both))
	}
	return push(newPick(title, question,
		pickOption{label: "on this device", do: local},
		pickOption{label: "on this device and stremio", wait: accountWait, do: both}))
}

// entryLabel names a history row: a film by its name, an episode with its
// number, a library file by the file's.
func entryLabel(e store.HistoryEntry) string {
	if ep := epNumber(e); ep != "" {
		return e.Name + " " + ep
	}
	if e.Type == "other" && e.EpTitle != "" {
		return e.EpTitle
	}
	return e.Name
}

// forgetEpisode sends an episode's history delete. The account's watched list
// needs the whole episode list, so that is fetched first.
func forgetEpisode(e store.HistoryEntry, addons []stremio.Addon) {
	if e.IsFilm() {
		account.Forget(account.Track{ShowID: e.ID, VideoID: e.ID, Name: e.Name, Type: e.Type}, nil)
		return
	}
	if e.VideoID == "" {
		return
	}
	key := account.Current().Key
	writing.Add(1)
	go func() {
		defer writing.Add(-1)
		sm := stremio.GetSeriesMeta(addons, stremio.Meta{ID: e.ID, Type: e.Type, Name: e.Name, Source: e.Source, Year: e.Year, Base: e.Base})
		if account.Current().Key != key {
			return // signed out meanwhile
		}
		account.Forget(account.Track{ShowID: e.ID, VideoID: e.VideoID, Name: e.Name, Type: e.Type, Videos: sm.Videos}, []string{e.VideoID})
	}()
}

// ── Addons ────────────────────────────────────────────────────────────────────

type addonsLoadedMsg struct {
	id     poster.AsyncID
	addons []stremio.Addon
}

type addonsScreen struct {
	baseScreen
	id     poster.AsyncID
	list   listModel
	refs   []stremio.AddonRef
	live   map[string]*stremio.Addon
	busy   busy
	loaded bool
}

func newAddonsScreen() *addonsScreen {
	l := newList()
	l.Empty = "no addons — press a and paste a manifest url"
	s := &addonsScreen{list: l, live: map[string]*stremio.Addon{}, busy: newBusy("fetching manifests…")}
	s.rebuild()
	return s
}

func (s *addonsScreen) Init() tea.Cmd { return s.refresh() }

// resume fetches the manifests again if they hadn't all come yet.
func (s *addonsScreen) resume() tea.Cmd {
	if s.loaded {
		return nil
	}
	return s.refresh()
}

func (s *addonsScreen) refresh() tea.Cmd {
	s.id = poster.NewAsyncID()
	s.loaded = false
	id := s.id
	refs := store.LoadAddonRefs()
	return tea.Batch(
		s.busy.start("fetching manifests…"),
		func() tea.Msg {
			// Fetch everything, disabled included, so the list can show names.
			all := stremio.AddonList{}
			for _, r := range refs.Items {
				all.Items = append(all.Items, stremio.AddonRef{URL: r.URL})
			}
			return addonsLoadedMsg{id: id, addons: store.LoadAddons(all)}
		},
	)
}

func (s *addonsScreen) Title() string { return "addons" }

func (s *addonsScreen) Typing() bool { return s.list.Typing() }

func (s *addonsScreen) SetSize(w, h int) {
	s.baseScreen.SetSize(w, h)
	s.list.SetSize(w, h-2)
}

func (s *addonsScreen) Footer() string {
	return keyHint(
		[2]string{"a", "add addon"},
		[2]string{"d", "remove entry"},
		[2]string{"t", "enable / disable"},
		[2]string{"J/K", "move up / down"},
		[2]string{"r", "refresh list"},
		[2]string{"b/esc", "back"},
	)
}

func (s *addonsScreen) rebuild() {
	s.refs = store.LoadAddonRefs().Items
	items := make([]Item, len(s.refs))
	for i, r := range s.refs {
		items[i] = AddonItem(r, s.live[r.URL])
	}
	s.list.SetItems(items)
}

// commit re-reads the addon list into the shared context so the rest of the
// app picks up changes without a restart.
func (s *addonsScreen) commit() tea.Cmd {
	return func() tea.Msg { return reloadAddonsMsg{} }
}

func (s *addonsScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch m := msg.(type) {
	case addonsLoadedMsg:
		if m.id != s.id {
			return s, nil
		}
		s.busy.stop()
		s.loaded = true
		for i := range m.addons {
			a := m.addons[i]
			s.live[a.TransportURL] = &a
		}
		s.rebuild()
		return s, s.commit()

	case tea.KeyMsg:
		if consumed, cmd := s.list.Update(msg); consumed {
			return s, cmd
		}
		switch m.String() {
		case "a":
			return s, push(newPrompt("add addon", "https://…/manifest.json", "", func(v string) tea.Cmd {
				if v == "" {
					return nil
				}
				u, err := store.AddAddonRef(v)
				if err != nil {
					return toastErr(err.Error())
				}
				s.loaded = false // resume fetches them
				s.rebuild()
				s.list.Focus(len(s.refs) - 1) // the next key is likely about this one
				return toast("added " + stremio.RedactURL(u))
			},
				"paste the same manifest url you'd paste into stremio",
				"stremio:// links and trailing-slash urls are fine too",
			))

		case "d":
			if i := s.list.Selected(); i >= 0 {
				url := s.refs[i].URL
				return s, push(newDestructive("remove addon", "remove "+stremio.RedactURL(url)+"?", "remove",
					func() tea.Cmd {
						store.RemoveAddonRef(i)
						s.rebuild()
						return tea.Batch(toast("removed"), s.commit())
					}))
			}

		case "t":
			if i := s.list.Selected(); i >= 0 {
				store.ToggleAddonRef(i)
				s.rebuild()
				s.list.Focus(i)
				return s, s.commit()
			}

		case "K":
			if i := s.list.Selected(); i >= 0 {
				j := store.MoveAddonRef(i, -1)
				s.rebuild()
				s.list.Focus(j)
				return s, s.commit()
			}

		case "J":
			if i := s.list.Selected(); i >= 0 {
				j := store.MoveAddonRef(i, 1)
				s.rebuild()
				s.list.Focus(j)
				return s, s.commit()
			}

		case "r":
			return s, s.refresh()

		case "esc", "backspace":
			return s, pop()
		case "q":
			return s, popRoot()
		}
	}
	return s, s.busy.update(msg)
}

func (s *addonsScreen) View() string {
	head := fitLine("  "+stSub.Render("order matters — stream results are grouped in this order"), s.w) + "\n"
	if !s.loaded {
		return head + s.busy.view()
	}
	return head + s.list.View()
}

// ── Settings ──────────────────────────────────────────────────────────────────

// settingRow is one line of the settings screen. Actions hang off the row
// itself rather than a switch on the row index — that switch had to be
// renumbered every time a setting was added, and getting it wrong wires a
// label to the wrong action silently.
type settingRow struct {
	head  string // section label; no action, not selectable
	label string
	sub   string
	badge string
	act   func() tea.Cmd
	step  func(dir int) tea.Cmd // left/right; nil leaves them paging the list
}

type settingsScreen struct {
	baseScreen
	list   listModel
	rows   []settingRow
	update update.Info

	signedIn, built bool // the account rows last drawn were for a signed-in account
}

// installing is set while an update downloads, so leaving and reopening
// settings can't start a second one.
var installing bool

type installedMsg struct {
	tag string
	err error
}

// installedToast reports how an update went, whichever screen is open by then.
func installedToast(m installedMsg) tea.Cmd {
	installing = false
	switch {
	case update.IsUpToDate(m.err):
		return toast("already the latest release")
	case m.err != nil:
		return toastErr(m.err.Error())
	}
	return toast("updated to " + m.tag + " — restart to use it")
}

func newSettingsScreen() *settingsScreen {
	s := &settingsScreen{list: newList()}
	s.rebuild()
	return s
}

func (s *settingsScreen) Init() tea.Cmd {
	if !ctx.cfg.UpdateChecks {
		return nil
	}
	return update.Check()
}

// resume picks up an update check or install that ended under a prompt.
func (s *settingsScreen) resume() tea.Cmd { return s.Init() }

func (s *settingsScreen) Title() string { return "settings" }

func (s *settingsScreen) Typing() bool { return s.list.Typing() }

func (s *settingsScreen) SetSize(w, h int) {
	s.baseScreen.SetSize(w, h)
	// One row shorter: the update line sits below the list.
	s.list.SetSize(w, h-2)
}

func (s *settingsScreen) Footer() string {
	pairs := [][2]string{{"enter", "edit / toggle"}}
	if i := s.list.Selected(); i >= 0 && i < len(s.rows) && s.rows[i].step != nil {
		pairs = append(pairs, [2]string{"←/→", "adjust"})
	}
	if s.update.State == update.Available && !installing {
		pairs = append(pairs, [2]string{"u", "update"})
	}
	pairs = append(pairs, [2]string{"b/esc", "back"})
	return keyHint(pairs...)
}

// Past this, preloading would start evicting from the 40-entry poster cache.
const maxPreload = 10

func preloadLabel(n int) string {
	if n <= 0 {
		return "off"
	}
	return strconv.Itoa(n)
}

func onOff(b bool) string {
	if b {
		return good("on")
	}
	return grey("off")
}

func orDash(s string) string {
	if s == "" {
		return grey("—")
	}
	return s
}

func (s *settingsScreen) save() tea.Cmd {
	ctx.cfg.SetDefaults()
	err := store.SaveConfig(*ctx.cfg)
	ctx.player.SetConfig(*ctx.cfg)
	account.SetManual(ctx.cfg.AccountManual)
	store.AnimeApart.Store(ctx.cfg.AnimeApart)
	account.Kitsu.Store(ctx.cfg.AccountKitsu)
	store.InvalidateInProgress()
	s.rebuild()
	if err != nil {
		return toastErr(store.SaveError(store.CfgFile(), err))
	}
	return toast("saved")
}

func accountBadge() string {
	switch sess := account.Current(); {
	case sess.Key == "":
		return grey("signed out")
	case account.Expired():
		return bad("expired")
	default:
		return good(sess.Label())
	}
}

func deletesBadge(v string) string {
	if v == "" {
		return "ask"
	}
	return v
}

func nextDeletes(v string) string {
	switch v {
	case "":
		return "always"
	case "always":
		return "never"
	}
	return ""
}

// aria2Badge is the aria2c setting, flagging it when aria2c is missing.
func aria2Badge(on bool) string {
	if on && !download.Aria2Found() {
		return bad("on · not installed")
	}
	return onOff(on)
}

// blockedBadge lists the first few blocked terms and how many there are.
func blockedBadge(terms []string) string {
	out := ""
	for i, t := range terms {
		if i > 0 && len(out)+len(t) > 36 {
			return fmt.Sprintf("%s… (%d)", out, len(terms))
		}
		if i > 0 {
			out += ", "
		}
		out += t
	}
	return orDash(out)
}

var mpvCmdHelp = []string{
	"sent once per mpv window, when the first file plays:",
	"  anime  anything opened from an anime catalog or search",
	"  movie  any other movie",
	"  show   any other series",
	"",
	"any input.conf command works, for example:",
	"  apply-profile anime      a profile from your mpv.conf",
	"  script-binding name      a script's keybind",
	"  set sub-scale 1.2        any property",
	"chain several with ;  ·  leave blank to send nothing",
}

// prompt is the common shape: edit a value, save, rebuild.
func (s *settingsScreen) prompt(title, placeholder, current string, set func(string) tea.Cmd, help ...string) tea.Cmd {
	return push(newPrompt(title, placeholder, current, set, help...))
}

func (s *settingsScreen) rebuild() {
	c := *ctx.cfg

	on := ""
	if i := s.list.Selected(); i >= 0 && i < len(s.rows) {
		on = s.rows[i].label
	}

	in := account.Current().Key != ""
	autoSync := settingRow{label: "auto sync", sub: "off: nothing goes to or from stremio until you sync now",
		badge: onOff(!c.AccountManual), act: func() tea.Cmd {
			ctx.cfg.AccountManual = !ctx.cfg.AccountManual
			return s.save()
		}}
	s.rows = []settingRow{
		{head: "stremio account"},
	}
	if !in {
		s.rows = append(s.rows,
			settingRow{label: "sign in", sub: "what you play here shows on stremio", badge: accountBadge(),
				act: func() tea.Cmd { return push(newAccountScreen()) }},
			autoSync)
	} else {
		sync := ""
		if syncing.Load() {
			sync = grey("syncing…")
		}
		sub := "what you play here shows on stremio"
		if account.Expired() {
			sub = "enter to sign in again, what changed here is sent then"
		}
		s.rows = append(s.rows,
			settingRow{label: "account", sub: sub, badge: accountBadge(),
				act: func() tea.Cmd {
					if !account.Expired() {
						return nil
					}
					if why := blocked(); why != "" {
						return toastErr(why)
					}
					return push(newAccountScreen())
				}},
			settingRow{label: "sync now", sub: "send what changed here and fetch what changed there", badge: sync,
				act: func() tea.Cmd { cmd := startSync(); s.rebuild(); return cmd }},
			autoSync)
		if account.Current().Profile != "" {
			s.rows = append(s.rows,
				settingRow{label: "switch profile", sub: "each has its own history and favourites",
					act: func() tea.Cmd { return push(newProfilesScreen(account.Current(), false)) }},
				settingRow{label: "ask who's watching", sub: "at every start, or open the last profile",
					badge: onOff(c.AskProfile), act: func() tea.Cmd {
						ctx.cfg.AskProfile = !ctx.cfg.AskProfile
						return s.save()
					}})
		}
	}
	s.rows = append(s.rows, []settingRow{
		{label: "history deletes", sub: "whether deleting history here also deletes it on stremio",
			badge: deletesBadge(c.AccountDeletes), act: func() tea.Cmd {
				ctx.cfg.AccountDeletes = nextDeletes(ctx.cfg.AccountDeletes)
				return s.save()
			}},
		{label: "anime on stremio", sub: "kitsu: under kitsu ids, which stremio shows with the anime kitsu addon",
			badge: imdbKitsu(c.AccountKitsu), act: func() tea.Cmd {
				ctx.cfg.AccountKitsu = !ctx.cfg.AccountKitsu
				return s.save()
			}},
		{label: "anime titles", sub: "two: an anime and its imdb show are kept apart here",
			badge: oneTwo(c.AnimeApart), act: func() tea.Cmd {
				ctx.cfg.AnimeApart = !ctx.cfg.AnimeApart
				return s.save()
			}},
	}...)
	if in {
		s.rows = append(s.rows, settingRow{label: "sign out", sub: "of " + account.Current().Label() + " on this device",
			act: func() tea.Cmd {
				if mpvOpen() { // or it goes on to the next account
					return toastErr(stopFirst)
				}
				return push(newDestructive("sign out", "sign out of "+account.Current().Label()+"?", "sign out", signOut))
			}})
	}
	s.rows = append(s.rows, []settingRow{
		{head: ""},
		{head: "playback"},
		{label: "subtitle language", sub: "preferred track, and where S opens",
			badge: orDash(c.SubtitleLang), act: func() tea.Cmd {
				help := []string{
					"comma-separated for a preference order, e.g. eng, spa",
					"the name works too, and regional variants fold in: en-GB is English",
					"passed to mpv as --slang, and preselected in the S picker",
					"",
				}
				help = append(help, stremio.LangReference()...)
				return s.prompt("subtitle language", "eng, en, English", ctx.cfg.SubtitleLang,
					func(v string) tea.Cmd {
						ctx.cfg.SubtitleLang = v
						return s.save()
					}, help...)
			}},
		{label: "ask to resume", sub: "off always starts from the beginning", badge: onOff(c.AutoResume), act: func() tea.Cmd {
			ctx.cfg.AutoResume = !ctx.cfg.AutoResume
			return s.save()
		}},
		{label: "open next episode", sub: "show its streams when one finishes", badge: onOff(c.AutoNext), act: func() tea.Cmd {
			ctx.cfg.AutoNext = !ctx.cfg.AutoNext
			return s.save()
		}},
		{label: "autoplay", sub: "pick the next episode's stream and play it · a on a stream list", badge: onOff(c.Autoplay), act: func() tea.Cmd {
			flipAutoplay()
			return tea.Batch(s.save(), playerStateCmd(), autoplayChanged)
		}},
		{label: "continue into next season", sub: "open next episode and autoplay carry on after a finale", badge: onOff(c.NextSeason), act: func() tea.Cmd {
			ctx.cfg.NextSeason = !ctx.cfg.NextSeason
			return s.save()
		}},
		{label: "close mpv on exit", sub: "off leaves playback running after you quit", badge: onOff(c.CloseMpvOnExit), act: func() tea.Cmd {
			ctx.cfg.CloseMpvOnExit = !ctx.cfg.CloseMpvOnExit
			return s.save()
		}},

		{head: ""},
		{head: "streams"},
		{label: "preferred quality", sub: "streams matching this sort first, earlier terms first", badge: orDash(c.PreferredQuality), act: func() tea.Cmd {
			return s.prompt("preferred quality", `"1080p HDR", 1080p, kitsune`, ctx.cfg.PreferredQuality, func(v string) tea.Cmd {
				ctx.cfg.PreferredQuality = v
				return s.save()
			},
				"comma-separated, earliest first: kitsune, 1080p",
				"whole words like blocked terms; word* matches starts",
				`quotes keep a phrase together: "1080p HDR"`,
				"checks the name, description and file name")
		}},
		{label: "cached streams first", sub: "float instantly-available debrid results", badge: onOff(c.CachedFirst), act: func() tea.Cmd {
			ctx.cfg.CachedFirst = !ctx.cfg.CachedFirst
			return s.save()
		}},
		{label: "retry failed streams", sub: "open a stream once more if it fails to load", badge: onOff(c.RetryLoads), act: func() tea.Cmd {
			ctx.cfg.RetryLoads = !ctx.cfg.RetryLoads
			return s.save()
		}},
		{label: "blocked terms", sub: "hide streams matching these",
			badge: blockedBadge(c.Blocked), act: func() tea.Cmd {
				return s.prompt("blocked terms", "ai upscale, cam, telesync",
					strings.Join(ctx.cfg.Blocked, ", "), func(v string) tea.Cmd {
						var out []string
						for _, t := range strings.Split(v, ",") {
							if t = strings.TrimSpace(t); t != "" {
								out = append(out, t)
							}
						}
						ctx.cfg.Blocked = out
						return s.save()
					},
					"comma-separated whole words — cam hides a camrip, not Camelot",
					"trailing * matches word starts: upscale* covers upscaled",
					"dots and underscores count as spaces, so ai upscale finds AI.Upscale",
					"hidden from the picker, not deleted — B shows them anyway",
					"",
					"the usual junk-quality tags, if you want them:",
					"  cam, camrip, hdcam, ts, telesync, hdts, tc, telecine,",
					"  scr, screener, dvdscr, workprint, wp, pdvd")
			}},

		{head: ""},
		{head: "library"},
		{label: "auto load more", sub: "fetch the next page when you reach the end",
			badge: onOff(c.AutoLoadMore), act: func() tea.Cmd {
				ctx.cfg.AutoLoadMore = !ctx.cfg.AutoLoadMore
				return s.save()
			}},
		{label: "history size", sub: "rows on the history screen · watched state is kept forever",
			badge: strconv.Itoa(c.HistoryMax), act: func() tea.Cmd {
				return s.prompt("history size", "300", strconv.Itoa(ctx.cfg.HistoryMax), func(v string) tea.Cmd {
					n, err := strconv.Atoi(v)
					if err != nil || n <= 0 {
						return toastErr("needs to be a positive number")
					}
					ctx.cfg.HistoryMax = n
					return s.save()
				})
			}},
		{label: "date format", sub: "air dates and release dates",
			badge: stSub.Render(dateSample(c.DateFormat)) + grey("  "+dateFormatName(c.DateFormat)), act: func() tea.Cmd {
				ctx.cfg.DateFormat = nextDateFormat(ctx.cfg.DateFormat)
				return tea.Batch(s.save(), themeChanged())
			}},

		{head: ""},
		{head: "appearance"},
		{label: "accent colour", sub: "highlights, rules and the cursor",
			badge: accentSwatch(c.Accent) + "  " + orDash(c.Accent), act: func() tea.Cmd {
				return s.prompt("accent colour", "pink", ctx.cfg.Accent, func(v string) tea.Cmd {
					if _, ok := parseAccent(v); !ok {
						return toastErr("not a colour: " + v)
					}
					ctx.cfg.Accent = v
					applyAccent(v)
					return tea.Batch(s.save(), themeChanged())
				}, "presets: "+strings.Join(accentOrder, " "),
					"or a hex value like #ff8800, or a terminal colour 0-255")
			}},
		{label: "auto-open info panel", sub: "on wide terminals · i toggles it anyway", badge: onOff(c.AutoInfo), act: func() tea.Cmd {
			ctx.cfg.AutoInfo = !ctx.cfg.AutoInfo
			return s.save()
		}},
		{label: "posters", sub: "block art in the info panel · looks rough, be warned", badge: onOff(c.Posters), act: func() tea.Cmd {
			ctx.cfg.Posters = !ctx.cfg.Posters
			return s.save()
		}},
		{label: "poster size", sub: "bigger is sharper but eats the panel", badge: orDash(c.PosterSize), act: func() tea.Cmd {
			ctx.cfg.PosterSize = poster.NextSize(ctx.cfg.PosterSize)
			poster.Gen++ // force panels to redraw at the new size
			return s.save()
		}},
		{label: "poster quality", sub: "kitty only, half-blocks always use small",
			badge: orDash(c.PosterQuality), act: func() tea.Cmd {
				ctx.cfg.PosterQuality = poster.NextQuality(ctx.cfg.PosterQuality)
				poster.Gen++
				return s.save()
			}},
		{label: "episode images", sub: "stills can spoil the episode",
			badge: onOff(c.EpisodeImages), act: func() tea.Cmd {
				ctx.cfg.EpisodeImages = !ctx.cfg.EpisodeImages
				poster.Gen++
				return s.save()
			}},
		{label: "preload ahead", sub: "info and posters for the next rows · ←/→ to change",
			badge: preloadLabel(c.PreloadAhead),
			act: func() tea.Cmd {
				ctx.cfg.PreloadAhead = (ctx.cfg.PreloadAhead + 1) % (maxPreload + 1)
				return s.save()
			},
			step: func(dir int) tea.Cmd {
				n := min(max(ctx.cfg.PreloadAhead+dir, 0), maxPreload)
				if n == ctx.cfg.PreloadAhead {
					return nil
				}
				ctx.cfg.PreloadAhead = n
				return s.save()
			}},

		{head: ""},
		{head: "downloads"},
		{label: "download location", sub: "where D on a stream saves to", badge: orDash(c.DownloadDir), act: func() tea.Cmd {
			return s.prompt("download location", store.DefaultDownloadDir(), ctx.cfg.DownloadDir, func(v string) tea.Cmd {
				v = store.ExpandPath(v)
				if abs, err := filepath.Abs(v); v != "" && err == nil {
					v = abs // or it would move with the folder the app is started in
				}
				ctx.cfg.DownloadDir = v
				return s.save()
			}, "~ and environment variables are expanded", "folders are created as needed")
		}},
		{label: "organise downloads", sub: "off saves everything flat", badge: onOff(c.DownloadFolders), act: func() tea.Cmd {
			ctx.cfg.DownloadFolders = !ctx.cfg.DownloadFolders
			return s.save()
		}},
		{label: "use aria2c", sub: bad("4 connections per file · at your own risk, some debrid services may flag accounts for it"),
			badge: aria2Badge(c.Aria2), act: func() tea.Cmd {
				ctx.cfg.Aria2 = !ctx.cfg.Aria2
				if ctx.cfg.Aria2 && !download.Aria2Found() {
					return tea.Batch(s.save(), toastErr("aria2c isn't installed — downloads will fail until it is"))
				}
				return s.save()
			}},
		{label: "movie filename", sub: orDash(c.MoviePattern), act: func() tea.Cmd {
			return s.prompt("movie filename", store.DefaultMoviePattern, ctx.cfg.MoviePattern, func(v string) tea.Cmd {
				ctx.cfg.MoviePattern = v
				return s.save()
			}, "placeholders: {title} {year}", "/ makes a folder · extension is added for you")
		}},
		{label: "episode filename", sub: orDash(c.EpisodePattern), act: func() tea.Cmd {
			return s.prompt("episode filename", store.DefaultEpisodePattern, ctx.cfg.EpisodePattern, func(v string) tea.Cmd {
				ctx.cfg.EpisodePattern = v
				return s.save()
			}, "placeholders: {show} {season} {episode} {title} {year}",
				"/ makes a folder · extension is added for you")
		}},

		{head: ""},
		{head: "advanced"},
		{label: "mpv path", badge: orDash(c.MpvPath), act: func() tea.Cmd {
			return s.prompt("mpv path", "mpv", ctx.cfg.MpvPath, func(v string) tea.Cmd {
				ctx.cfg.MpvPath = store.ExpandPath(v)
				return s.save()
			}, "leave blank to use `mpv` from PATH", "~ and environment variables are expanded", "detected: "+orDash(store.DetectMpv()))
		}},
		{label: "mpv title", sub: "default is the release name, formatted is Show - S03E01",
			badge: orDash(c.MpvTitle), act: func() tea.Cmd {
				ctx.cfg.MpvTitle = poster.NextMpvTitle(ctx.cfg.MpvTitle)
				return s.save()
			}},
		{label: "movie mpv command", sub: "sent to mpv once per window when a movie first plays", badge: orDash(c.MpvCmdMovie), act: func() tea.Cmd {
			return s.prompt("movie mpv command", "apply-profile movie", ctx.cfg.MpvCmdMovie, func(v string) tea.Cmd {
				ctx.cfg.MpvCmdMovie = strings.TrimSpace(v)
				return s.save()
			}, mpvCmdHelp...)
		}},
		{label: "show mpv command", sub: "sent to mpv once per window when a show first plays", badge: orDash(c.MpvCmdShow), act: func() tea.Cmd {
			return s.prompt("show mpv command", "apply-profile show", ctx.cfg.MpvCmdShow, func(v string) tea.Cmd {
				ctx.cfg.MpvCmdShow = strings.TrimSpace(v)
				return s.save()
			}, mpvCmdHelp...)
		}},
		{label: "anime mpv command", sub: "sent to mpv once per window when an anime first plays", badge: orDash(c.MpvCmdAnime), act: func() tea.Cmd {
			return s.prompt("anime mpv command", "script-binding anime-profile", ctx.cfg.MpvCmdAnime, func(v string) tea.Cmd {
				ctx.cfg.MpvCmdAnime = strings.TrimSpace(v)
				return s.save()
			}, mpvCmdHelp...)
		}},
		{label: "omdb key", sub: "episode titles for imdb shows", badge: orDash(c.OmdbKey), act: func() tea.Cmd {
			return s.prompt("omdb key", "trilogy", ctx.cfg.OmdbKey, func(v string) tea.Cmd {
				ctx.cfg.OmdbKey = v
				return s.save()
			})
		}},
		{label: "check for updates", sub: "ask github for a newer release when settings opens", badge: onOff(c.UpdateChecks), act: func() tea.Cmd {
			ctx.cfg.UpdateChecks = !ctx.cfg.UpdateChecks
			s.update = update.Info{}
			if ctx.cfg.UpdateChecks {
				return tea.Batch(s.save(), update.Check())
			}
			return s.save()
		}},
		{label: "poster protocol", sub: "how posters are drawn", badge: orDash(c.KittyMode),
			act: func() tea.Cmd {
				ctx.cfg.KittyMode = poster.NextKittyMode(ctx.cfg.KittyMode)
				poster.Gen++ // redraw through whichever path now applies
				return s.save()
			}},
	}...)

	items := make([]Item, len(s.rows))
	for i, r := range s.rows {
		if r.act == nil {
			items[i] = Item{Header: true, Label: r.head}
			continue
		}
		items[i] = Item{Label: bold(r.label), Sub: r.sub, Badge: r.badge}
	}
	s.list.SetItems(items)
	// Signing in or out changes the account rows: the cursor goes to the first.
	// Otherwise it stays on its row, wherever that is now.
	if s.built && in != s.signedIn {
		s.list.Focus(1)
	} else if on != "" {
		s.list.Focus(slices.IndexFunc(s.rows, func(r settingRow) bool { return r.label == on }))
	}
	s.signedIn, s.built = in, true
}

func (s *settingsScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	if m, ok := msg.(update.CheckedMsg); ok {
		if ctx.cfg.UpdateChecks { // one still in flight when they were turned off
			s.update = m.Info
		}
		return s, nil
	}
	if m, ok := msg.(installedMsg); ok {
		switch {
		case update.IsUpToDate(m.err):
			s.update.State = update.Current
		case m.err == nil:
			s.update = update.Info{State: update.Installed, Latest: m.tag}
		}
		return s, nil
	}

	if k, ok := msg.(tea.KeyMsg); ok {
		// Before the list, which pages on left/right. Not while typing a filter.
		if key := k.String(); !s.list.Typing() && (key == "left" || key == "right") {
			if i := s.list.Selected(); i >= 0 && i < len(s.rows) && s.rows[i].step != nil {
				dir := 1
				if key == "left" {
					dir = -1
				}
				return s, s.rows[i].step(dir)
			}
		}

		if consumed, cmd := s.list.Update(msg); consumed {
			return s, cmd
		}
		switch k.String() {
		case "u":
			if s.update.State == update.Available && !installing {
				installing = true
				return s, tea.Batch(toast("updating to "+s.update.Latest+"…"), func() tea.Msg {
					tag, err := update.Install(nil)
					return installedMsg{tag, err}
				})
			}
		case "enter":
			if i := s.list.Selected(); i >= 0 && i < len(s.rows) && s.rows[i].act != nil {
				return s, s.rows[i].act()
			}
		case "esc", "backspace":
			return s, pop()
		case "q":
			return s, popRoot()
		}
	}
	return s, nil
}

func (s *settingsScreen) View() string {
	// Version alongside the config path: the two things you'd want to quote
	// when something's wrong, and the one place you'd think to look for them.
	left := "  " + stSub.Render(store.CfgFile())
	right := stHint.Render(store.AppName+" ") + stKey.Render(update.Version)

	head := left
	if gap := s.w - lipgloss.Width(left) - lipgloss.Width(right) - 2; gap > 1 {
		head += strings.Repeat(" ", gap) + right
	}

	out := fitLine(head, s.w) + "\n" + s.list.View()

	// At the foot rather than the header: it's the least urgent thing here,
	// and nothing about it should pull attention while you're changing a
	// setting.
	if line := updateLine(s.update); line != "" {
		out += "\n  " + line
	}
	return out
}

func oneTwo(two bool) string {
	if two {
		return "two"
	}
	return "one"
}

func imdbKitsu(kitsu bool) string {
	if kitsu {
		return "kitsu"
	}
	return "imdb"
}
