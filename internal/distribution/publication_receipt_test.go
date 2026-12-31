package distribution

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicationReceiptOnlyAfterLiveRelease(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("workflow receipt test requires jq")
	}
	script, err := filepath.Abs("../../scripts/confirm-publication.sh")
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.Repeat("a", 40)
	const good = `{"tagName":"v1.2.3","publishedAt":"2026-01-01T00:00:00Z","isDraft":false,"isPrerelease":false,"databaseId":7,"url":"https://github.com/sample/product/releases/tag/v1.2.3"}`
	for _, tc := range []struct {
		name, metadata, tag string
		valid               bool
	}{
		{"published", good, commit, true},
		{"draft", strings.Replace(good, "false", "true", 1), commit, false},
		{"tag moved", good, strings.Repeat("b", 40), false},
		{"wrong tag", strings.ReplaceAll(good, "v1.2.3", "v1.2.4"), commit, false},
		{"missing time", strings.Replace(good, "2026-01-01T00:00:00Z", "", 1), commit, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "VERSION"), []byte("1.2.3\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(`#!/bin/sh
case "$1 $2" in
 'release view') printf '%s\n' "$FIXTURE_RELEASE" ;;
 'api repos/sample/product/commits/v1.2.3') printf '%s\n' "$FIXTURE_TAG" ;;
 *) exit 2 ;;
esac
`), 0700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", script)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "GITHUB_REPOSITORY=sample/product", "GITHUB_STEP_SUMMARY=" + dir + "/summary", "RELEASE_COMMIT=" + commit, "FIXTURE_RELEASE=" + tc.metadata, "FIXTURE_TAG=" + tc.tag}
			output, err := cmd.CombinedOutput()
			if (err == nil) != tc.valid {
				t.Fatal(string(output), err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "publish", "publication.json"))
			if tc.valid && (err != nil || !strings.Contains(string(data), commit) || !strings.Contains(string(data), `"status":"published"`)) || !tc.valid && !os.IsNotExist(err) {
				t.Fatal(string(data), err)
			}
		})
	}
}
