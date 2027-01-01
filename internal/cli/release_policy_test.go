package cli

import (
	"encoding/json"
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

func TestReleasePolicyClientCheckCLI(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	put := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("release-policy.json", `{"schema":1,"products":[{"id":"library","version_file":"V","history_file":"log","client_compatibility":{"directory":"coverage","clients":["reader"]},"requirements":[{"role":"reviewer","text":"Check reader compatibility."}]}]}`)
	put("V", "3")
	put("log", `{"version":"3","status":"prepared","summary":"Search across collections."}`)
	p, code := invoke(t, "agent", []string{"release", "policy", "--root", root, "--product", "library"}, nil)
	if code != 0 || !strings.Contains(string(p.Data), `"clients":["reader"]`) {
		t.Fatal(p, code)
	}
	check := []string{"release", "check", "--root", root}
	if _, code := invoke(t, "agent", check, nil); code == 0 {
		t.Fatal("unassessed candidate passed")
	}
	if err := os.Mkdir(filepath.Join(root, "coverage"), 0700); err != nil {
		t.Fatal(err)
	}
	put("coverage/3.json", `{"product":"library","version":"3","changes":[{"id":"search","summary":"Search across collections.","clients":[{"client":"reader","status":"gap","evidence":"Search covers one collection.","next_step":"Add the collection selector."}]}]}`)
	r, code := invoke(t, "agent", check, nil)
	var data map[string]json.RawMessage
	if code != 0 || json.Unmarshal(r.Data, &data) != nil ||
		!strings.Contains(string(data["client_compatibility"]), `"next_step":"Add the collection selector."`) ||
		string(data["review_required"]) != "true" || strings.Contains(string(data["history"]), "client_compatibility") {
		t.Fatal(r, code)
	}
}
