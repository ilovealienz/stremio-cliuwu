package ui

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/player"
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

// A sync now that began for someone else doesn't go on for who signed in since.
func TestSyncNowIsForWhoAsked(t *testing.T) {
	r, _ := profileApp(t)
	r.keys("c")
	r.row("sign in")
	r.waitView("AB12")
	r.password()
	r.pickProfile(0)
	r.waitView("sign out")
	if _, _, err := syncNow(nil, "another key", true); !errors.Is(err, account.ErrSession) {
		t.Errorf("err = %v", err)
	}
	if _, _, err := syncNow(nil, account.Current().Key, true); errors.Is(err, account.ErrSession) {
		t.Errorf("its own: %v", err)
	}
}

// What is playing would go on to the next account to sign in.
func TestSignOutWaitsForMpv(t *testing.T) {
	r, _ := profileApp(t)
	r.keys("c")
	r.row("sign in")
	r.waitView("AB12")
	r.password()
	r.pickProfile(0)
	r.waitView("sign out")
	was := mpvOpen
	t.Cleanup(func() { mpvOpen = was })
	mpvOpen = func() bool { return true }
	r.row("sign out")
	r.waitView("stop what's playing first")
	mpvOpen = was
	r.row("sign out")
	r.waitView("sign out of")
}

// Nor may the profile change while mpv is still starting: what was picked for
// one would play in the other.
func TestSwitchWaitsForMpvToStart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	r, _ := profileApp(t)
	r.keys("c")
	r.row("sign in")
	r.waitView("AB12")
	r.password()
	r.pickProfile(0)
	r.waitView("sign out")

	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	c := *ctx.cfg
	c.MpvPath = filepath.Join(t.TempDir(), "mpv")
	os.WriteFile(c.MpvPath, []byte("#!/bin/sh\nsleep 2\nexit 1\n"), 0755)
	ctx.player.SetConfig(c)
	r.do(ctx.player.Play(player.PlayRequest{VideoID: "tt7003", URL: "http://x/a"}), 0)
	if blocked() != stopFirst {
		t.Error("a switch doesn't wait for mpv to start")
	}
	r.waitView("mpv closed right away")
	if why := blocked(); why != "" {
		t.Errorf("still waits: %s", why)
	}
}

// signsIn has someone else sign in as an anime's episodes are read.
type signsIn struct {
	next http.RoundTripper
	once sync.Once
	in   func()
}

func (s *signsIn) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.Contains(r.URL.Path, "/kitsu:7002") {
		s.once.Do(s.in)
		return partAddon{}.RoundTrip(r)
	}
	return s.next.RoundTrip(r)
}

// Nor does one that first waited for the episodes of an anime.
func TestSyncNowIsForWhoAskedAfterAnime(t *testing.T) {
	_, f := profileApp(t)
	f.keys["k1"], f.keys["k2"] = "main", "deez"
	stremio.ClearCaches()
	t.Cleanup(stremio.ClearCaches)
	old, next := metaAddons.Swap(&ctx.addons), stremio.HTTPClient.Transport
	t.Cleanup(func() {
		metaAddons.Store(old)
		stremio.HTTPClient.Transport = next
		clear(f.keys)
	})
	account.SignIn(account.Session{Key: "k1", Email: "a@b.c", Linked: true})
	store.AddHistory(store.HistoryEntry{ID: "kitsu:7002", Type: "series", Name: "Part Two", Source: "anime",
		VideoID: "kitsu:7002:1", Season: 1, Episode: 1, Part: true}, 100)
	asked := false
	stremio.HTTPClient.Transport = &signsIn{next: next, in: func() {
		asked = true
		account.SignIn(account.Session{Key: "k2", Email: "b@b.c", Linked: true})
	}}
	if _, _, err := syncNow(ctx.addons, "k1", true); !errors.Is(err, account.ErrSession) {
		t.Errorf("err = %v", err)
	}
	if !asked {
		t.Error("the episodes weren't read")
	}
}
