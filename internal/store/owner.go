package store

import (
	"slices"
	"sync/atomic"
)

// owner tags what is stored with the signed-in account, "" when signed out.
var owner atomic.Pointer[string]

// SetOwner tags titles and favourites changed from now on with an account.
func SetOwner(tag string) { owner.Store(&tag) }

// mixed tags a title with history from more than one account, or from one
// and from signed out: it belongs to none, so no sign-out removes it.
const mixed = "-"

func curOwner() string {
	if p := owner.Load(); p != nil {
		return *p
	}
	return ""
}

// AccountTitles counts the titles and favourites tagged with an account.
func AccountTitles(tag string) int {
	if tag == "" {
		return 0
	}
	ids := map[string]bool{}
	hist.mu.Lock()
	hist.load()
	for id, sh := range hist.data.Shows {
		if sh.Acc == tag {
			ids[id] = true
		}
	}
	hist.mu.Unlock()
	for _, f := range LoadFavs().Items {
		if f.Acc == tag {
			ids[f.ID] = true
		}
	}
	return len(ids)
}

// DropAccount removes the titles and favourites tagged with an account.
// Titles watched while signed out, even in part, stay.
func DropAccount(tag string) {
	if tag == "" {
		return
	}
	hist.mu.Lock()
	hist.load()
	gone := map[string]bool{}
	for id, sh := range hist.data.Shows {
		if sh.Acc == tag {
			gone[id] = true
			delete(hist.data.Shows, id)
		}
	}
	if len(gone) > 0 {
		hist.data.Recent = slices.DeleteFunc(hist.data.Recent, func(r recentEntry) bool { return gone[r.ShowID] })
		for v, ref := range hist.byVideo {
			if gone[ref.showID] {
				delete(hist.byVideo, v)
			}
		}
		hist.touch()
	}
	hist.mu.Unlock()

	favMu.Lock()
	defer favMu.Unlock()
	fl := LoadFavs()
	n := len(fl.Items)
	fl.Items = slices.DeleteFunc(fl.Items, func(f Favourite) bool { return f.Acc == tag })
	if len(fl.Items) != n {
		saveFavs(fl)
	}
}

// NoteAlias records that the account's item acc is kept here as title id.
func NoteAlias(id, acc string) {
	if id == acc {
		return
	}
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	if sh := hist.data.Shows[id]; sh != nil && !slices.Contains(sh.Also, acc) {
		sh.Also = append(sh.Also, acc)
		hist.touch()
	}
}

// Aliases are the other account items kept as title id.
func Aliases(id string) []string {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	if sh := hist.data.Shows[id]; sh != nil {
		return slices.Clone(sh.Also)
	}
	return nil
}
