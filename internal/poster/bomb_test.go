package poster

import (
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"testing"
)

// bombWebp is a few dozen bytes that say they're 1x1 and hold a blank
// 16384x16384, which takes 2 GB to decode.
func bombWebp() []byte {
	var bits []byte
	n := 0
	put := func(v, count int) {
		for i := range count {
			if n%8 == 0 {
				bits = append(bits, 0)
			}
			bits[n/8] |= byte(v>>i&1) << (n % 8)
			n++
		}
	}
	put(0x2f, 8)   // VP8L
	put(16383, 14) // width - 1
	put(16383, 14) // height - 1
	put(0, 1+3)    // no alpha, version
	put(0, 1+1+1)  // no transform, colour cache or code groups
	for range 5 {  // a code of one symbol, 0, takes no bits a pixel
		put(1, 1)
		put(0, 3)
	}
	bits = append(bits, make([]byte, 40-len(bits))...)
	chunk := func(id string, b []byte) []byte {
		return append(binary.LittleEndian.AppendUint32([]byte(id), uint32(len(b))), b...)
	}
	body := append([]byte("WEBP"), chunk("VP8X", make([]byte, 10))...)
	return chunk("RIFF", append(body, chunk("VP8L", bits)...))
}

func TestWebpBombIsRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(bombWebp()) }))
	defer srv.Close()
	if img, ok := posterImg(srv.URL); ok {
		t.Errorf("decoded %v", img.Bounds())
	}
}
