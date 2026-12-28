package ui

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// putLog notes the library writes going past.
type putLog struct {
	mu   sync.Mutex
	next http.RoundTripper
	puts string
}

func (p *putLog) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/datastorePut") {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		p.mu.Lock()
		p.puts += string(b)
		p.mu.Unlock()
	}
	return p.next.RoundTrip(r)
}

// History that was here before a sign-in, and not uploaded, isn't sent by
// signing out with "remove" either.
func TestSignOutRemoveSendsOnlyItsOwn(t *testing.T) {
	r, f := profileApp(t)
	store.AddHistory(store.HistoryEntry{ID: "tt7001", Type: "movie", Name: "Mine", VideoID: "tt7001"}, 100)
	store.UpdatePosition("tt7001", 5400, 5400)
	log := &putLog{next: stremio.HTTPClient.Transport}
	stremio.HTTPClient.Transport = log
	t.Cleanup(func() { stremio.HTTPClient.Transport = log.next })

	r.keys("c")
	r.row("sign in")
	r.waitView("AB12")
	r.password()
	r.pickProfile(0)
	r.waitView("send this device's history")
	r.keys("n")
	r.waitView("sign out")
	store.ToggleFav(store.Favourite{ID: "tt7001", Type: "movie", Name: "Mine"}) // the account's, unlike its history

	r.row("sign out")
	r.waitView("sign out of")
	r.keys("y")
	r.waitView("also remove the 2 titles")
	r.keys("y")
	r.waitView("titles removed")
	f.waitEnded(t) // before the transport is put back
	if account.Current().Key != "" {
		t.Error("still signed in")
	}
	if ls := store.LocalTitles(); len(ls) != 1 || ls[0].ID != "tt7001" {
		t.Errorf("left here: %+v", ls)
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	if strings.Contains(log.puts, "tt7001") {
		t.Errorf("sent to the account: %s", log.puts)
	}
}

// Nor is what was watched signed out of a title the account has.
func TestSignOutRemoveKeepsWhatWasTurnedDown(t *testing.T) {
	r, f := profileApp(t)
	film := store.HistoryEntry{ID: "tt7002", Type: "movie", Name: "Both", VideoID: "tt7002"}
	signIn := func() {
		r.row("sign in")
		r.waitView("AB12")
		r.password()
		r.pickProfile(0)
	}
	r.keys("c")
	signIn()
	r.waitView("sign out")
	store.AddHistory(film, 100)
	store.UpdatePosition("tt7002", 1000, 5400)
	account.SignOut(false)
	store.UpdatePosition("tt7002", 1000, 5400)
	store.AddHistory(film, 100)
	r.keys("b", "c")
	f.waitEnded(t)

	log := &putLog{next: stremio.HTTPClient.Transport}
	stremio.HTTPClient.Transport = log
	t.Cleanup(func() { stremio.HTTPClient.Transport = log.next })
	signIn()
	r.waitView("send this device's history")
	r.keys("n")
	r.waitView("sign out")
	r.row("sign out")
	r.waitView("sign out of")
	r.keys("y")
	r.waitView("also remove the 1 titles")
	r.keys("y")
	r.waitView("titles removed")
	f.waitEnded(t)
	log.mu.Lock()
	defer log.mu.Unlock()
	if strings.Contains(log.puts, "tt7002") {
		t.Errorf("sent to the account: %s", log.puts)
	}
	if ls := store.LocalTitles(); !slices.ContainsFunc(ls, func(l store.Local) bool { return l.ID == "tt7002" }) {
		t.Errorf("left here: %+v", ls)
	}
}
