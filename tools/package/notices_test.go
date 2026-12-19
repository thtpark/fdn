package main

import (
	"bytes"
	"os"
	"testing"
)

func TestPackageIncludesFoundationAndDependencyNotices(t *testing.T) {
	license, err := os.ReadFile("../../LICENSE")
	if err != nil {
		t.Fatal(err)
	}
	data, err := packageNotices()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, license) {
		t.Fatal("packaged notices must begin with the complete Foundation license")
	}
	data = data[len(license):]
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("Third-party license notices")) {
		t.Fatal("dependency notices must be separate from the Foundation license")
	}
	for _, expected := range [][]byte{[]byte("Go runtime"), []byte("modernc.org/sqlite"), []byte("filippo.io/age"), []byte("golang.org/x/term")} {
		if !bytes.Contains(data, expected) {
			t.Fatal("missing required notice", string(expected))
		}
	}
	if bytes.Contains(data, []byte("github.com/thtpark/fdn")) {
		t.Fatal("private project source was treated as a third-party module")
	}
}
