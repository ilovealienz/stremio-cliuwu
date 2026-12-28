package account

import "testing"

func TestLinkExpiresInWallTime(t *testing.T) {
	setup(t)
	l, err := NewLink()
	if err != nil {
		t.Fatal(err)
	}
	if l.Expires != l.Expires.Round(0) {
		t.Error("the code's time stands still while the computer sleeps")
	}
}
