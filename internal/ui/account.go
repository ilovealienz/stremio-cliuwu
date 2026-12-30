package ui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"rsc.io/qr"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/poster"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// accountScreen signs in to a Stremio account, the way the TV apps do: a code
// to approve in a browser, or email and password.
type accountScreen struct {
	baseScreen
	id   poster.AsyncID
	link *account.Link
	qr   string
	busy busy
	err  string

	renewed int  // codes made after one ran out
	stale   bool // stopped making them: nobody is approving
}

type linkMsg struct {
	id   poster.AsyncID
	link account.Link
	err  error
}

type linkPollMsg struct{ id poster.AsyncID }

type linkReadMsg struct {
	id  poster.AsyncID
	key string
	err error
}

type signedInMsg struct {
	id  poster.AsyncID
	s   account.Session
	err error
}

// How often to ask whether the code has been approved.
const linkPoll = 3 * time.Second

// How often, and how far apart, to ask again who a new key belongs to.
const (
	whoTries = 3
	whoWait  = time.Second
)

// maxRenew caps fresh codes on an unattended screen, so it stops polling.
const maxRenew = 1

// needSignIn is true with an expired sign-in too, which a new one replaces.
func needSignIn() bool { return account.Current().Key == "" || account.Expired() }

func newAccountScreen() *accountScreen {
	return &accountScreen{busy: newBusy("")}
}

func (s *accountScreen) Init() tea.Cmd {
	if !needSignIn() {
		s.busy.stop() // nothing to wait for: no code needed
		return nil
	}
	return s.newCode()
}

func (s *accountScreen) Title() string { return "stremio account" }

func (s *accountScreen) Footer() string {
	if !needSignIn() {
		return keyHint([2]string{"b/esc", "back"})
	}
	return keyHint([2]string{"e", "email and password"}, [2]string{"r", "new code"}, [2]string{"b/esc", "back"})
}

func (s *accountScreen) newCode() tea.Cmd {
	s.id = poster.NewAsyncID()
	s.link, s.qr, s.err = nil, "", ""
	id := s.id
	return tea.Batch(s.busy.start("getting a code…"), func() tea.Msg {
		l, err := account.NewLink()
		return linkMsg{id: id, link: l, err: err}
	})
}

// resume picks the polling up again after another screen was on top.
func (s *accountScreen) resume() tea.Cmd {
	if s.link == nil || !needSignIn() {
		return nil
	}
	s.id = poster.NewAsyncID()
	return s.poll()
}

func (s *accountScreen) poll() tea.Cmd {
	id := s.id
	return tea.Tick(linkPoll, func(time.Time) tea.Msg { return linkPollMsg{id: id} })
}

func (s *accountScreen) finish(sess account.Session, err error) tea.Cmd {
	s.busy.stop()
	was := account.Current()
	if err == nil && was.Key != "" {
		// Someone unknown would be taken for another account, and what waits
		// for this one dropped.
		why := blocked()
		if why == "" && sess.ID == "" {
			why = "couldn't look up the account, try again"
		}
		if why != "" {
			err = errors.New(why)
			account.Discard(sess)
		}
	}
	if err == nil {
		err = account.SignIn(sess)
	}
	if err != nil {
		s.err = err.Error()
		return nil
	}
	return tea.Sequence(pop(), toast("signed in as "+sess.Label()), syncProfile(newHere(was, sess)))
}

