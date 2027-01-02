package releasepolicy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const example = `{"schema":1,"products":[{"id":"books","version_file":"VERSION","history_file":"notes/releases.jsonl","require_compatibility":true,"requirements":[{"role":"author","text":"Explain any format changes."},{"role":"reviewer","text":"Verify the conversion."}]}]}`
const candidate = `{"version":"1.2.0","status":"prepared","compatibility":"breaking","summary":"Updated the file format.","rationale":"Keep data for multiple libraries.","migrations":["Convert the index before updating."]}`

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestReleasePolicyLocalBoundaries(t *testing.T) {
	root := t.TempDir()
	if p, err := Load(root); p != nil || err != nil {
		t.Fatal(p, err)
	}
	filename := filepath.Join(root, Path)
	for _, bad := range []string{example + example, strings.Replace(example, "1,", "2,", 1), strings.Replace(example, "1,", "1,\"schema\":1,", 1), strings.Replace(example, "schema", "Schema", 1), strings.Replace(example, "VERSION", "../VERSION", 1), strings.Replace(example, "notes/", "/tmp/", 1), strings.Replace(example, "reviewer", "run", 1), strings.Repeat(" ", MaxBytes) + example, `{"schema":1,"products":[]}`, strings.Replace(example, "requirements", "exec", 1)} {
		write(t, filename, bad)
		if _, err := Load(root); err == nil {
			t.Fatalf("accepted bad policy %.32s", bad)
		}
	}
	write(t, filename, example)
	p, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := p.Select("books")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Select("other"); err == nil {
		t.Fatal("undeclared product")
	}
	write(t, filepath.Join(root, "VERSION"), "1.2.0\n")
	other := t.TempDir()
	write(t, filepath.Join(other, "releases.jsonl"), candidate)
	if err := os.Symlink(other, filepath.Join(root, "notes")); err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Check(Directory(root), ""); err == nil {
		t.Fatal("followed symlink to a different root")
	}
	if err := os.Remove(filename); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "absent"), filename); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root); err == nil {
		t.Fatal("ignored symlink policy")
	}
	if err := os.Remove(filename); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filename, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root); err == nil {
		t.Fatal("accepted FIFO")
	}
}

func TestReleasePolicyEvidence(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, Path), example)
	p, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	product, err := p.Select("")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "VERSION"), "1.2.0\n")
	if err := os.Mkdir(filepath.Join(root, "notes"), 0700); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(root, product.HistoryFile)
	read := Directory(root)
	for _, bad := range []string{
		strings.Replace(candidate, "1.2.0", "1.1.0", 1),
		strings.Replace(candidate, "prepared", "published", 1),
		strings.Replace(candidate, "breaking", "unknown", 1),
		strings.Replace(candidate, "Updated the file format.", "TODO", 1),
		strings.Replace(candidate, "Keep data for multiple libraries.", "", 1),
		strings.Replace(candidate, `"Convert the index before updating."`, "", 1),
		strings.Replace(candidate, `"compatibility":"breaking",`, "", 1),
		strings.Replace(candidate, `"summary":`, `"status":"prepared","summary":`, 1),
	} {
		write(t, journal, bad)
		if _, err := product.Check(read, ""); err == nil {
			t.Fatal("bad evidence accepted", bad)
		}
	}
	write(t, journal, strings.Replace(candidate, "prepared", "unreleased", 1))
	if _, err := product.Validate(read, "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := product.Check(read, ""); err == nil {
		t.Fatal("pending candidate was accepted for release")
	}
	write(t, journal, candidate+"\n")
	if _, err := product.Check(read, "1.1.0"); err == nil {
		t.Fatal("mismatched build")
	}
	if r, err := product.Check(read, "1.2.0"); err != nil || r.Status != "prepared" {
		t.Fatal(err, r)
	}
}
