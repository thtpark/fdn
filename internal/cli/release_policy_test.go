package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleasePolicyReadOnlyCLI(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	for name, value := range map[string]string{"release-policy.json": `{"schema":1,"products":[{"id":"books","version_file":"VER","history_file":"log.jsonl","requirements":[{"role":"reviewer","text":"Review the change."}]}]}`, "VER": "4.1.2", "log.jsonl": `{"version":"4.1.2","status":"prepared","summary":"Record new library opening hours."}`} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, action := range []string{"policy", "check"} {
		result, code := invoke(t, "agent", []string{"release", action, "--root", root, "--product", "books"}, nil)
		if code != 0 || !strings.Contains(string(result.Data), "Review the change.") {
			t.Fatal(result, code)
		}
		if _, code = invoke(t, "agent", []string{"release", action, "--root", root, "--product", "not-present"}, nil); code == 0 {
			t.Fatal("unexpected product")
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".foundation")); !os.IsNotExist(err) {
		t.Fatal("offline command created runtime state", err)
	}
}
