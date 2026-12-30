package store

import (
	"encoding/json"
	"slices"
	"sync/atomic"
)

// owner tags what is stored with the signed-in account, "" when signed out.
var owner atomic.Pointer[string]

// SetOwner tags titles and favourites changed from now on with an account.
func SetOwner(tag string) { owner.Store(&tag) }

// Open moves to a profile's history and favourites, tagging what changes in
// them from now on. What isn't saved yet is saved first, and if it can't be,
// nothing changes.
func Open(dir, tag string) error {
	hist.writeMu.Lock()
	defer hist.writeMu.Unlock()
	hist.mu.Lock()
	defer hist.mu.Unlock()
	favMu.Lock()
	defer favMu.Unlock()
	if p := profile.Load(); p != nil && *p != dir || p == nil && dir != "" {
		if hist.dirty && hist.loaded {
			b, err := json.Marshal(hist.data)
			if err == nil {
				err = WriteAtomic(histFile(), b, 0600)
			}
			if err != nil {
				return err
			}
		}
		profile.Store(&dir)
		hist.data, hist.byVideo = historyFile{}, nil
		hist.loaded, hist.dirty = false, false
		InvalidateInProgress()
	}
	SetOwner(tag)
	return nil
}

// Retag moves what is tagged old, the owner included, to new.
func Retag(old, new string) error {
	hist.mu.Lock()
	hist.load()
	favMu.Lock()
	for _, sh := range hist.data.Shows {
		if sh.Acc == old {
			sh.Acc = new
			hist.touch()
		}
	}
	hist.retag(old, new)
	fl := LoadFavs()
	n := 0
	for i := range fl.Items {
		if fl.Items[i].Acc == old {
			fl.Items[i].Acc = new
			n++
		}
	}
	if curOwner() == old {
		SetOwner(new)
	}
	hist.mu.Unlock()
	var err error
	if n > 0 {
		err = saveFavs(fl)
	}
	favMu.Unlock()
	if err != nil {
		return err
	}
	return hist.Flush()
}

// retag moves an account's deletes to its new tag.
func (h *historyStore) retag(old, new string) {
	if old == "" || new == "" || old == new {
		return
	}
	if at, ok := h.data.Since[old]; ok {
		if was, ok := h.data.Since[new]; !ok || at < was {
			h.data.Since[new] = at
		}
		delete(h.data.Since, old)
		h.touch()
	}
	if d, ok := h.data.By[old]; ok {
		to := h.data.By[new]
		to.Cleared = max(to.Cleared, d.Cleared)
		if to.Gone == nil {
			to.Gone = map[string]int64{}
		}
		for k, at := range d.Gone {
			to.Gone[k] = max(to.Gone[k], at)
		}
		h.data.By[new] = to
		delete(h.data.By, old)
		h.touch()
	}
}

// mixed tags a title with history from more than one account: it belongs to
// none, so no sign-out removes it.
const mixed = "-"

func curOwner() string {
	if p := owner.Load(); p != nil {
		return *p
	}
	return ""
}

// all reports a title that is only tag's, with nothing watched signed out.
func (sh *showState) all(tag string) bool { return sh.Acc == tag && sh.Out == 0 }

// AccountTitles counts the titles and favourites tagged with an account
// that it can hold: synced reports the ids it can.
func AccountTitles(tag string, synced func(string) bool) int {
	if tag == "" {
		return 0
	}
	ids := map[string]bool{}
	hist.mu.Lock()
	hist.load()
	for id, sh := range hist.data.Shows {
		if sh.all(tag) && synced(id) {
			ids[id] = true
		}
	}
	hist.mu.Unlock()
	for _, f := range LoadFavs().Items {
		if ours(f, tag, synced) {
			ids[f.ID] = true
		}
	}
	return len(ids)
}

// ours reports a favourite the account has: only whole titles go up.
func ours(f Favourite, tag string, synced func(string) bool) bool {
	return f.Acc == tag && f.Season == 0 && synced(f.ID)
}

// DropAccount removes the titles and favourites tagged with an account that
// it can hold. Titles watched while signed out, even in part, stay, and so
// does what never went up, such as a local file.
func DropAccount(tag string, synced func(string) bool) {
	if tag == "" {
		return
	}
	hist.mu.Lock()
	hist.load()
	gone := map[string]bool{}
	for id, sh := range hist.data.Shows {
		if sh.all(tag) && synced(id) {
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
	fl.Items = slices.DeleteFunc(fl.Items, func(f Favourite) bool { return ours(f, tag, synced) })
	if len(fl.Items) != n {
		saveFavs(fl)
	}
}

// NoteAlias records that the account's item acc is kept here as title id.
func NoteAlias(id, acc string) {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	id = hist.alias(id) // the whole show's screen goes by its imdb id
	if sh := hist.data.Shows[id]; sh != nil && id != acc && !slices.Contains(sh.Also, acc) {
		sh.Also = append(sh.Also, acc)
		hist.touch()
	}
}

// NoteFav is NoteAlias for favourite id, which may have no history here.
func NoteFav(id, acc string) {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	if id == acc || hist.data.Shows[id] != nil || slices.Contains(hist.data.FavAlso[id], acc) {
		return
	}
	if hist.data.FavAlso == nil {
		hist.data.FavAlso = map[string][]string{}
	}
	hist.data.FavAlso[id] = append(hist.data.FavAlso[id], acc)
	hist.touch()
}

// Aliases are the other account items kept as title id.
func Aliases(id string) []string {
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	sh := hist.data.Shows[id]
	switch {
	case sh == nil:
		return slices.Clone(hist.data.FavAlso[id])
	case !hist.isOrder(id): // one from before it was known as one is wrong
		return slices.Clone(sh.Also)
	}
	return nil
}
