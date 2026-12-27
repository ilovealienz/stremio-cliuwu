package account

import (
	"cmp"
	"errors"
	"slices"
	"strings"

	"stremio-cliuwu/internal/stremio"
)

// Profile is one of the people on an account. Each is a Stremio user of its
// own, with its own library.
type Profile struct {
	ID     string
	Name   string
	Main   bool // the account itself
	HasPIN bool
	Locked bool // over what the account's plan allows
}

var (
	ErrPIN    = errors.New("wrong pin")
	errNoMain = errors.New("sign in to the main profile to switch")
	errOther  = errors.New("stremio opened a different profile")
)

// codePIN is authenticateProfile's answer to a wrong or missing PIN.
const codePIN = 54

// mainKey is the key that can open the account's other profiles.
func (s Session) mainKey() string { return cmp.Or(s.Main, s.Key) }

// Profiles lists the account's profiles, the main one first.
func Profiles(s Session) ([]Profile, error) {
	u, err := getUser(s.mainKey())
	if err != nil {
		return nil, err
	}
	if u.Parent != "" {
		return nil, errNoMain
	}
	var out []Profile
	for id, p := range u.Prefs.Profiles {
		out = append(out, Profile{ID: id, Name: cmp.Or(stremio.CleanLine(p.Name), "unnamed"), Main: id == u.ID, HasPIN: p.HasPIN, Locked: p.Locked})
	}
	if _, ok := u.Prefs.Profiles[u.ID]; !ok { // the others are gone
		out = append(out, Profile{ID: u.ID, Name: cmp.Or(stremio.CleanLine(u.Email), "main"), Main: true})
	}
	slices.SortFunc(out, func(a, b Profile) int {
		if a.Main != b.Main {
			if a.Main {
				return -1
			}
			return 1
		}
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.ID, b.ID))
	})
	return out, nil
}

// OpenProfile gets a session for a profile of s's account, for SignIn. The
// PIN goes to Stremio, which checks it, and isn't kept.
func OpenProfile(s Session, p Profile, pin string) (Session, error) {
	key := s.mainKey()
	if p.Main && !p.HasPIN {
		out, err := Who(key)
		out.Linked = s.Linked
		return out, err
	}
	var res struct {
		AuthKey string `json:"authKey"`
		User    user   `json:"user"`
	}
	err := post("premiumPrefs/authenticateProfile", map[string]any{
		"type": "AuthenticateProfile", "authKey": key, "profileId": p.ID, "pin": pin,
	}, &res)
	var ae *apiError
	if errors.As(err, &ae) && ae.Code == codePIN {
		return Session{}, ErrPIN
	}
	if err != nil {
		return Session{}, err
	}
	if res.AuthKey == "" || res.User.ID != p.ID || !p.Main && res.User.Parent == "" {
		if res.AuthKey != "" && res.AuthKey != key {
			go logout(res.AuthKey)
		}
		return Session{}, errOther
	}
	out := res.User.session(res.AuthKey)
	if out.Linked = s.Linked; p.Main {
		// Opened only to check the PIN: the key it has is the main one.
		if res.AuthKey != key {
			go logout(res.AuthKey)
		}
		out.Key = key
		return out, nil
	}
	out.Main = key
	return out, nil
}

// EndProfile ends the key got for a profile that wasn't switched to.
func EndProfile(s Session) {
	if s.Main != "" && s.Key != Current().Key {
		go logout(s.Key)
	}
}

// Discard gives up a sign-in before SignIn. A linked key may be the
// browser's own session, so it's left alone.
func Discard(s Session) {
	if k := s.mainKey(); !s.Linked && k != Current().mainKey() {
		go logout(k)
	}
}