func (s *accountScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch m := msg.(type) {
	case linkMsg:
		if m.id != s.id {
			return s, nil
		}
		s.busy.stop()
		if m.err != nil {
			s.err = m.err.Error()
			return s, nil
		}
		s.link = &m.link
		s.qr = qrBlock(m.link.URL)
		return s, s.poll()

	case linkPollMsg:
		if m.id != s.id || s.link == nil {
			return s, nil
		}
		if time.Now().After(s.link.Expires) {
			if s.renewed >= maxRenew {
				s.link, s.qr, s.stale = nil, "", true
				return s, nil
			}
			s.renewed++
			return s, s.newCode()
		}
		code := s.link.Code
		return s, func() tea.Msg {
			key, err := account.ReadLink(code)
			return linkReadMsg{id: m.id, key: key, err: err}
		}

	case linkReadMsg:
		if m.id != s.id {
			return s, nil
		}
		if m.err != nil || m.key == "" {
			return s, s.poll() // a failed read is tried again, like a pending one
		}
		s.link = nil
		key := m.key
		return s, tea.Batch(s.busy.start("signing in…"), func() tea.Msg {
			sess, err := account.Who(key)
			for i := 0; i < whoTries && err != nil && !errors.Is(err, account.ErrSession); i++ {
				time.Sleep(whoWait) // without an answer there are no profiles to pick from
				sess, err = account.Who(key)
			}
			if err != nil {
				sess.Key = key // it works either way; don't make them approve again
			}
			sess.Linked = true
			return signedInMsg{id: m.id, s: sess}
		})

	case signedInMsg:
		if m.id != s.id {
			return s, nil
		}
		if m.err == nil && m.s.Profile != "" && m.s.Parent == "" { // it has more than one
			s.busy.stop()
			return s, push(newProfilesScreen(m.s, true))
		}
		return s, s.finish(m.s, m.err)

	case tea.KeyMsg:
		signedIn := !needSignIn()
		switch m.String() {
		case "r":
			if !signedIn {
				s.renewed, s.stale = 0, false
				return s, s.newCode()
			}
		case "e":
			if !signedIn {
				s.id = poster.NewAsyncID() // stops the code
				s.link, s.qr = nil, ""
				s.busy.stop()
				return s, push(newPrompt("email", "you@example.com", "", func(email string) tea.Cmd {
					if email == "" {
						return nil
					}
					pw := newPrompt("password", "your stremio password", "", func(pw string) tea.Cmd {
						if pw == "" {
							return nil
						}
						s.id = poster.NewAsyncID()
						id := s.id
						return tea.Batch(s.busy.start("signing in…"), func() tea.Msg {
							sess, err := account.Login(email, pw)
							return signedInMsg{id: id, s: sess, err: err}
						})
					})
					pw.ti.EchoMode = textinput.EchoPassword
					return push(pw)
				}))
			}
		case "esc", "backspace":
			return s, pop()
		}
	}
	return s, s.busy.update(msg)
}

func (s *accountScreen) View() string {
	var b strings.Builder
	line := func(t string) { b.WriteString("  " + t + "\n") }
	if !needSignIn() {
		line("signed in as " + bold(account.Current().Label()))
		line("")
		line(grey("what you play here shows in continue watching on stremio"))
		return b.String()
	}
	if s.err != "" {
		line(bad(s.err))
		line("")
	}
	if s.link == nil {
		if s.busy.on {
			return b.String() + s.busy.view()
		}
		if s.stale {
			line(grey("the code ran out"))
		}
		line(grey("r for a sign-in code · e for email and password"))
		return b.String()
	}
	wrap := lipgloss.NewStyle()
	if s.w > 0 {
		wrap = wrap.Width(max(10, s.w-3))
	}
	how := func(start string) []string {
		return strings.Split(wrap.Render(start+accent(s.link.URL)+" in a browser signed in to stremio.com, and approve "+bold(s.link.Code)), "\n")
	}
	code := strings.Split(s.qr, "\n")
	text := how("scan the code, or open ")
	if s.h > 0 && (len(text)+1+len(code) > s.h+1 || lipgloss.Width(code[0])+2 > s.w) { // its white edge can go
		text, code = how("open "), nil // part of one can't be scanned
	}
	for _, l := range text {
		line(l)
	}
	line("")
	for _, l := range code {
		line(l)
	}
	if code != nil {
		line("")
	}
	line(grey("waiting for approval · the code lasts 5 minutes"))
	return b.String()
}

// Exact black and white: palette colours 0 and 15 follow the terminal theme.
var qrStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#000000")).Background(lipgloss.Color("#ffffff"))

// qrBlock draws a QR code two rows to a line, dark on light so phones can read
// it on a dark terminal too.
func qrBlock(text string) string {
	c, err := qr.Encode(text, qr.L)
	if err != nil {
		return ""
	}
	const quiet = 2
	n := c.Size + 2*quiet
	dark := func(x, y int) bool { return c.Black(x-quiet, y-quiet) }
	// Without colours it would be drawn in the terminal's own, so inside out
	// on a dark one.
	plain := lipgloss.ColorProfile() == termenv.Ascii
	var out strings.Builder
	var row strings.Builder
	for y := 0; y < n; y += 2 {
		row.Reset()
		for x := 0; x < n; x++ {
			switch top, bot := dark(x, y), y+1 < n && dark(x, y+1); {
			case top && bot:
				row.WriteString("█")
			case top:
				row.WriteString("▀")
			case bot:
				row.WriteString("▄")
			default:
				row.WriteString(" ")
			}
		}
		if y > 0 {
			out.WriteByte('\n')
		}
		if plain {
			out.WriteString("\x1b[30;47m" + row.String() + cReset)
			continue
		}
		out.WriteString(qrStyle.Render(row.String()))
	}
	return out.String()
}

