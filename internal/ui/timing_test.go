package ui

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// slowList holds back the account's list of titles until let go.
type slowList struct {
	next  http.RoundTripper
	asked chan struct{} // closed at the first ask
	once  sync.Once
	let   chan struct{}
}

func (s *slowList) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/datastoreMeta") {
		s.once.Do(func() { close(s.asked) })
		<-s.let
	}
	return s.next.RoundTrip(r)
}

func holdList(t *testing.T) *slowList {
	s := &slowList{next: stremio.HTTPClient.Transport, asked: make(chan struct{}), let: make(chan struct{})}
	stremio.HTTPClient.Transport = s
	t.Cleanup(func() { stremio.HTTPClient.Transport = s.next })
	return s
}

func signedInApp(t *testing.T) (*run, *profileAPI) {
	r, f := profileApp(t)
	r.keys("c")
	r.row("sign in")
	r.waitView("AB12")
	r.password()
	r.pickProfile(0)
	r.waitView("sign out")
	for end := time.Now().Add(5 * time.Second); len(store.LocalTitles()) == 0 && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		r.drain()
	}
	return r, f
}

func signOutRemove(r *run) {
	r.row("sign out")
	r.waitView("sign out of")
	r.keys("y")
	r.waitView("also remove the 1 titles")
	r.keys("y")
}

// A film started while signing out still syncs would go on to the next
// account.
func TestFilmStartedWhileSigningOut(t *testing.T) {
	r, _ := signedInApp(t)
	s := holdList(t)
	was := mpvOpen
	t.Cleanup(func() { mpvOpen = was })
	signOutRemove(r)
	<-s.asked
	mpvOpen = func() bool { return true }
	close(s.let)
	r.waitView("stop what's playing first")
	if account.Current().Key == "" || len(store.LocalTitles()) != 1 {
		t.Errorf("signed out, %d titles left", len(store.LocalTitles()))
	}
}

// The question about this device's history comes once the account is read,
// which can be in the middle of typing something else.
func TestTypingDoesntAnswerTheUpload(t *testing.T) {
	r, _ := profileApp(t)
	s := newChoice("a", "b", "upload", "not now", func() tea.Cmd { t.Error("uploaded"); return nil }, nil)
	ask := askUpload(make([]store.Local, 2), "")().(pushMsg).s.(*confirmScreen)
	s.asked = ask.asked
	r.a.Update(pushMsg{s})
	r.keys("y", "enter")
	r.waitView("not now")
	time.Sleep(freshPress)
	yes := false
	s.onYes = func() tea.Cmd { yes = true; return nil }
	r.keys("y")
	if !yes {
		t.Error("can't say yes")
	}
}

// Signed out before the account was read: there is no one to send it to.
func TestNoUploadQuestionOnceSignedOut(t *testing.T) {
	r, _ := profileApp(t)
	store.AddHistory(store.HistoryEntry{ID: "tt7003", Type: "movie", Name: "Mine", VideoID: "tt7003"}, 100)
	account.SignIn(account.Session{Key: "main-key", ID: "main", Linked: true})
	s := holdList(t)
	got := make(chan tea.Msg, 1)
	go func() { got <- firstSync()() }()
	<-s.asked
	account.SignOut(false)
	close(s.let)
	if m, ok := (<-got).(uploadAskMsg); ok {
		t.Errorf("asks to send %d titles", len(m.titles))
	}
	_ = r
}

// Signed out behind the question: the history on screen isn't the one asked
// about.
func TestClearAsksForOneHistory(t *testing.T) {
	r, _ := signedInApp(t)
	r.keys("b", "h")
	r.keys("D")
	r.waitView("clear the entire watch history")
	account.SignOut(false)
	store.AddHistory(store.HistoryEntry{ID: "tt7004", Type: "movie", Name: "Mine", VideoID: "tt7004"}, 100)
	r.keys("1")
	r.waitView("nothing was cleared")
	if len(store.LocalTitles()) == 0 {
		t.Error("cleared")
	}
}
