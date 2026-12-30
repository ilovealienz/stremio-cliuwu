package store

import (
	"slices"
	"strings"
	"sync"
	"time"
)

// favMu keeps a pull and a key press from saving over each other.
var favMu sync.Mutex

func LoadFavs() FavouriteList {
	var fl FavouriteList
	if readJSON(favsFile(), &fl) != nil {
		return FavouriteList{Stamp: noFile}
	}
	for i := range fl.Items {
		if fl.Items[i].Type == "anime" { // from an older version; it's a series
			fl.Items[i].Type = "series"
		}
	}
	return fl
}

func saveFavs(fl FavouriteList) error {
	return writeJSON(favsFile(), fl)
}

// ToggleFav adds a favourite, or removes it if it is already there.
// Reports whether it is favourited afterwards.
//
// Keyed on id and season together: a season is favourited separately from its
// show, so pressing f on season 3 should not clear the show itself.
func ToggleFav(f Favourite) bool {
	favMu.Lock()
	defer favMu.Unlock()
	fl := LoadFavs()
	for i, ex := range fl.Items {
		if ex.ID == f.ID && ex.Season == f.Season {
			fl.Items = append(fl.Items[:i], fl.Items[i+1:]...)
			saveFavs(fl)
			return false
		}
	}

	f.Added, f.Acc = time.Now().Format("2006-01-02"), curOwner()
	fl.Items = append(fl.Items, f)
	saveFavs(fl)
	return true
}

// RemoveFav goes by id and season, as a pull may have moved the list since
// it was shown.
func RemoveFav(f Favourite) {
	favMu.Lock()
	defer favMu.Unlock()
	fl := LoadFavs()
	i := slices.IndexFunc(fl.Items, func(x Favourite) bool { return x.ID == f.ID && x.Season == f.Season })
	if i < 0 {
		return
	}
	fl.Items = slices.Delete(fl.Items, i, i+1)
	saveFavs(fl)
}

// SyncFavs follows the account's Library: whole titles in add become
// favourites, ids in drop stop being. Season favourites stay as they are.
// It reports how many changed, and whether that was saved.
func SyncFavs(add []Favourite, drop []string) (int, error) {
	favMu.Lock()
	defer favMu.Unlock()
	fl := LoadFavs()
	n := len(fl.Items)
	fl.Items = slices.DeleteFunc(fl.Items, func(f Favourite) bool {
		return f.Season == 0 && slices.Contains(drop, f.ID)
	})
	changed := n - len(fl.Items)
	day := time.Now().Format("2006-01-02")
	for _, f := range add {
		if !slices.ContainsFunc(fl.Items, func(x Favourite) bool { return x.ID == f.ID && x.Season == 0 }) {
			f.Season, f.Added, f.Acc = 0, day, curOwner()
			fl.Items = append(fl.Items, f)
			changed++
		}
	}
	if changed == 0 {
		return 0, nil
	}
	return changed, saveFavs(fl)
}

// renameFav moves a whole-title favourite from one id to another, unless
// the other is a favourite already.
func renameFav(from, to string) {
	favMu.Lock()
	defer favMu.Unlock()
	fl := LoadFavs()
	i := slices.IndexFunc(fl.Items, func(f Favourite) bool { return f.ID == from && f.Season == 0 })
	if i < 0 {
		return
	}
	if slices.ContainsFunc(fl.Items, func(f Favourite) bool { return f.ID == to && f.Season == 0 }) {
		fl.Items = slices.Delete(fl.Items, i, i+1)
	} else {
		fl.Items[i].ID = to
		switch kind, _, _ := strings.Cut(to, ":"); kind {
		case "kitsu", "mal", "anilist", "anidb":
			fl.Items[i].Source = "anime"
		}
	}
	saveFavs(fl)
}

// FavItem builds a list Item for a favourite, including watch progress badge.