type pulledMsg struct{}

// pullCmd reads what changed on the account, unless something is playing.
func pullCmd() tea.Cmd {
	if !accountOn() || ctx.player != nil && ctx.player.State().Alive {
		return nil
	}
	return func() tea.Msg {
		if n, _ := account.Pull(false); n > 0 {
			return pulledMsg{}
		}
		return nil
	}
}

// toggleFav favourites a title here, and a whole one on the account too.
func toggleFav(f store.Favourite) bool {
	on := store.ToggleFav(f)
	libraryPush(f, on)
	return on
}

func libraryPush(f store.Favourite, on bool) {
	if f.Season == 0 {
		account.Library(account.Track{ShowID: f.ID, VideoID: f.ID, Name: f.Name, Type: f.Type}, on)
	}
}

type uploadAskMsg struct {
	titles []store.Local
	key    string // who they were listed for
}

// firstSync takes in the account, then offers to send this device's
// history up.
func firstSync() tea.Cmd {
	return func() tea.Msg {
		key := account.Current().Key
		wholeShows()
		had := len(store.LocalTitles()) > 0
		_, err := account.PullNow()
		if !had { // all of it came from the account
			if err != nil && !errors.Is(err, account.ErrSession) { // which says so itself
				return tea.BatchMsg{func() tea.Msg { return pulledMsg{} }, toastErr("couldn't read your stremio history: " + err.Error())}
			}
			return pulledMsg{}
		}
		if account.Current().Key != key {
			return pulledMsg{} // signed out meanwhile
		}
		titles := slices.DeleteFunc(store.LocalTitles(), func(l store.Local) bool {
			return !account.Handles(l.Type, l.ID) || !account.Mine(l)
		})
		if len(titles) > 0 {
			return uploadAskMsg{titles, key}
		}
		return pulledMsg{}
	}
}

// newHere reports a sign-in to someone else than was, or never synced here.
// The same one again has nothing to ask: what changed since waits already.
func newHere(was, to account.Session) bool {
	return was.Tag() != to.Tag() || askAgain(to)
}

// askAgain reports that to's history never came here whole, or that the upload
// was cut short.
func askAgain(to account.Session) bool {
	return !store.Synced() || store.NeverSynced() || cutUpload.Load() == to.Tag()
}

// cutUpload is the tag of the account whose sign-in ran out during the upload.
var cutUpload atomic.Value

// syncProfile takes in a profile just opened. first is one never synced here,
// which is done whatever the setting.
func syncProfile(first bool) tea.Cmd {
	if first {
		return firstSync()
	}
	return func() tea.Msg {
		account.Pull(true)
		return pulledMsg{}
	}
}

func askUpload(titles []store.Local, key string) tea.Cmd {
	cutUpload.Store("")
	msg := fmt.Sprintf("send this device's history and favourites (%d titles) to your stremio account? nothing there is removed.", len(titles))
	c := newChoice("stremio account", msg, "upload", "not now", func() tea.Cmd {
		addons, who := ctx.addons, account.Current()
		if who.Key != key {
			return nil
		}
		return tea.Batch(toast("uploading…"), func() tea.Msg {
			if !syncing.Swap(true) { // no switching profile meanwhile
				defer syncing.Store(false)
			}
			n, err := account.Upload(titles, episodesFrom(addons))
			if errors.Is(err, account.ErrSession) {
				cutUpload.Store(who.Tag())
			}
			if err != nil {
				return toastMsg{text: "stremio: " + err.Error(), isErr: true}
			}
			return toastMsg{text: fmt.Sprintf("uploaded %d titles to stremio", n)}
		})
	}, nil)
	c.asked = time.Now()
	return push(c)
}

type syncedMsg struct {
	in, out int
	err     error
}

// syncing guards against a second sync now while one runs.
var syncing atomic.Bool

