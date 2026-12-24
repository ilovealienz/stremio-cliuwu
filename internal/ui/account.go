package ui

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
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

// maxRenew caps fresh codes on an unattended screen, so it stops polling.
const maxRenew = 1

func newAccountScreen() *accountScreen {
	return &accountScreen{busy: newBusy("")}
}

func (s *accountScreen) Init() tea.Cmd {
	if account.Current().Key != "" {
		s.busy.stop() // nothing to wait for: no code needed
		return nil
	}
	return s.newCode()
}

func (s *accountScreen) Title() string { return "stremio account" }

func (s *accountScreen) Footer() string {
	if account.Current().Key != "" {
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
	if s.link == nil || account.Current().Key != "" {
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
	if err == nil {
		err = account.SignIn(sess)
	}
	if err != nil {
		s.err = err.Error()
		return nil
	}
	return tea.Sequence(pop(), toast("signed in as "+sess.Email), firstSync())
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
			email, err := account.Email(key)
			if err != nil || email == "" {
				email = "your account" // the key works either way; don't make them approve again
			}
			return signedInMsg{id: m.id, s: account.Session{Key: key, Email: email, Linked: true}}
		})

	case signedInMsg:
		if m.id != s.id {
			return s, nil
		}
		return s, s.finish(m.s, m.err)

	case tea.KeyMsg:
		signedIn := account.Current().Key != ""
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
					pw := newPrompt("password", "", "", func(pw string) tea.Cmd {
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
	if sess := account.Current(); sess.Key != "" {
		line("signed in as " + bold(sess.Email))
		if account.Expired() {
			line(bad("sign-in expired") + grey(" · sign out and in again"))
		}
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
	line("scan the code, or open " + accent(s.link.URL))
	line("in a browser signed in to stremio.com, and approve " + bold(s.link.Code))
	line("")
	for _, l := range strings.Split(s.qr, "\n") {
		line(l)
	}
	line("")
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

type uploadAskMsg struct{ titles []store.Local }

// firstSync takes in the account, then offers to send this device's
// history up.
func firstSync() tea.Cmd {
	return func() tea.Msg {
		account.PullNow()
		titles := slices.DeleteFunc(store.LocalTitles(), func(l store.Local) bool {
			return !account.Handles(l.Type, l.ID) || !account.Mine(l)
		})
		if len(titles) > 0 {
			return uploadAskMsg{titles}
		}
		return pulledMsg{}
	}
}

func askUpload(titles []store.Local) tea.Cmd {
	msg := fmt.Sprintf("send this device's history and favourites (%d titles) to your stremio account? nothing there is removed.", len(titles))
	return push(newChoice("stremio account", msg, "upload", "not now", func() tea.Cmd {
		addons := ctx.addons
		return tea.Batch(toast("uploading…"), func() tea.Msg {
			n, err := account.Upload(titles, episodesFrom(addons))
			if err != nil {
				return toastMsg{text: "stremio: " + err.Error(), isErr: true}
			}
			return toastMsg{text: fmt.Sprintf("uploaded %d titles to stremio", n)}
		})
	}, nil))
}

type syncedMsg struct {
	in, out int
	err     error
}

// syncing guards against a second sync now while one runs.
var syncing atomic.Bool

// startSync pulls the account in and sends up what is newer here.
func startSync() tea.Cmd {
	if syncing.Swap(true) {
		return nil
	}
	addons := ctx.addons
	return func() tea.Msg {
		in, out, err := syncNow(addons)
		return syncedMsg{in, out, err}
	}
}

func syncNow(addons []stremio.Addon) (in, out int, err error) {
	titles := slices.DeleteFunc(store.LocalTitles(), func(l store.Local) bool { return !account.Handles(l.Type, l.ID) })
	return account.SyncNow(titles, episodesFrom(addons))
}

// episodesFrom looks up a series' episode list for an upload.
func episodesFrom(addons []stremio.Addon) func(store.Local) []stremio.Video {
	return func(l store.Local) []stremio.Video {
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
				if err := account.SignOut(); err != nil {
					return toastErr(err.Error())
				}
				return tea.Batch(toast("signed out"), func() tea.Msg { return pulledMsg{} })
			}
			addons := ctx.addons
			return tea.Batch(toast("syncing before removing…"), func() tea.Msg {
				_, _, err := syncNow(addons)
				if err != nil || account.Waiting() > 0 {
					return toastMsg{text: "couldn't sync, so nothing was removed and you're still signed in", isErr: true}
				}
				if err := account.SignOut(); err != nil {
					return toastMsg{text: err.Error(), isErr: true}
				}
				store.DropAccount(tag, account.Syncable)
				store.InvalidateInProgress()
				return signedOutMsg{}
			})
		}
	}
	n := store.AccountTitles(tag, account.Syncable)
	if n == 0 {
		return out(false)()
	}
	msg := fmt.Sprintf("also remove the %d titles synced with %s from this device? they're synced first. what you watched signed out stays.", n, account.Current().Email)
	c := newChoice("sign out", msg, "remove", "keep", out(true), out(false))
	c.defaultNo = true
	return push(c)
}

type signedOutMsg struct{}
