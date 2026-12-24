package account

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// kept reports whether path, or what it was moved aside to, still has s.
func kept(path, s string) bool {
	all, _ := filepath.Glob(path + "*")
	for _, f := range all {
		os.Chmod(f, 0600)
		if b, _ := os.ReadFile(f); strings.Contains(string(b), s) {
			return true
		}
	}
	return false
}

// Changes waiting in a file another program has open at launch aren't
// saved over.
func TestHeldPendingKept(t *testing.T) {
	setup(t)
	SetManual(true)
	t.Cleanup(func() { SetManual(false) })
	runs++
	id := fmt.Sprintf("tt71%d", runs)
	Wipe(Track{ShowID: id, VideoID: id, Name: "Film", Type: "movie"})

	mu.Lock()
	marks = nil // quit and start again
	mu.Unlock()
	release := hold(t, pendingFile())
	defer release()
	loadPending()
	Wipe(Track{ShowID: id + "1", VideoID: id + "1", Name: "Other", Type: "movie"})
	mu.Lock()
	marks = nil
	savePending()
	mu.Unlock()
	release()
	if !kept(pendingFile(), id+`"`) {
		t.Fatal("saved over")
	}
}

// So is what the last sync saw.
func TestHeldSeenKept(t *testing.T) {
	setup(t)
	mu.Lock()
	defer mu.Unlock()
	seen = map[string]int64{"tt7199": 5}
	saveSeen()
	seen = nil
	release := hold(t, seenFile())
	defer release()
	loadSeen()
	saveSeen()
	release()
	if !kept(seenFile(), "tt7199") {
		t.Fatal("saved over")
	}
}

// A held sign-in is waited for, and never moved aside: that would sign out
// for good.
func TestHeldSessionKept(t *testing.T) {
	setup(t)
	saved := Current()
	os.MkdirAll(filepath.Dir(sessionFile()), 0700)
	os.WriteFile(sessionFile(), []byte(`{"auth_key":"`+saved.Key+`"}`), 0600)
	release := hold(t, sessionFile())
	defer release()
	go func(release func()) { time.Sleep(40 * time.Millisecond); release() }(release)
	cur.Store(&Session{})
	Load()
	if Current().Key != saved.Key {
		t.Fatal("signed out by a brief hold")
	}

	release = hold(t, sessionFile())
	cur.Store(&Session{})
	Load()
	release()
	if _, err := os.Stat(sessionFile()); err != nil {
		t.Fatal("moved aside")
	}
	Load()
	if Current().Key != saved.Key {
		t.Fatal("signed out for good")
	}
}

// Changes in a held file still go up, once it's free and before newer ones.
func TestHeldPendingStillGoesUp(t *testing.T) {
	f := setup(t)
	tr := show()
	ids := episodeIDs(tr.Videos)
	base := now().Add(-time.Hour)
	f.items["tt1"] = accItem("tt1", "series", iso(base), fmt.Sprintf(`{"watched":%q}`, encodeWatched([]bool{true, true, false, false, false, false}, ids)))
	SetManual(true)
	t.Cleanup(func() { SetManual(false) })
	Mark(tr, ids[:1], false)

	mu.Lock()
	marks = nil // quit and start again
	mu.Unlock()
	release := hold(t, pendingFile())
	defer release()
	loadPending()
	Mark(tr, ids[2:3], true)
	if _, _, err := SyncNow(nil, nil); err == nil {
		t.Error("synced without what waits in the file")
	}
	if err := WipeAll(); err == nil {
		t.Error("wiped with changes still unread")
	}
	release()
	if _, _, err := SyncNow(nil, nil); err != nil {
		t.Fatal(err)
	}
	w, _ := decodeWatched(fmt.Sprint(state(f.last(t))["watched"]), ids)
	if len(w) < 3 || w[0] || !w[1] || !w[2] {
		t.Errorf("account has %v", w)
	}
	if left, _ := filepath.Glob(pendingFile() + "*"); len(left) > 0 {
		t.Errorf("left %v", left)
	}
}

// With sync on, it goes by itself once the file is free.
func TestHeldPendingRetries(t *testing.T) {
	f := setup(t)
	SetManual(true)
	t.Cleanup(func() { SetManual(false) })
	Mark(show(), nil, true)
	mu.Lock()
	marks = nil
	mu.Unlock()
	release := hold(t, pendingFile())
	defer release()
	loadPending()
	SetManual(false)
	release()
	for end := time.Now().Add(6 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if f.putCount() > 0 {
			return
		}
	}
	t.Error("never sent")
}
