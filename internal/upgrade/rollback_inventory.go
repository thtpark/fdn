package upgrade

import (
	"os"
	"strconv"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/secure"
)

const rollbackCode = "official-rollbacks."

func rollbackInventoryCode(verified, protected, current int) string {
	return rollbackCode + strconv.Itoa(verified) + "." + strconv.Itoa(protected) + "." + strconv.Itoa(current)
}

// ParseRollbackInventory accepts only the fixed, bounded agent inspection
// summary. An older receiver or an unreadable history gives no observation.
func ParseRollbackInventory(code string) (verified, protected int, current, ok bool) {
	if len(code) > len(rollbackCode)+11 || !strings.HasPrefix(code, rollbackCode) {
		return
	}
	parts := strings.Split(code[len(rollbackCode):], ".")
	if len(parts) != 3 {
		return
	}
	v, e1 := strconv.Atoi(parts[0])
	p, e2 := strconv.Atoi(parts[1])
	c, e3 := strconv.Atoi(parts[2])
	if e1 != nil || e2 != nil || e3 != nil || v < 0 || p < 0 || v+p > 1024 || c < 0 || c > 1 || c > v || code != rollbackInventoryCode(v, p, c) {
		return
	}
	return v, p, c == 1, true
}

// Inspect only bounded local metadata and age headers. The installation and
// retirement paths separately verify the encrypted bytes. Never transmit
// archive names, keys, past sources or permits, or infer zero on a read error.
func (n *Native) rollbackInventory(version, commit string, generation int64) string {
	p := n.Policy
	if p.Role != "agent" || protected(p.StateDir, uint32(os.Geteuid())) != nil {
		return ""
	}
	root, err := os.OpenRoot(p.StateDir)
	if err != nil {
		return ""
	}
	defer root.Close()
	if _, err := privateBackupDirectory(root, "."); err != nil {
		return ""
	}
	entries, err := backupDirectoryEntries(root, 1024)
	if err != nil {
		return ""
	}
	ca, err := secure.ReadPublic(p.CAFile, domain.MaxBody)
	if err != nil {
		return ""
	}
	verified, uncertain, current := 0, 0, 0
	for _, entry := range entries {
		name := entry.Name()
		if !domain.ValidOperation(name) || strings.HasPrefix(name, "internal-") {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return ""
		}
		if !entry.IsDir() {
			continue
		}
		dir, err := openBackupJob(root, name)
		if err != nil {
			return ""
		}
		_, err = dir.Lstat(coldBackupArchive)
		if os.IsNotExist(err) {
			dir.Close()
			continue
		}
		if err != nil {
			dir.Close()
			return ""
		}
		var job nativeJob
		valid := decodeBackupMetadata(dir, "job.json", &job)
		c := job.Permit.Proposal.Challenge
		r := job.Permit.Proposal.Release
		if !valid || c.InstanceID != p.InstanceID || c.TargetID != p.TargetID || c.Role != p.Role || c.Generation != generation ||
			n.officialBackupCandidate(dir, name, "", job, ca).digest == "" {
			uncertain++
		} else {
			verified++
			if r.Version == version && r.Commit == commit {
				current++
			}
		}
		dir.Close()
	}
	if current != 1 {
		current = 0
	}
	return rollbackInventoryCode(verified, uncertain, current)
}
