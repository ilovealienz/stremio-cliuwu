package account

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Marks wait in a file until sent, across restarts and an expired sign-in,
// for the account they were made with.

type savedMark struct {
	T     Track    `json:"t"`
	IDs   []string `json:"ids,omitempty"`
	On    bool     `json:"on,omitempty"`
	IsAll bool     `json:"all,omitempty"`
	Exact bool     `json:"exact,omitempty"`
	Op    int      `json:"op,omitempty"`
	Made  int64    `json:"made,omitempty"` // ms
	List  int      `json:"list,omitempty"` // T.Videos is Lists[List-1]
	Pos   float64  `json:"pos,omitempty"`
	Dur   float64  `json:"dur,omitempty"`
}

// savedVideo is what a mark needs of an episode. A long show's full list is
// over a megabyte, and every mark on it has that list.
type savedVideo struct {
	ID       string `json:"i"`
	Season   int    `json:"s,omitempty"`
	Episode  int    `json:"e,omitempty"`
	Released string `json:"r,omitempty"`
}

type savedQueue struct {
	Acc   string         `json:"acc"`
	Marks []savedMark    `json:"marks"`
	Lists [][]savedVideo `json:"lists,omitempty"` // each once, however many marks share it
}

// addList is the number of vs in q.Lists, 0 for an empty one.
func (q *savedQueue) addList(vs []stremio.Video) int {
	if len(vs) == 0 {
		return 0
	}
	same := func(l []savedVideo) bool {
		return slices.EqualFunc(l, vs, func(s savedVideo, v stremio.Video) bool { return s == slim(v) })
	}
	if i := slices.IndexFunc(q.Lists, same); i >= 0 {
		return i + 1
	}
	l := make([]savedVideo, len(vs))
	for i, v := range vs {
		l[i] = slim(v)
	}
	q.Lists = append(q.Lists, l)
	return len(q.Lists)
}

func slim(v stremio.Video) savedVideo { return savedVideo{v.ID, v.Season, v.Episode, v.Released} }

func pendingFile() string { return filepath.Join(store.ProfileState(), "account-pending.json") }

// savePending writes the marks waiting, or removes the file when none are.
// Callers hold mu.
func savePending() {
	if !takePending() {
		// Shown after what the key did, such as "marked watched", not under it.
		time.AfterFunc(300*time.Millisecond, func() { report(errPending) })
		return // what's in it isn't in marks yet
	}
	all := slices.Concat(flying, marks)
	if len(all) == 0 {
		os.Remove(pendingFile())
		return
	}
	q := savedQueue{Acc: Current().Tag(), Marks: make([]savedMark, len(all))}
	for i, m := range all {
		s := savedMark{T: m.t, IDs: m.ids, On: m.on, IsAll: m.isAll, Exact: m.exact, Op: m.op, Pos: m.pos, Dur: m.dur}
		if !m.made.IsZero() {
			s.Made = m.made.UnixMilli()
		}
		s.List, s.T.Videos = q.addList(m.t.Videos), nil
		q.Marks[i] = s
	}
	if b, err := json.Marshal(q); err == nil {
		store.WriteAtomic(pendingFile(), b, 0600)
	}
}

// loadPending puts back marks saved before a restart, ahead of new ones.
func loadPending() {
	mu.Lock()
	defer mu.Unlock()
	readMarks()
}

// readMarks is loadPending for callers that hold mu.
func readMarks() {
	_, err := store.ReadHeld(pendingFile())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		store.Quarantine(pendingFile()) // one held can't be moved either
	}
	unreadMarks = true
	if !takePending() {
		time.AfterFunc(readAgain, retryPending)
	}
}

// unreadMarks is set while another program has the file open. Nothing syncs
// until it's read: a newer change would go up before an older one, and a pull
// would undo what waits in it. Guarded by mu.
var unreadMarks bool

const readAgain = 2 * time.Second

var errPending = errors.New("sync waits: another program has account-pending.json open")

// retryPending reads the file once it's free, then syncs what waited.
func retryPending() {
	mu.Lock()
	if !unreadMarks {
		mu.Unlock()
		return // read meanwhile, or signed out
	}
	savePending()
	again := unreadMarks
	mu.Unlock()
	if again {
		time.AfterFunc(readAgain, retryPending)
	} else {
		wake()
	}
}

// pendingRead reports whether the waiting marks are in, reading them if the
// file has come free.
func pendingRead() bool {
	mu.Lock()
	defer mu.Unlock()
	return takePending()
}

// takePending is pendingRead for callers that hold mu.
func takePending() bool {
	if !unreadMarks {
		return true
	}
	if _, err := os.ReadFile(pendingFile()); err != nil {
		unreadMarks = !errors.Is(err, os.ErrNotExist)
		return !unreadMarks
	}
	b, err := store.ReadFile(pendingFile()) // readable now, so it's not moved aside later
	if err != nil {
		return false
	}
	unreadMarks = false
	// When marks saved without a time, by an older version, were made at the
	// latest.
	var at time.Time
	if fi, err := os.Stat(pendingFile()); err == nil {
		at = fi.ModTime()
	}
	addPending(b, at)
	return true
}

// addPending puts the marks saved in b ahead of the ones made since. Callers
// hold mu.
func addPending(b []byte, at time.Time) {
	var q savedQueue
	if json.Unmarshal(b, &q) != nil {
		if json.Unmarshal(b, &q.Marks) != nil { // before the account was kept
			os.Remove(pendingFile())
			return
		}
		q.Acc = Current().Tag()
	}
	if q.Acc != Current().Tag() {
		os.Remove(pendingFile())
		return
	}
	lists := make([][]stremio.Video, len(q.Lists))
	for i, l := range q.Lists {
		for _, v := range l {
			lists[i] = append(lists[i], stremio.Video{ID: v.ID, Season: v.Season, Episode: v.Episode, Released: v.Released})
		}
	}
	old := make([]mark, len(q.Marks))
	for i, s := range q.Marks {
		if s.List > 0 && s.List <= len(lists) {
			s.T.Videos = lists[s.List-1]
		}
		old[i] = mark{t: s.T, ids: s.IDs, on: s.On, isAll: s.IsAll, exact: s.Exact, op: s.Op, made: at, old: true, pos: s.Pos, dur: s.Dur}
		if s.Made > 0 {
			old[i].made = time.UnixMilli(s.Made)
		}
	}
	marks = append(old, marks...)
}

// dropPending forgets what waits for an account no longer signed in. The
// file stays, for signing in to the same one again.
func dropPending() {
	mu.Lock()
	defer mu.Unlock()
	dropMarks()
}

// dropMarks is dropPending for callers that hold mu.
func dropMarks() {
	marks, plays, flying = nil, nil, nil
	unreadMarks = false
}
