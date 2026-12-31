package identityservice

import (
	"net/url"
	"testing"
)

func TestHistoryProxyBounds(t *testing.T) {
	for _, tc := range []struct {
		path string
		ok   bool
	}{
		{"/v1/version-history?limit=50&view=overview&from=0.3.89&to=0.3.99&cursor=h1.9.abc", true},
		{"/v1/version-history?search=0.3.", true},
		{"/v1/version-history?cursor=x&cursor=y", false},
		{"/v1/version-history?query=x", false},
		{"/v1/history?cursor=x", false},
		{"/v1/protocol?search=0", false},
	} {
		u, err := url.Parse(tc.path)
		if err != nil || ordinaryPath("GET", u) != tc.ok || ordinaryPath("POST", u) {
			t.Fatal(tc, err)
		}
	}
}
