package stremio

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestProxyHeaders(t *testing.T) {
	for hint, want := range map[string]Headers{
		`{"request":{"user-agent":"Stremio","Referer":"https://x/, y"},"response":{"a":"b"}}`: {"User-Agent": "Stremio", "Referer": "https://x/, y"},
		`{"request":{"A":"1\r\nB: 2","C:":"x","":"x","D":5,"E":null,"F":"ok"}}`:               {"F": "ok"},
		`{"request":{"Range":"bytes=0-","host":"h","accept-encoding":"gzip"}}`:                nil,
		`{"request":[]}`: nil, `null`: nil, `"x"`: nil, `[1]`: nil, `{}`: nil,
	} {
		var st Stream
		if err := json.Unmarshal([]byte(`{"behaviorHints":{"proxyHeaders":`+hint+`,"filename":"f"},"url":"http://x"}`), &st); err != nil {
			t.Errorf("%s: %v", hint, err)
		}
		if got := st.BehaviorHints.ProxyHeaders; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v", hint, got)
		}
		if st.URL != "http://x" || st.BehaviorHints.Filename != "f" {
			t.Errorf("%s: lost the rest", hint)
		}
	}
}
