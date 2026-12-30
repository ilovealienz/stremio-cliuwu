package ui

import (
	"errors"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/poster"
	"stremio-cliuwu/internal/store"
)

// profilesScreen picks which of the account's profiles to use: right after
// signing in, or to switch.
type profilesScreen struct {
	baseScreen
	id    poster.AsyncID
	sess  account.Session
	fresh bool // not signed in yet: leaving gives the sign-in up
	list  listModel
	items []account.Profile
	busy  busy
	err   string
}

type profilesMsg struct {
	id    poster.AsyncID
	items []account.Profile
	err   error
}

type profileOpenedMsg struct {
	id    poster.AsyncID
	s     account.Session
	err   error
	unpin *account.Profile // opened without a pin
}

// signedInAsMsg closes the sign-in screens and syncs.
type signedInAsMsg struct {
	text  string
	first bool // nothing here is from the account yet
}

func newProfilesScreen(sess account.Session, fresh bool) *profilesScreen {
	l := newList()
	l.Empty = ""
	return &profilesScreen{sess: sess, fresh: fresh, list: l, busy: newBusy("")}
}

func (s *profilesScreen) Init() tea.Cmd { return s.load() }

func (s *profilesScreen) Title() string { return "who's watching?" }

func (s *profilesScreen) Typing() bool { return s.list.Typing() }

func (s *profilesScreen) SetSize(w, h int) {
	s.baseScreen.SetSize(w, h)
	s.list.SetSize(w, h-2)
}

func (s *profilesScreen) Footer() string {
	back := "back"
	if s.fresh {
		back = "cancel sign-in"
	}
	return keyHint([2]string{"enter", "pick"}, [2]string{"r", "reload"}, [2]string{"b/esc", back})
}

func (s *profilesScreen) load() tea.Cmd {
	s.id, s.err = poster.NewAsyncID(), ""
	id, sess := s.id, s.sess
	return tea.Batch(s.busy.start("getting the profiles…"), func() tea.Msg {
		ps, err := account.Profiles(sess)
		return profilesMsg{id: id, items: ps, err: err}
	})
}

func (s *profilesScreen) rebuild() {
	items := make([]Item, len(s.items))
	for i, p := range s.items {
		it := Item{Label: bold(p.Name)}
		if p.Main {
			it.Sub = "main"
		}
		switch {
		case p.Locked:
			it.Dim, it.Badge = true, grey("over your plan's limit")
		case !s.fresh && p.ID == s.sess.ID:
			it.Badge = good("watching")
		case p.HasPIN:
			it.Badge = grey("pin")
		}
		items[i] = it
	}
	s.list.SetItems(items)
}

const stopFirst = "stop what's playing first (X)"

var mpvOpen = func() bool { return ctx.player != nil && ctx.player.Open() } // tests swap it

// blocked is why the account or profile can't change now, "" if it can.
func blocked() string {
	switch {
	case mpvOpen():
		return stopFirst
	case syncing.Load() || writing.Load() > 0:
		return "wait for the sync to finish"
	}
	return ""
}

func (s *profilesScreen) pick(p account.Profile) tea.Cmd {
	switch {
	case p.Locked:
		return toastErr(p.Name + " is over your plan's limit")
	case !s.fresh && p.ID == s.sess.ID && !account.Expired():
		return pop()
	}
	if why := blocked(); why != "" {
		return toastErr(why)
	}
	if !p.HasPIN {
		return s.open(p, "")
	}
	return s.askPIN(p)
}

func (s *profilesScreen) askPIN(p account.Profile) tea.Cmd {
	pin := newPrompt("pin for "+p.Name, "4 digits", "", func(pin string) tea.Cmd {
		if pin == "" {
			return nil
		}
		return s.open(p, pin)
	})
	pin.ask = "type the pin for " + p.Name
	pin.ti.EchoMode = textinput.EchoPassword
	return push(pin)
}

func (s *profilesScreen) open(p account.Profile, pin string) tea.Cmd {
	s.id, s.err = poster.NewAsyncID(), ""
	id, sess := s.id, s.sess
	return tea.Batch(s.busy.start("opening "+p.Name+"…"), func() tea.Msg {
		to, err := account.OpenProfile(sess, p, pin)
		if err == nil {
			account.Flush(5 * time.Second) // what waits for the one being left
		}
		m := profileOpenedMsg{id: id, s: to, err: err}
		if pin == "" {
			m.unpin = &p
		}
		return m
	})
}

// opened switches here, on the UI goroutine, so no key pressed for one
// profile lands in the other.
func (s *profilesScreen) opened(to account.Session) tea.Cmd {
	was, why := account.Current(), blocked()
	if why == "" {
		if err := account.SignIn(to); err != nil {
			why = err.Error()
		}
	}
	if why != "" {
		s.err = why
		account.EndProfile(to)
		return nil
	}
	if len(ctx.refs.Items) > 0 {
		store.ForgetRemoved(ctx.refs) // since it was last open
	}
	m := signedInAsMsg{"watching as " + to.Label(), s.fresh && newHere(was, to) || askAgain(to)}
	return func() tea.Msg { return m }
}

func (s *profilesScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch m := msg.(type) {
	case profilesMsg:
		if m.id != s.id {
			return s, nil
		}
		s.busy.stop()
		if m.err != nil {
			s.err = m.err.Error()
			return s, nil
		}
		s.items = m.items
		s.rebuild()
		for i, p := range s.items {
			if p.ID == s.sess.ID {
				s.list.Focus(i)
			}
		}
		return s, nil

	case profileOpenedMsg:
		if m.id != s.id {
			if m.err == nil {
				account.EndProfile(m.s)
			}
			return s, nil
		}
		s.busy.stop()
		if m.err != nil {
			s.err = m.err.Error()
			if errors.Is(m.err, account.ErrPIN) {
				if m.unpin != nil { // it got one since the list was read
					s.err = ""
					return s, s.askPIN(*m.unpin)
				}
				s.err = "wrong pin"
			}
			return s, nil
		}
		return s, s.opened(m.s)

	case tea.KeyMsg:
		switch k := m.String(); {
		case s.list.Typing():
		case k == "esc" || k == "backspace":
			s.HandleBack()
			return s, pop()
		case s.busy.on:
			return s, nil
		case k == "r":
			return s, s.load()
		case k == "enter":
			if i := s.list.Selected(); i >= 0 && i < len(s.items) {
				return s, s.pick(s.items[i])
			}
			return s, nil
		}
		if consumed, cmd := s.list.Update(msg); consumed {
			return s, cmd
		}
	}
	return s, s.busy.update(msg)
}

// HandleBack tidies up on the way out, for the global back key too.
func (s *profilesScreen) HandleBack() bool {
	s.id = poster.NewAsyncID() // one still opening isn't switched to
	if s.fresh {
		account.Discard(s.sess)
	}
	return false
}

func (s *profilesScreen) View() string {
	var b strings.Builder
	switch {
	case s.busy.on:
		b.WriteString(s.busy.view())
	case s.err != "":
		b.WriteString("  " + bad(s.err))
	}
	b.WriteString("\n\n")
	if len(s.items) > 0 {
		b.WriteString(s.list.View())
	}
	return b.String()
}
