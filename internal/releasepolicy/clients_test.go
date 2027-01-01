package releasepolicy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const assessmentScope = `{"directory":"evidence/books","clients":["kiosk","scanner","viewer"]}`
const impacts = `{"product":"books","version":"1.2.0","changes":[{"id":"new-index","summary":"Keep borrowed books in the catalog.",
"clients":[{"client":"kiosk","status":"supported","evidence":"Checkout tests cover the new index."},
{"client":"scanner","status":"excluded","evidence":"Scanners only submit inventory events."},
{"client":"viewer","status":"gap","evidence":"Current viewer expects the old index.","next_step":"Update the index reader before deployment."}]}]}`

func withScope(scope string) string {
	return strings.Replace(example, `"requirements":`, `"client_compatibility":`+scope+`,"requirements":`, 1)
}

func TestReleasePolicyClientScope(t *testing.T) {
	root := t.TempDir()
	name := filepath.Join(root, Path)
	for _, bad := range []string{
		"null", "{}", `{"directory":"evidence","clients":[]}`,
		strings.Replace(assessmentScope, "books", "../books", 1),
		strings.Replace(assessmentScope, "scanner", "kiosk", 1),
		strings.Replace(assessmentScope, "scanner", "Kiosk", 1),
		strings.Replace(assessmentScope, "scanner", "command\nargument", 1),
		strings.Replace(assessmentScope, "scanner", "", 1),
		strings.Replace(assessmentScope, "scanner", "a/b", 1),
		strings.Replace(assessmentScope, "clients", "Clients", 1),
		strings.Replace(assessmentScope, "clients", "tools", 1),
	} {
		write(t, name, withScope(bad))
		if _, err := Load(root); err == nil {
			t.Fatalf("accepted invalid scope %s", bad)
		}
	}
	raw := withScope(assessmentScope)
	var policy Policy
	if err := json.Unmarshal([]byte(raw), &policy); err != nil {
		t.Fatal(err)
	}
	other := policy.Products[0]
	other.ID = "second"
	policy.Products = append(policy.Products, other)
	data, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	write(t, name, string(data))
	if _, err := Load(root); err == nil {
		t.Fatal("ambiguous version file for products that share a directory")
	}
	write(t, name, raw)
	if _, err := Load(root); err != nil {
		t.Fatal(err)
	}
}

func TestReleasePolicyClientAssessment(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, Path), withScope(assessmentScope))
	policy, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	p, err := policy.Select("books")
	if err != nil {
		t.Fatal(err)
	}
	read := Directory(root)
	write(t, filepath.Join(root, p.VersionFile), "1.2.0")
	if err := os.MkdirAll(filepath.Join(root, "notes"), 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, p.HistoryFile), candidate)
	dir := filepath.Join(root, p.ClientCompatibility.Directory)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "1.1.0.json"), impacts)
	if _, err := p.Check(read, ""); err == nil {
		t.Fatal("missing assessment was satisfied by a different version's file")
	}
	path := filepath.Join(dir, "1.2.0.json")
	bad := []string{
		strings.Replace(impacts, "books", "other", 1),
		strings.Replace(impacts, "1.2.0", "1.1.0", 1),
		strings.Replace(impacts, "viewer", "undeclared", 1),
		strings.Replace(impacts, "viewer", "kiosk", 1),
		strings.Replace(impacts, "scanner", "SCANNER", 1),
		strings.Replace(impacts, "supported", "unknown", 1),
		strings.Replace(impacts, "supported", "gap", 1),
		strings.Replace(impacts, "Scanners only submit inventory events.", "placeholder", 1),
		strings.Replace(impacts, "Checkout tests cover the new index.", " ", 1),
		strings.Replace(impacts, "Checkout tests cover the new index.", `Control\u001b[0m`, 1),
		strings.Replace(impacts, "Update the index reader before deployment.", "pending", 1),
		strings.Replace(impacts, `"status":"excluded"`, `"status":"excluded","status":"gap"`, 1),
		strings.Replace(impacts, `"status":"excluded"`, `"status":"excluded","exec":"x"`, 1),
		strings.Replace(impacts, `"status":"excluded"`, `"status":null`, 1),
		strings.Repeat(" ", maxAssessmentBytes) + impacts,
	}
	var a ClientAssessment
	if err := json.Unmarshal([]byte(impacts), &a); err != nil {
		t.Fatal(err)
	}
	one := a.Changes[0]
	second := one
	second.ID = "bulk-update"
	second.Clients = second.Clients[:2]
	for _, changes := range [][]ClientChange{nil, {}, {one, one}, {one, second}} {
		a.Changes = changes
		raw, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		bad = append(bad, string(raw))
	}
	for i, data := range bad {
		write(t, path, data)
		if _, err := p.Check(read, "1.2.0"); err == nil {
			t.Fatalf("case %d accepted invalid coverage", i)
		}
	}
	write(t, path, impacts)
	r, err := p.Check(read, "1.2.0")
	if err != nil || r.ClientCompatibility == nil || r.ClientCompatibility.Changes[0].Clients[2].NextStep == "" {
		t.Fatal("declared gap with follow-up was not preserved", err)
	}
	rJSON, err := json.Marshal(r)
	if err != nil || strings.Contains(string(rJSON), "scanner") {
		t.Fatal("changed the history wire format")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "1.1.0.json"), path); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Check(read, ""); err == nil {
		t.Fatal("followed a symlink in the assessment directory")
	}
}
