package account

import (
	"encoding/json"
	"os"
	"path/filepath"

	"stremio-cliuwu/internal/store"
)

// With auto sync off, marks wait for sync now, across restarts too.

type savedMark struct {
	T     Track    `json:"t"`
	IDs   []string `json:"ids,omitempty"`
	On    bool     `json:"on,omitempty"`
	IsAll bool     `json:"all,omitempty"`
	Exact bool     `json:"exact,omitempty"`
	Op    int      `json:"op,omitempty"`
}

func pendingFile() string { return filepath.Join(store.StateDir(), "account-pending.json") }

// savePending writes the marks waiting, or removes the file when none are.
// Callers hold mu.
func savePending() {
	if len(marks) == 0 {
		os.Remove(pendingFile())
		return
	}
	out := make([]savedMark, len(marks))
	for i, m := range marks {
		out[i] = savedMark{T: m.t, IDs: m.ids, On: m.on, IsAll: m.isAll, Exact: m.exact, Op: m.op}
	}
	if b, err := json.Marshal(out); err == nil {
		store.WriteAtomic(pendingFile(), b, 0600)
	}
}

// loadPending puts back marks saved before a restart, ahead of new ones.
func loadPending() {
	b, err := os.ReadFile(pendingFile())
	if err != nil {
		return
	}
	var in []savedMark
	if json.Unmarshal(b, &in) != nil {
		os.Remove(pendingFile())
		return
	}
	mu.Lock()
	defer mu.Unlock()
	old := make([]mark, len(in))
	for i, s := range in {
		old[i] = mark{t: s.T, ids: s.IDs, on: s.On, isAll: s.IsAll, exact: s.Exact, op: s.Op}
	}
	marks = append(old, marks...)
}

// dropPending forgets marks for an account no longer signed in.
func dropPending() {
	mu.Lock()
	marks = nil
	os.Remove(pendingFile())
	mu.Unlock()
}
