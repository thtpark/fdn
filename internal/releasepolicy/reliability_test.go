package releasepolicy

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const reliabilityScope = `{"schema":1,"directory":"evidence/safety"}`
const reliabilityProof = `{"schema":1,"product":"books","version":"1.2.0","changes":[{"id":"new-index",
"interruption":"Lost index receipt after the write.",
"replay":"Reuse the catalog entry key.",
"recovery":"Look up the original entry.",
"scope_release":"Release the book when the entry is reconciled.",
"upgrade":"Read the old catalog schema.",
"failure_tests":[{"source":"suite/test.spec","case":"lost_receipt","fault":"Drop the write receipt.","expected":"Return the same catalog ID."}]}]}`

func withReliability(policy, scope string) string {
	return strings.Replace(policy, `"requirements":`, `"reliability":`+scope+`,"requirements":`, 1)
}

func TestReleasePolicyReliabilityScope(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, Path)
	for _, scope := range []string{
		"null", "{}", strings.Replace(reliabilityScope, "1", "2", 1),
		strings.Replace(reliabilityScope, "safety", "../safety", 1),
		strings.Replace(reliabilityScope, "safety", "BOOKS", 1),
		strings.Replace(reliabilityScope, "schema", "Schema", 1),
	} {
		write(t, path, withReliability(withScope(assessmentScope), scope))
		if _, err := Load(root); err == nil {
			t.Fatalf("invalid reliability scope accepted %s", scope)
		}
	}
	write(t, path, withReliability(example, reliabilityScope))
	if _, err := Load(root); err == nil {
		t.Fatal("no client inventory to bind the release contract")
	}
}

func TestReleasePolicyReliabilityCoverage(t *testing.T) {
	const proof = "evidence/safety/1.2.0.json"
	const source = "suite/test.spec"
	files := map[string]string{
		Path:      withReliability(withScope(assessmentScope), reliabilityScope),
		"VERSION": "1.2.0", "notes/releases.jsonl": candidate,
		"evidence/books/1.2.0.json":  impacts,
		"evidence/safety/1.1.0.json": reliabilityProof,
		source:                       "case lost_receipt { simulate timeout }",
	}
	read := func(name string, limit int64) ([]byte, error) {
		text, ok := files[name]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return []byte(text), nil
	}
	policy, err := Read(read)
	if err != nil {
		t.Fatal(err)
	}
	product := policy.Products[0]
	check := func(want bool) {
		t.Helper()
		got, err := product.Check(read, "1.2.0")
		if (err == nil) != want {
			t.Fatalf("expected success %v, got %v", want, err)
		}
		if want {
			data, err := json.Marshal(got)
			if err != nil || strings.Contains(string(data), "lost_receipt") || got.Reliability == nil || got.Reliability.Source != proof {
				t.Fatal("lost evidence or changed history format")
			}
		}
	}
	check(false) // A different version cannot supply the evidence.
	for _, edit := range [][2]string{
		{`"schema":1`, `"schema":2`}, {"books", "other"}, {"1.2.0", "1.3.0"},
		{"new-index", "NEW-INDEX"}, {"new-index", "other"},
		{`"interruption":`, `"interruption":null,"duplicate":`},
		{`"replay":`, `"replay":"duplicate","replay":`},
		{"Look up the original entry.", "placeholder"},
		{"Read the old catalog schema.", "Not applicable."},
		{"Read the old catalog schema.", "Reuse the catalog entry key."},
		{"Release the book when the entry is reconciled.", " "},
		{"Drop the write receipt.", "pending"},
		{"Return the same catalog ID.", "Drop the write receipt."},
		{source, "../secret"}, {source, proof}, {"lost_receipt", "lost_receipt; exit"},
		{`"case":`, `"exec":"untrusted","case":`},
		{`"fault":`, `"result":"passed","fault":`},
	} {
		files[proof] = strings.Replace(reliabilityProof, edit[0], edit[1], 1)
		check(false)
	}
	var a ReliabilityAssessment
	if err := json.Unmarshal([]byte(reliabilityProof), &a); err != nil {
		t.Fatal(err)
	}
	change := a.Changes[0]
	empty := change
	empty.FailureTests = nil
	duplicate := change
	duplicate.FailureTests = append(duplicate.FailureTests, duplicate.FailureTests[0])
	for _, changes := range [][]ReliabilityChange{{}, {change, change}, {empty}, {duplicate}} {
		a.Changes = changes
		b, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		files[proof] = string(b)
		check(false)
	}
	files[proof] = strings.Repeat(" ", maxAssessmentBytes) + reliabilityProof
	check(false)
	files[proof] = reliabilityProof
	check(true)
	delete(files, source)
	check(false)
	for _, content := range []string{"lost_receipt2", "xlost_receipt", strings.Repeat(" ", 256<<10) + "lost_receipt"} {
		files[source] = content
		check(false)
	}
	root := t.TempDir()
	for path, data := range files {
		name := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if path != source {
			write(t, name, data)
		}
	}
	write(t, filepath.Join(root, "target"), "lost_receipt")
	if err := os.Symlink(filepath.Join(root, "target"), filepath.Join(root, source)); err != nil {
		t.Fatal(err)
	}
	if _, err := product.Check(Directory(root), ""); err == nil {
		t.Fatal("followed a symlink to an unreviewed test")
	}
}
