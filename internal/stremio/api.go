package stremio

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"sync"
	"time"

	"stremio-cliuwu/internal/cache"
)

const (
	urlCinemeta = "https://v3-cinemeta.strem.io"
	urlOMDB     = "https://www.omdbapi.com"
)

var HTTPClient = &http.Client{
	Timeout:       15 * time.Second,
	CheckRedirect: Redirect,
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment, // a Transport of our own drops this default
		DialContext: (&net.Dialer{
			Timeout:       10 * time.Second,
			KeepAlive:     30 * time.Second,
			FallbackDelay: -1, // prefer IPv4
		}).DialContext,
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     90 * time.Second, // unset kept every addon's connection open all session
		HTTP2:               PingHTTP2,
	},
}

// PingHTTP2 drops a connection that has gone dead, such as after a VPN or
// network change. HTTP/2 would go on using it, and every request to that host
// time out, for up to 15 minutes.
var PingHTTP2 = &http.HTTP2Config{SendPingTimeout: 10 * time.Second, PingTimeout: 5 * time.Second}

// Redirect follows up to ten redirects, as Go does, but without telling the
// next host where from: the URL can carry a key. A Referer that was asked for
// stays.
func Redirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if via[0].Header.Get("Referer") == "" {
		req.Header.Del("Referer")
	}
	return nil
}

// HTTPError is a response with an error status.
type HTTPError struct{ Code int }

func (e *HTTPError) Error() string { return fmt.Sprintf("http %d", e.Code) }

func GetJSON(u string, out any) error { return GetJSONTimeout(u, out, 0) }

// GetJSONTimeout is GetJSON with a deadline of its own.
//
// A manifest is a few hundred bytes and either answers quickly or isn't
// coming. Letting it use the full fifteen second client timeout meant one
// unresponsive addon delayed everything waiting on the set.
func GetJSONTimeout(u string, out any, timeout time.Duration) error {
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return CleanErr(err)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Accept-Language", "en-GB,en;q=0.9")

	if timeout > 0 {
		c, cancel := context.WithTimeout(req.Context(), timeout)
		defer cancel()
		req = req.WithContext(c)
	}

	r, err := HTTPClient.Do(req)
	if err != nil {
		return CleanErr(err)
	}
	defer r.Body.Close()
	if r.StatusCode >= 400 {
		return &HTTPError{Code: r.StatusCode}
	}

	// A dead or moved addon usually answers with a web page rather than a
	// 404, and the decoder then reports `invalid character '<'`, which tells
	// you nothing about what went wrong. Peeking at the first byte costs
	// nothing and turns it into something actionable.
	body := bufio.NewReader(&capped{r: r.Body, left: maxResponse})
	if b, err := body.Peek(1); err == nil && (b[0] == '<') {
		return fmt.Errorf("got a web page, not json — wrong url, or the addon has moved")
	}

	err = json.NewDecoder(body).Decode(out)
	cleanStrings(reflect.ValueOf(out))

	// A field whose type doesn't match isn't a reason to throw the response
	// away. Addons disagree on whether runtime, imdbRating and version are
	// strings or numbers, and encoding/json saves the type error and decodes
	// everything else — so the object is intact, and returning the error here
	// is what discarded it. The cost was a blank info panel, a missing episode
	// list, or an addon marked dead, cached for the next half hour.
	//
	// Syntax errors stay fatal because they're still returned. A wholly wrong
	// shape decodes to a zero value, which every caller already rejects by
	// checking that a required field came back.
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		return nil
	}
	if errors.Is(err, errTooBig) {
		return errTooBig
	}
	return err
}

// maxResponse caps a reply. The biggest real ones (a long show's episode
// list, a few hundred streams) are a few MB; a broken addon sending without
// end would otherwise fill memory until the timeout.
const maxResponse = 16 << 20

// maxValues caps the values in a reply, counted by its commas. A stream takes
// hundreds of bytes once read but can be sent in two, so 16 MB of tiny ones
// took over 3 GB.
const maxValues = 500_000

var errTooBig = errors.New("reply too big — not a normal addon answer")

type capped struct {
	r      io.Reader
	left   int64
	commas int
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, errTooBig
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if c.commas += bytes.Count(p[:n], []byte(",")); c.commas > maxValues {
		return 0, errTooBig
	}
	return n, err
}

// ── Streams ───────────────────────────────────────────────────────────────────

// Debrid providers hand out time-limited URLs, so this TTL is deliberately
// short. InvalidateStreams drops an entry when a stream fails to open.
// Keyed per addon, and only set when that addon answered.
var cacheStreams = cache.New[[]Stream](5*time.Minute, 400)

// streamFailed holds addons that just failed, so reopening the list doesn't
// wait out the same timeout again.
var streamFailed = cache.New[bool](30*time.Second, 400)

