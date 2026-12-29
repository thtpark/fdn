package upgrade

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func TestRollbackInventoryObservesWithoutRetiring(t *testing.T) {
	n, rec, record, job, current, signer := verificationFixtureWithSigner(t, nil)
	older, _ := verifiedOfficialBackup(t, n, previousOfficialPermit(t, job.Permit, signer, "previous"))
	rec.calls = nil // End the fixture backup before observing read-only inventory.
	ctx := context.Background()
	record.Request.OperationID = "ordinary-inspection"
	record.Request.Native = domain.UpgradeNativeRequest{Action: "inspect", ID: "inspection"}
	inspect := func(expected string) {
		t.Helper()
		r, err := n.Handle(ctx, record.Request.Native)
		if err != nil || r.Code != expected {
			t.Fatalf("inventory %q, want %q, err %v", r.Code, expected, err)
		}
		r.Platform = record.Request.Platform
		if err := ValidatePreflightResult(record, r, n.Now().Unix()); err != nil {
			t.Fatal(err)
		}
		r.Code = "private-name"
		if ValidatePreflightResult(record, r, n.Now().Unix()) == nil {
			t.Fatal("unbounded or private code accepted")
		}
	}
	inspect("official-rollbacks.2.0.1")
	for _, name := range []string{"unfinished", "internal-paired"} {
		path := filepath.Join(n.Policy.StateDir, name)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, coldBackupArchive), []byte("partial"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	inspect("official-rollbacks.2.1.1")
	requireBackupEntry(t, older, coldBackupArchive, true)
	requireBackupEntry(t, older, backupRetirementFile, false)
	if err := os.Remove(filepath.Join(current, "backup-result.json")); err != nil {
		t.Fatal(err)
	}
	inspect("official-rollbacks.1.2.0")
	if err := os.Symlink(older, filepath.Join(n.Policy.StateDir, "moved")); err != nil {
		t.Fatal(err)
	}
	inspect("")
}

func TestParseRollbackInventoryBounded(t *testing.T) {
	for _, bad := range []string{"", "0.0.0", "official-rollbacks.1.2", "official-rollbacks.-1.0.0", "official-rollbacks.1.0.2",
		"official-rollbacks.0.0.1", "official-rollbacks.1.1024.1", "official-rollbacks.01.0.1", "official-rollbacks.1.0.1.more"} {
		if _, _, _, ok := ParseRollbackInventory(bad); ok {
			t.Fatal(bad)
		}
	}
	v, p, c, ok := ParseRollbackInventory("official-rollbacks.1.1023.1")
	if !ok || v != 1 || p != 1023 || !c {
		t.Fatal(v, p, c, ok)
	}
}
