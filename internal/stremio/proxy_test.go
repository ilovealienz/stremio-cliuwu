package stremio

import (
	"net/http"
	"reflect"
	"testing"
)

// HTTPS_PROXY and friends are honoured, as with Go's default client.
func TestHTTPClientUsesProxyEnv(t *testing.T) {
	tr := HTTPClient.Transport.(*http.Transport)
	if tr.Proxy == nil || reflect.ValueOf(tr.Proxy).Pointer() != reflect.ValueOf(http.ProxyFromEnvironment).Pointer() {
		t.Fatal("proxy settings ignored")
	}
}
