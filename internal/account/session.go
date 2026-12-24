package account

import (
	"encoding/json"
	"hash/fnv"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"stremio-cliuwu/internal/store"
)

// Session is a signed-in account. Key is a credential.
type Session struct {
	Key    string `json:"auth_key"`
	Email  string `json:"email,omitempty"`
	Linked bool   `json:"linked,omitempty"` // signed in with a link code
}

func sessionFile() string { return filepath.Join(store.DataDir(), "account.json") }

var cur atomic.Pointer[Session]

// Load reads the saved session, if there is one.
func Load() {
	var s Session
	b, err := store.ReadHeld(sessionFile()) // not moved aside: that would sign out for good
	if err == nil && json.Unmarshal(b, &s) == nil && s.Key != "" {
		cur.Store(&s)
		store.SetOwner(s.Tag())
		loadPending()
	}
}

// Tag stands for the account in this device's history, without keeping
// its email there.
func (s Session) Tag() string {
	if s.Key == "" {
		return ""
	}
	h := fnv.New64a()
	id := s.Key // when the email couldn't be looked up
	if strings.Contains(s.Email, "@") {
		id = strings.ToLower(s.Email)
	}
	h.Write([]byte(id))
	return strconv.FormatUint(h.Sum64(), 36)
}

// Mine reports whether a title here may go to the signed-in account: it
// came from it, or was watched while signed out.
func Mine(l store.Local) bool { return l.Acc == "" || l.Acc == Current().Tag() }

// Current is the signed-in session, zero when signed out.
func Current() Session {
	if s := cur.Load(); s != nil {
		return *s
	}
	return Session{}
}

func SignIn(s Session) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := store.WriteAtomic(sessionFile(), b, 0600); err != nil {
		return err
	}
	expired.Store(false)
	forgetSeen()
	other := Current().Tag() != s.Tag()
	if other {
		dropPending() // made with another account
	}
	cur.Store(&s)
	store.SetOwner(s.Tag())
	if other {
		loadPending() // what waited when this one was last signed in
	}
	if !held() {
		wake()
	}
	return nil
}

// SignOut forgets the key. A linked key may be the browser's own session,
// so only a password sign-in is ended on the server too.
func SignOut() error {
	Flush(2 * time.Second)
	s := cur.Swap(nil)
	store.SetOwner("")
	forgetSeen()
	dropPending()
	if s != nil && !s.Linked {
		go logout(s.Key)
	}
	err := os.Remove(sessionFile())
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// Expired reports that the API turned the key down this session.
func Expired() bool { return expired.Load() }
