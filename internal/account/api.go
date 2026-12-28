// Package account signs in to a Stremio account and sends watch progress to
// it, so playback here shows on the Stremio website and apps.
package account

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"stremio-cliuwu/internal/stremio"
)

var (
	apiURL  = "https://api.strem.io/api/"
	linkURL = "https://link.stremio.com/api/v2/"
)

// ErrSession is the API saying the key no longer works.
var ErrSession = errors.New("stremio sign-in expired, sign in again")

type apiError struct {
	Message string `json:"message"`
	Code    int    `json:"code"`
}

func (e *apiError) Error() string {
	if e.Message != "" {
		return "stremio: " + strings.ToLower(stremio.CleanLine(e.Message))
	}
	return fmt.Sprintf("stremio: error %d", e.Code)
}

// codePending is link read's answer until the code is approved, and also
// for an expired one.
const codePending = 101

func do(req *http.Request, out any) error {
	req.Header.Set("Accept", "application/json")
	r, err := stremio.HTTPClient.Do(req)
	if err != nil {
		return stremio.CleanErr(err)
	}
	defer r.Body.Close()
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *apiError       `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&env); err != nil {
		if r.StatusCode >= 400 {
			return &stremio.HTTPError{Code: r.StatusCode}
		}
		return fmt.Errorf("stremio: %w", err)
	}
	if r.StatusCode >= 500 || r.StatusCode == http.StatusTooManyRequests {
		return &stremio.HTTPError{Code: r.StatusCode} // down, whatever the message says
	}
	if env.Error != nil {
		if env.Error.Code == 1 {
			return ErrSession
		}
		return env.Error
	}
	if r.StatusCode >= 400 {
		return &stremio.HTTPError{Code: r.StatusCode}
	}
	if out == nil {
		return nil
	}
	// Taken as empty, it would look like an account without the title asked for.
	if len(env.Result) == 0 || string(env.Result) == "null" {
		return errNoResult
	}
	if json.Unmarshal(env.Result, out) != nil {
		return errors.New("stremio: the answer makes no sense")
	}
	return nil
}

var errNoResult = errors.New("stremio: no result in the answer")

func post(method string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", apiURL+method, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return do(req, out)
}

// Link is a code to approve in a browser signed in to stremio.com.
type Link struct {
	Code    string
	URL     string
	Expires time.Time
}

// Codes stop working five minutes after they're made.
const linkLife = 5 * time.Minute

var codeRe = regexp.MustCompile(`^[A-Za-z0-9]{1,32}$`)

func NewLink() (Link, error) {
	req, err := http.NewRequest("GET", linkURL+"create?type=Create", nil)
	if err != nil {
		return Link{}, err
	}
	var res struct {
		Code string `json:"code"`
		Link string `json:"link"`
	}
	if err := do(req, &res); err != nil {
		return Link{}, err
	}
	if !codeRe.MatchString(res.Code) || !strings.HasPrefix(res.Link, "https://") {
		return Link{}, errors.New("stremio: bad link code")
	}
	at := time.Now().Round(0) // wall time, which goes on while the computer sleeps
	return Link{Code: res.Code, URL: res.Link, Expires: at.Add(linkLife - 10*time.Second)}, nil
}

// ReadLink returns the key once the code is approved, "" while it isn't.
func ReadLink(code string) (string, error) {
	req, err := http.NewRequest("GET", linkURL+"read?type=Read&code="+url.QueryEscape(code), nil)
	if err != nil {
		return "", err
	}
	var res struct {
		AuthKey string `json:"authKey"`
	}
	err = do(req, &res)
	var ae *apiError
	if errors.As(err, &ae) && ae.Code == codePending {
		return "", nil
	}
	return res.AuthKey, err
}

type user struct {
	ID     string `json:"_id"`
	Parent string `json:"parent_id"` // the main profile's user, for the others
	Email  string `json:"email"`
	Prefs  struct {
		Profiles map[string]struct {
			Name   string `json:"name"`
			HasPIN bool   `json:"hasPin"`
			Locked bool   `json:"locked"`
		} `json:"userProfiles"`
	} `json:"premiumPrefs"`
}

// session is the user signed in with key. A profile is a user of its own.
func (u user) session(key string) Session {
	s := Session{Key: key, ID: u.ID, Parent: u.Parent, Email: stremio.CleanLine(u.Email)}
	if len(u.Prefs.Profiles) > 1 {
		s.Profile = stremio.CleanLine(u.Prefs.Profiles[u.ID].Name)
	}
	return s
}

// Login signs in with email and password. The password isn't kept.
func Login(email, password string) (Session, error) {
	var res struct {
		AuthKey string `json:"authKey"`
		User    user   `json:"user"`
	}
	err := post("login", map[string]any{"type": "Login", "email": email, "password": password, "facebook": false}, &res)
	if err != nil {
		return Session{}, err
	}
	if res.AuthKey == "" {
		return Session{}, errors.New("stremio: no key in the answer")
	}
	s := res.User.session(res.AuthKey)
	s.Email = cmp.Or(s.Email, email)
	return s, nil
}

// Who looks up the user a key belongs to.
func Who(key string) (Session, error) {
	u, err := getUser(key)
	if err != nil {
		return Session{}, err
	}
	return u.session(key), nil
}

func getUser(key string) (user, error) {
	var u struct {
		user
		User user `json:"user"`
	}
	if err := post("getUser", map[string]any{"type": "GetUser", "authKey": key}, &u); err != nil {
		return user{}, err
	}
	if u.ID == "" {
		u.user = u.User
	}
	return u.user, nil
}

func logout(key string) error {
	return post("logout", map[string]any{"type": "Logout", "authKey": key}, nil)
}

// getItem is the account's library item for id, nil if it has none.
func getItem(key, id string) ([]byte, error) {
	var items []json.RawMessage
	err := post("datastoreGet", map[string]any{
		"authKey": key, "collection": "libraryItem", "ids": []string{id}, "all": false,
	}, &items)
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		var head struct {
			ID string `json:"_id"`
		}
		if json.Unmarshal(it, &head) == nil && head.ID == id {
			return it, nil
		}
	}
	if slices.ContainsFunc(items, func(it json.RawMessage) bool { return string(it) != "null" }) {
		return nil, errMissing // not the one asked for
	}
	return nil, nil
}

func putItem(key string, item, was json.RawMessage) error {
	return putItems(key, []json.RawMessage{item}, []json.RawMessage{was})
}

// batch is how many items go in one datastore call.
const batch = 100

// metaRows is every item on the account, by id, with when it last changed
// in milliseconds, 0 if it doesn't say.
func metaRows(key string) (map[string]int64, error) {
	var rows [][2]json.RawMessage
	if err := post("datastoreMeta", map[string]any{"authKey": key, "collection": "libraryItem"}, &rows); err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rows))
	for _, r := range rows {
		var id string
		var ms int64
		if json.Unmarshal(r[0], &id) != nil || id == "" {
			return nil, errors.New("stremio: a title in the list has no id")
		}
		json.Unmarshal(r[1], &ms)
		out[id] = ms
	}
	return out, nil
}

func getItems(key string, ids []string) ([]json.RawMessage, error) {
	var items []json.RawMessage
	err := post("datastoreGet", map[string]any{
		"authKey": key, "collection": "libraryItem", "ids": ids, "all": false,
	}, &items)
	return items, err
}

// putItems sends items, made from was, the account's copies as just read.
func putItems(key string, items, was []json.RawMessage) error {
	var res struct {
		Success bool `json:"success"`
	}
	err := post("datastorePut", map[string]any{
		"authKey": key, "collection": "libraryItem", "changes": items,
	}, &res)
	if err == nil && !res.Success {
		err = errors.New("stremio: the change wasn't saved")
	}
	if err == nil && holdKey(key) {
		sent(items, was)
		swapMu.RUnlock()
	}
	return err
}
