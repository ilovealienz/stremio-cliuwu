package stremio

import (
	"encoding/json"
	"net/http"
	"strings"
)

// Headers are the request headers a stream's host wants, from
// behaviorHints.proxyHeaders.
type Headers map[string]string

// UnmarshalJSON never fails: a malformed hint mustn't lose the stream list.
func (h *Headers) UnmarshalJSON(b []byte) error {
	var hint struct {
		Request map[string]any `json:"request"`
	}
	json.Unmarshal(b, &hint)
	*h = nil
	for k, v := range hint.Request {
		s, _ := v.(string)
		k = http.CanonicalHeaderKey(k)
		if s == "" || !headerName(k) || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) {
			continue
		}
		switch k {
		case "Host", "Range", "Connection", "Content-Length", "Transfer-Encoding", "Accept-Encoding":
			continue // the player's and downloader's own business
		}
		if *h == nil {
			*h = Headers{}
		}
		(*h)[k] = s
	}
	return nil
}

func headerName(s string) bool {
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return s != ""
}
