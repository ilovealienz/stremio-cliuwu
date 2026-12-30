package account

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"stremio-cliuwu/internal/stremio"
)

// Stremio keeps a series' watched episodes as
// "<anchor id>:<anchor index + 1>:<base64 of zlib of the bits>", one bit per
// episode, lowest bit first, in season, episode and release order. The anchor
// lets a list that has grown since still line up.

// episodeIDs is the video ids in the order the watched field counts them.
func episodeIDs(videos []stremio.Video) []string {
	vs := append([]stremio.Video(nil), videos...)
	sort.SliceStable(vs, func(i, j int) bool {
		a, b := vs[i], vs[j]
		if a.Season != b.Season {
			return a.Season < b.Season
		}
		if a.Episode != b.Episode {
			return a.Episode < b.Episode
		}
		return released(a) < released(b)
	})
	ids := make([]string, len(vs))
	for i, v := range vs {
		ids[i] = v.ID
	}
	return ids
}

func released(v stremio.Video) int64 {
	t, err := time.Parse(time.RFC3339, v.Released)
	if err != nil {
		return -1 << 63
	}
	return t.UnixMilli()
}

// decodeWatched returns the watched flags lined up with ids. ok is false when
// the field can't be read or its anchor isn't in ids, and then it is best
// left as it is.
func decodeWatched(field string, ids []string) (w []bool, ok bool) {
	w = make([]bool, len(ids))
	if blank(field) {
		return w, true
	}
	bits, off, ok := parseField(field, ids)
	if !ok {
		return nil, false
	}
	for k := range w {
		b := k + off
		if b >= 0 && b/8 < len(bits) {
			w[k] = bits[b/8]>>(b%8)&1 != 0
		}
	}
	return w, true
}

// blank reports a field with nothing in it. Core writes "undefined" for the
// anchor when it had no episode list.
func blank(field string) bool { return field == "" || strings.HasPrefix(field, "undefined:") }

// parseField unpacks a watched field. Bit k+off is episode ids[k].
func parseField(field string, ids []string) (bits []byte, off int, ok bool) {
	i := strings.LastIndexByte(field, ':')
	if i < 0 {
		return nil, 0, false
	}
	j := strings.LastIndexByte(field[:i], ':')
	if j < 0 {
		return nil, 0, false
	}
	anchor := field[:j]
	n, err := strconv.Atoi(field[j+1 : i])
	if err != nil || n < 1 {
		return nil, 0, false
	}
	at := -1
	for k, id := range ids {
		if id == anchor {
			at = k
			break
		}
	}
	if at < 0 {
		return nil, 0, false
	}
	bits, ok = unpack(field)
	return bits, n - at - 1, ok
}

func unpack(field string) ([]byte, bool) {
	z, err := base64.StdEncoding.DecodeString(field[strings.LastIndexByte(field, ':')+1:])
	if err != nil {
		return nil, false
	}
	zr, err := zlib.NewReader(bytes.NewReader(z))
	if err != nil {
		return nil, false
	}
	bits, err := io.ReadAll(io.LimitReader(zr, 1<<16))
	return bits, err == nil
}

// noTicks reports a field with every episode unticked.
func noTicks(field string) bool {
	if blank(field) {
		return true
	}
	bits, ok := unpack(field)
	return ok && !slices.ContainsFunc(bits, func(b byte) bool { return b != 0 })
}

// tickedFrom reports an episode of show that field has watched, without the
// episode list: the anchor, the last one ever ticked, is one place known, and
// those before it in its season are at most as many places back as their
// numbers say. All from the episode to the anchor are watched then.
func tickedFrom(field, show string, season, episode int) (anchor string, to int, ok bool) {
	i := strings.LastIndexByte(field, ':')
	j := strings.LastIndexByte(field[:max(i, 0)], ':')
	if j < 0 || blank(field) {
		return "", 0, false
	}
	s, to, ok := episodeOf(show, field[:j])
	n, err := strconv.Atoi(field[j+1 : i])
	if !ok || err != nil || s != season || to < episode || n <= to-episode {
		return "", 0, false
	}
	bits, ok := unpack(field)
	for b := n - 1; ok && b >= n-1-(to-episode); b-- {
		ok = b/8 < len(bits) && bits[b/8]>>(b%8)&1 != 0
	}
	return field[:j], to, ok
}

func encodeWatched(w []bool, ids []string) string {
	bits := make([]byte, (len(w)+7)/8)
	last := 0
	for k, on := range w {
		if on {
			bits[k/8] |= 1 << (k % 8)
			last = k
		}
	}
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write(bits)
	zw.Close()
	anchor := "undefined"
	if last < len(ids) {
		anchor = ids[last]
	}
	return anchor + ":" + strconv.Itoa(last+1) + ":" + base64.StdEncoding.EncodeToString(z.Bytes())
}

// setWatched marks videos in field. It reports false, and leaves the field
// alone, when the field doesn't line up with this episode list.
func setWatched(field string, videos []stremio.Video, marks []string, on bool) (string, bool) {
	ids := episodeIDs(videos)
	if blank(field) {
		if !on {
			return field, false
		}
		w := make([]bool, len(ids))
		hit := false
		for k, id := range ids {
			if slices.Contains(marks, id) {
				w[k], hit = true, true
			}
		}
		if !hit {
			return field, false
		}
		return encodeWatched(w, ids), true
	}
	bits, off, ok := parseField(field, ids)
	if !ok || off+len(ids) > 8<<16 {
		return field, false
	}
	if off < 0 {
		// This list has episodes before the account's first: rebuilt on it,
		// which loses nothing the account had.
		w, _ := decodeWatched(field, ids)
		hit := false
		for k, id := range ids {
			if slices.Contains(marks, id) {
				w[k], hit = on, true
			}
		}
		if !hit {
			return field, false
		}
		return encodeWatched(w, ids), true
	}
	// Changed in place: bits for episodes this list lacks, such as
	// specials another addon has, stay as the account had them.
	head := field[:strings.LastIndexByte(field, ':')]
	i := strings.LastIndexByte(head, ':')
	anchor := head[:i]
	n, _ := strconv.Atoi(head[i+1:])
	hit := false
	for k, id := range ids {
		b := k + off
		if !slices.Contains(marks, id) {
			continue
		}
		hit = true
		for b/8 >= len(bits) {
			bits = append(bits, 0)
		}
		if on {
			bits[b/8] |= 1 << (b % 8)
			if b >= n {
				anchor, n = id, b+1
			}
		} else {
			bits[b/8] &^= 1 << (b % 8)
		}
	}
	if !hit {
		return field, false
	}
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write(bits)
	zw.Close()
	return anchor + ":" + strconv.Itoa(n) + ":" + base64.StdEncoding.EncodeToString(z.Bytes()), true
}
