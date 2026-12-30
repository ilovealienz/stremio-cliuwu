package account

import (
	"cmp"
	"encoding/json"
	"errors"
	"hash/fnv"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"stremio-cliuwu/internal/store"
)

// Session is a signed-in account. Key is a credential.
type Session struct {
	Key     string `json:"auth_key"`
	ID      string `json:"id,omitempty"`
	Email   string `json:"email,omitempty"`
	Profile string `json:"profile,omitempty"` // its name, when the account has more than one
	Linked  bool   `json:"linked,omitempty"`  // signed in with a link code

	// For a profile other than the main one: the main one's user, and its
	// key, which is what opens the others.
	Parent string `json:"parent,omitempty"`
	Main   string `json:"main_key,omitempty"`
}

// dir is the folder of the profile's files, "" for the main one's.
func (s Session) dir() string {
	if s.Parent == "" {
		return ""
	}
	return s.Tag()
}

// Label is what to call the session on screen.
func (s Session) Label() string { return cmp.Or(s.Profile, s.Email, "your account") }

func sessionFile() string { return filepath.Join(store.DataDir(), "account.json") }

var cur atomic.Pointer[Session]

// Load reads the saved session, if there is one.
func Load() {
	var s Session
	b, err := store.ReadHeld(sessionFile()) // not moved aside: that would sign out for good
	if err == nil && json.Unmarshal(b, &s) == nil && s.Key != "" {
		cur.Store(&s)
		store.Open(s.dir(), s.Tag())
		loadPending()
	}
}

// Tag stands for the account in this device's history, without keeping
// its id there. Profiles can share an email, never an id.
func (s Session) Tag() string {
	if s.Key == "" {
		return ""
	}
	h := fnv.New64a()
	id := s.Key // when the user couldn't be looked up
	switch {
	case s.ID != "":
		id = "id:" + s.ID
	case strings.Contains(s.Email, "@"): // saved before ids were
		id = strings.ToLower(s.Email)
	}
	h.Write([]byte(id))
	return strconv.FormatUint(h.Sum64(), 36)
}

// Mine reports whether a title here may go to the signed-in account: it
// came from it, or was watched while signed out.
func Mine(l store.Local) bool { return Current().mine(l) }

func (s Session) mine(l store.Local) bool { return l.Acc == "" || l.Acc == s.Tag() }

// Current is the signed-in session, zero when signed out.
func Current() Session {
	if s := cur.Load(); s != nil {
		return *s
	}
	return Session{}
}

// signMu keeps Identify from saving a session that was just signed out.
var signMu sync.Mutex

// named is set once this run has looked for a profile added since signing in.
var named atomic.Bool

// Identify looks up the id of a session saved without one, and moves what
// was tagged for it to the new tag. A session without a profile name is looked
// up once a run, as another profile gives it one, and any with again, as it
// may have been renamed.
func Identify(again bool) {
	was := cur.Load()
	if was == nil || expired.Load() || was.ID != "" && (was.Profile != "" || named.Swap(true)) && !again || !pendingRead() {
		return
	}
	u, err := Who(was.Key)
	if err != nil || u.ID == "" {
		return // asked again at the next pull
	}
	if was.ID != "" {
		signMu.Lock()
		defer signMu.Unlock()
		if cur.Load() == was && u.ID == was.ID && u.Profile != "" && u.Profile != was.Profile {
			s := *was
			s.Profile = u.Profile
			cur.Store(&s)
			saveSession(s)
		}
		return
	}
	u.Email, u.Linked = cmp.Or(u.Email, was.Email), was.Linked
	u.Parent = "" // its history is with the main one's files already
	signMu.Lock()
	defer signMu.Unlock()
	if cur.Load() != was || store.Retag(was.Tag(), u.Tag()) != nil {
		return
	}
	cur.Store(&u)
	saveSession(u)
	mu.Lock()
	savePending()
	mu.Unlock()
}

func saveSession(s Session) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return store.WriteAtomic(sessionFile(), b, 0600)
}

// swapMu is held while the session and the files it goes with change. What
// was read with a key is stored only while holdKey keeps that key signed in.
// They change under mu too, so what waits is never one profile's with another's
// key or file. swapMu is taken first.
var swapMu sync.RWMutex

// signs counts sign-ins and sign-outs: the same key can be back, with what was
// known of the account forgotten since. Guarded by swapMu.
var signs int

// holdKey reports whether key is still the one signed in. If so, it stays so
// until swapMu.RUnlock.
func holdKey(key string) bool {
	swapMu.RLock()
	if Current().Key == key {
		return true
	}
	swapMu.RUnlock()
	return false
}

// SignIn starts using s. Another profile of the same account keeps what it
// knows of its last sync; a new sign-in reads everything again.
func SignIn(s Session) error {
	signMu.Lock()
	defer signMu.Unlock()
	swapMu.Lock()
	defer swapMu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	was := Current()
	if err := store.Open(s.dir(), s.Tag()); err != nil {
		return err
	}
	if err := saveSession(s); err != nil {
		store.Open(was.dir(), was.Tag())
		return err
	}
	expired.Store(false)
	named.Store(true) // just looked up
	other := was.Tag() != s.Tag()
	if other {
		dropMarks() // made with another account
	}
	cur.Store(&s)
	signs++
	forgetSeen(!was.sameAccount(s))
	clearImdbs()
	if other {
		readMarks() // what waited when this one was last signed in
	}
	if was.Main != "" && was.Key != s.Key {
		go logout(was.Key) // made for this app only
	}
	if !held() {
		wake()
	}
	return nil
}

// sameAccount reports two profiles of one account.
func (s Session) sameAccount(o Session) bool {
	return s.ID != "" && cmp.Or(s.Parent, s.ID) == cmp.Or(o.Parent, o.ID)
}

// ErrUnsent is SignOut keeping everything as it is.
var ErrUnsent = errors.New("couldn't sync, so nothing was removed and you're still signed in")

// unsent reports a change not up yet, one being sent included. Callers hold mu.
func unsent() bool {
	return len(marks)+len(flying) > 0 || slices.ContainsFunc(plays, func(p *play) bool { return p.due || p.out })
}

// SignOut forgets the keys, going back to the main profile's files. A linked
// key may be the browser's own session, so only a password sign-in is ended
// on the server too, and a profile's key, which is made for this app. drop
// removes what is here of the profile signed in, unless a change to it hasn't
// gone up yet.
func SignOut(drop bool) error {
	Flush(2 * time.Second)
	signMu.Lock()
	defer signMu.Unlock()
	swapMu.Lock()
	defer swapMu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	s := Current()
	if drop && unsent() {
		return ErrUnsent
	}
	if drop {
		store.DropAccount(s.Tag(), Syncable)
	}
	forgetSeen(true)
	if err := store.Open("", ""); err != nil {
		return err
	}
	cur.Store(nil)
	signs++
	forgetSeen(true) // the main one's too: the next to sign in may be anyone
	clearImdbs()
	dropMarks()
	if s.Main != "" {
		go logout(s.Key)
	}
	if s.Key != "" && !s.Linked {
		go logout(cmp.Or(s.Main, s.Key))
	}
	err := os.Remove(sessionFile())
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// Expired reports that the API turned the key down this session.
func Expired() bool { return expired.Load() }
