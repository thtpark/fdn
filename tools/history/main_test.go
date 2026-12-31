package main

import (
	"strings"
	"testing"
)

func TestJournalAppendOnly(t *testing.T) {
	published := `{"version":"0.1.0","status":"published","summary":"original"}` + "\n"
	pending := `{"version":"0.1.1","status":"unreleased","summary":"planned"}` + "\n"
	ready := strings.ReplaceAll(pending, "unreleased", "published")
	for _, ok := range []string{published + pending, published + ready, published + ready + strings.ReplaceAll(pending, "0.1.1", "0.1.2")} {
		if err := checkAppendOnly([]byte(published+pending), []byte(ok)); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{published, strings.ReplaceAll(published, "original", "different") + ready, published + strings.ReplaceAll(ready, "0.1.1", "0.1.2")} {
		if checkAppendOnly([]byte(published+pending), []byte(bad)) == nil {
			t.Fatal(bad)
		}
	}
}