// writing counts the other writes to the account under way. They are for the
// profile open when they began, so switching waits for them.
var writing atomic.Int32

// startSync pulls the account in and sends up what is newer here.
func startSync() tea.Cmd {
	if syncing.Swap(true) {
		return nil
	}
	addons, key := ctx.addons, account.Current().Key
	return func() tea.Msg {
		in, out, err := syncNow(addons, key, false)
		return syncedMsg{in, out, err}
	}
}

// syncNow syncs now. own leaves out what was watched signed out, which may be
// someone else's, or not wanted on the account. key is who it's for.
func syncNow(addons []stremio.Addon, key string, own bool) (in, out int, err error) {
	account.Identify(true) // before the titles are read, as it can change their tags
	wholeShows()
	if account.Current().Key != key {
		return 0, 0, account.ErrSession // someone else signed in meanwhile
	}
	tag := account.Current().Tag()
	titles := slices.DeleteFunc(store.LocalTitles(), func(l store.Local) bool {
		return !account.Handles(l.Type, l.ID) || own && (l.Acc != tag || l.Out > 0 || !l.Synced && l.At > 0)
	})
	return account.SyncNow(titles, episodesFrom(addons))
}

// wholeShows has history number the anime parts watched while their show
// didn't load, before it goes up. It gives up once an addon keeps failing.
func wholeShows() {
	down := 0
	for _, id := range store.PartIDs() {
		videos := animeEpisodes(id)
		if len(videos) == 0 || videos[0].Part {
			if down++; down == 3 {
				return
			}
		}
		store.Whole(id, videos)
	}
}

// episodesFrom looks up a series' episode list for an upload.
func episodesFrom(addons []stremio.Addon) func(store.Local) []stremio.Video {
	return func(l store.Local) []stremio.Video {
		if account.Kitsu.Load() && l.Source == "anime" && strings.HasPrefix(l.ID, "tt") {
			// Kept so by 0.6.9.6. Cinemeta's list doesn't say which kitsu entry
			// an episode is of, and it would go under the imdb id.
			if videos, ok := stremio.KitsuShow(addons, l.ID); ok {
				return videos
			}
		}
		return stremio.GetSeriesMeta(addons, stremio.Meta{ID: l.ID, Type: l.Type, Name: l.Name, Source: l.Source, Base: l.Base}).Videos
	}
}

// metaAddons is ctx.addons for pulls, which run off the UI goroutine.
var metaAddons atomic.Pointer[[]stremio.Addon]

func animeEpisodes(id string) []stremio.Video {
	a := metaAddons.Load()
	if a == nil {
		return nil
	}
	return stremio.GetSeriesMeta(*a, stremio.Meta{ID: id, Type: "series", Source: "anime"}).Videos
}

// signOut asks whether this account's titles stay on this device, as on a
// shared one they shouldn't. They go only once all of them are on the
// account: a failed sync keeps them.
func signOut() tea.Cmd {
	tag := account.Current().Tag()
	out := func(drop bool) func() tea.Cmd {
		return func() tea.Cmd {
			if !drop {
				if err := account.SignOut(false); err != nil {
					return toastErr(err.Error())
				}
				return tea.Batch(toast("signed out"), func() tea.Msg { return pulledMsg{} })
			}
			addons, key := ctx.addons, account.Current().Key
			writing.Add(1)
			return tea.Batch(toast("syncing before removing…"), func() tea.Msg {
				defer writing.Add(-1)
				_, _, err := syncNow(addons, key, true)
				if err != nil || account.Waiting() > 0 {
					return toastMsg{text: account.ErrUnsent.Error(), isErr: true}
				}
				if mpvOpen() { // started meanwhile
					return toastMsg{text: "nothing was removed, " + stopFirst, isErr: true}
				}
				if err := account.SignOut(true); err != nil {
					return toastMsg{text: err.Error(), isErr: true}
				}
				store.InvalidateInProgress()
				return signedOutMsg{}
			})
		}
	}
	n := store.AccountTitles(tag, account.Syncable)
	if n == 0 {
		return out(false)()
	}
	msg := fmt.Sprintf("also remove the %d titles synced with %s from this device? they're synced first. what you watched signed out stays.", n, account.Current().Label())
	c := newChoice("sign out", msg, "remove", "keep", out(true), out(false))
	c.defaultNo = true
	return push(c)
}

type signedOutMsg struct{}
