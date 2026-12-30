package download

import (
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// lostErr is a download stopped by the network, not by the file or the link.
type lostErr struct {
	error
	silent bool // the server was never reached, as when offline
}

func (e lostErr) Unwrap() error { return e.error }

// retryIn is the wait before each try after a lost connection. The last goes
// on for as long as the server can't be reached.
var retryIn = []time.Duration{5 * time.Second, 15 * time.Second, time.Minute}

// retryPoll is how often the queue looks whether a wait is over.
var retryPoll = 500 * time.Millisecond

// holds is how many waits in a row the rest of the queue waits out too, so a
// short drop doesn't leave every download part done.
const holds = 2

// lost marks a request error that is the network's.
func lost(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) { // it passes for a net.Error whatever is in it
		err = ue.Err
	}
	var ne net.Error
	var op *net.OpError
	switch {
	case errors.As(err, &op) && op.Op == "remote error": // tls turned down
		return err
	case errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, syscall.ECONNRESET), strings.HasPrefix(err.Error(), "http2: "):
		return lostErr{linkErr(err), false}
	case errors.As(err, &ne):
		return lostErr{linkErr(err), true}
	}
	return linkErr(err)
}

// again puts a download that lost its connection back in the queue. It
// reports false once the server has cut it off too often without getting any
// further. Callers hold d.mu.
func (d *Downloader) again(dl *Download, err error) bool {
	var le lostErr
	if !errors.As(err, &le) {
		return false
	}
	if dl.Done > dl.best {
		dl.best, dl.tries, dl.cuts = dl.Done, 0, 0
	}
	if !le.silent {
		if dl.cuts++; dl.cuts > len(retryIn) {
			return false
		}
	}
	dl.after = time.Now().Add(retryIn[min(dl.tries, len(retryIn)-1)])
	dl.tries++
	dl.State, dl.Err, dl.Speed = Queued, nil, 0
	dl.Waiting = true
	return true
}

// fresh forgets earlier tries, for one started by hand. Callers hold d.mu.
func (dl *Download) fresh() {
	dl.best, dl.tries, dl.cuts, dl.after, dl.Waiting = 0, 0, 0, time.Time{}, false
}