// addonDown holds addons that timed out, so other episodes skip them for a
// while instead of each waiting out the timeout. ForgetDownAddons asks again.
var addonDown = cache.New[bool](2*time.Minute, 100)

// ForgetDownAddons asks the addons that timed out again on the next fetch.
func ForgetDownAddons() { addonDown.Clear() }

func isTimeout(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout()
}

func streamKey(videoID, base string) string { return videoID + "\x00" + base }

// streamFlight joins concurrent fetches of the same addon and video.
var streamFlight = struct {
	mu    sync.Mutex
	calls map[string]*streamCall
}{calls: map[string]*streamCall{}}

type streamCall struct {
	done    chan struct{}
	streams []Stream
	ok      bool
}

func fetchStreams(key, base, u string) ([]Stream, bool) {
	streamFlight.mu.Lock()
	if c, busy := streamFlight.calls[key]; busy {
		streamFlight.mu.Unlock()
		<-c.done
		return c.streams, c.ok
	}
	c := &streamCall{done: make(chan struct{})}
	streamFlight.calls[key] = c
	streamFlight.mu.Unlock()

	var resp struct {
		Streams []Stream `json:"streams"`
	}
	err := GetJSON(u, &resp)
	var he *HTTPError
	if errors.As(err, &he) && he.Code == http.StatusNotFound {
		err = nil // the addon has nothing for this id
	}
	if err == nil {
		cacheStreams.Set(key, resp.Streams)
		c.streams, c.ok = resp.Streams, true
	} else {
		streamFailed.Set(key, true)
		if isTimeout(err) {
			addonDown.Set(base, true)
		}
	}

	streamFlight.mu.Lock()
	delete(streamFlight.calls, key)
	streamFlight.mu.Unlock()
	close(c.done)
	return c.streams, c.ok
}

func InvalidateStreams(videoID string) {
	cacheStreams.DeletePrefix(videoID + "\x00")
	streamFailed.DeletePrefix(videoID + "\x00")
}

// RetryStreams is GetStreams ignoring recent failures, so only the addons that
// failed are asked again.
func RetryStreams(addons []Addon, mediaType, videoID string) ([]Stream, int) {
	streamFailed.DeletePrefix(videoID + "\x00")
	return GetStreams(addons, mediaType, videoID)
}

// RetryAllStreams is RetryStreams for when nothing playable came back, so the
// addons that timed out are asked again too.
func RetryAllStreams(addons []Addon, mediaType, videoID string) ([]Stream, int) {
	ForgetDownAddons()
	return RetryStreams(addons, mediaType, videoID)
}

// ClearCaches forgets every addon response: catalogs, searches, series,
// metas, subtitles and streams.
func ClearCaches() {
	cacheCatalog.Clear()
	cacheSearch.Clear()
	cacheSeries.Clear()
	CacheMetaDetail.Clear()
	CacheSubs.Clear()
	cacheOmdb.Clear()
	ClearStreams()
	addonDown.Clear()
}

// ClearStreams drops every cached stream list and remembered failure.
func ClearStreams() {
	cacheStreams.Clear()
	streamFailed.Clear()
}

// GetStreams also returns how many addons failed or were skipped for failing.
func GetStreams(addons []Addon, mediaType, videoID string) ([]Stream, int) {
	// Addons that can serve this id, in configured order.
	var usable []Addon
	for _, a := range addons {
		if a.Err != nil || !a.SupportsStream(mediaType, videoID) {
			continue
		}
		base := addonBase(a)
		if base == "" {
			continue
		}
		if stremioServer(base) {
			continue
		}
		usable = append(usable, a)
	}

	// Fan out — a debrid addon can take several seconds on its own, and doing
	// these serially was the single slowest thing in the old client.
	results := make([][]Stream, len(usable))
	failed := make([]bool, len(usable))
	var wg sync.WaitGroup
	for i, a := range usable {
		key := streamKey(videoID, addonBase(a))
		if v, ok := cacheStreams.Get(key); ok {
			results[i] = v
			continue
		}
		if _, ok := streamFailed.Get(key); ok {
			failed[i] = true
			continue
		}
		if _, ok := addonDown.Get(addonBase(a)); ok {
			failed[i] = true
			continue
		}
		wg.Add(1)
		go func(i int, a Addon) {
			defer wg.Done()
			u := Resource(addonBase(a), fmt.Sprintf("/stream/%s/%s.json", url.PathEscape(mediaType), url.PathEscape(videoID)))
			streams, ok := fetchStreams(key, addonBase(a), u)
			results[i], failed[i] = streams, !ok
		}(i, a)
	}
	wg.Wait()

	var all []Stream
	nFailed := 0
	for i, r := range results {
		if failed[i] {
			nFailed++
		}
		for _, st := range r {
			st.Addon = usable[i].Manifest.Name
			st.Rank = i // position in the configured order
			all = append(all, st)
		}
	}
	return all, nFailed
}
