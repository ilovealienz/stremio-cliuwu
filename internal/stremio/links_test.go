package stremio

import "testing"

// Only links to a server are kept, and a field of the wrong type still
// doesn't lose the rest.
func TestStreamLinks(t *testing.T) {
	useWorld(t, map[string]any{"a.test/s": map[string]any{"streams": []any{
		map[string]any{"name": 5, "url": "https://x/100%.mkv", "subtitles": []any{
			map[string]any{"id": 1, "url": "HTTP://x/1.srt"}, map[string]any{"url": "file:///etc/passwd"}}},
		map[string]any{"name": "live", "url": "rtmp://x/live"},
		map[string]any{"name": "file", "url": "file:///home/me/x.mkv"},
		map[string]any{"name": "path", "url": "/home/me/x.mkv"},
		map[string]any{"name": "share", "url": `\\x\share\x.mkv`},
		map[string]any{"name": "edl", "url": "edl:///home/me/x.mkv"},
		map[string]any{"name": "memory", "url": "memory://#EXTM3U\n/home/me/x.mkv"},
		map[string]any{"name": "bare", "url": "http"},
	}}})
	var resp struct{ Streams []Stream }
	if err := GetJSON("https://a.test/s", &resp); err != nil {
		t.Fatal(err)
	}
	want := []string{"https://x/100%.mkv", "rtmp://x/live", "", "", "", "", "", ""}
	if len(resp.Streams) != len(want) {
		t.Fatalf("%d streams", len(resp.Streams))
	}
	for i, s := range resp.Streams {
		if s.URL != want[i] {
			t.Errorf("%s: url %q, want %q", s.Name, s.URL, want[i])
		}
	}
	if subs := resp.Streams[0].Subtitles; len(subs) != 2 || subs[0].URL != "HTTP://x/1.srt" || subs[1].URL != "" {
		t.Errorf("subtitles: %+v", subs)
	}
}
