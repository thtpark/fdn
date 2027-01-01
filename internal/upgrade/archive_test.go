package upgrade

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func fixtureExecutable(version, commit, name string) []byte {
	return []byte(fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' '{\"ok\":true,\"data\":{\"version\":\"%s\",\"commit\":\"%s\",\"binary\":\"%s\"}}'\n", version, commit, name))
}

func writeFixtureExecutable(path string, data []byte, mode os.FileMode) error {
	if err := os.WriteFile(path, data, 0600); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

func managedArchiveFixture(t *testing.T, n *Native) {
	t.Helper()
	root := archiveRoot(n.Policy.Prefix)
	old := filepath.Join(root, "fdn-original")
	if err := os.MkdirAll(filepath.Join(old, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(old, filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	for _, name := range archiveBinaries {
		if err := writeFixtureExecutable(filepath.Join(old, "bin", name), fixtureExecutable("0.3.2", strings.Repeat("b", 40), name), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, "current", "bin", name), filepath.Join(n.Policy.BinaryDir, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func assertArchiveExecutables(t *testing.T, n *Native, version, commit string) {
	t.Helper()
	for _, name := range archiveBinaries {
		path := filepath.Join(n.Policy.BinaryDir, name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("actual managed executable %s stat failed: %v", name, err)
		}
		if info.Mode().Perm() != 0755 {
			t.Fatalf("actual managed executable %s mode = %#o, want 0755", name, info.Mode().Perm())
		}
		output, err := exec.Command(path, "--version").Output()
		if err != nil || !strings.Contains(string(output), `"version":"`+version+`"`) || !strings.Contains(string(output), `"commit":"`+commit+`"`) {
			t.Fatalf("actual managed wrapper %s: %s %v", name, output, err)
		}
		digest, err := fileHash(path)
		if err != nil || digest != domain.Hash(string(fixtureExecutable(version, commit, name))) {
			t.Fatal("actual managed executable bytes differ", name, err)
		}
	}
}

func TestManagedArchiveFixturePreservesExecutableModeAndOwnerOnlyRoot(t *testing.T) {
	n, _, _, _ := nativeFixtureForUser(t)
	managedArchiveFixture(t, n)

	for _, dir := range []string{filepath.Dir(n.Policy.Prefix), n.Policy.Prefix, n.Policy.BinaryDir} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0700 {
			t.Fatalf("fixture directory %s mode = %#o, want 0700", filepath.Base(dir), info.Mode().Perm())
		}
	}

	current, err := managedArchive(n.Policy.Prefix)
	if err != nil {
		t.Fatal(err)
	}
	var platform domain.SoftwarePlatform
	for _, name := range archiveBinaries {
		data := fixtureExecutable("0.3.2", strings.Repeat("b", 40), name)
		platform.Payloads = append(platform.Payloads, domain.SoftwarePayload{
			Path:   "bin/" + name,
			Mode:   0755,
			Size:   int64(len(data)),
			SHA256: domain.Hash(string(data)),
		})
	}
	if err := verifyArchivePayload(current, platform); err != nil {
		t.Fatalf("fixture baseline failed archive payload verification: %v", err)
	}
	if err := os.Chmod(filepath.Join(current, "bin", "agent-cli"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := verifyArchivePayload(current, platform); domain.AsFault(err).Code != domain.Conflict {
		t.Fatalf("mode-narrowed executable error = %v, want conflict", err)
	}
}

func TestManagedArchiveRefusesUnmanagedAndForeignLinks(t *testing.T) {
	for _, kind := range []string{"wrapper", "current", "foreign", "symlink-release"} {
		t.Run(kind, func(t *testing.T) {
			n, _, _, _ := nativeFixtureForUser(t)
			managedArchiveFixture(t, n)
			path := filepath.Join(n.Policy.BinaryDir, "agent-cli")
			if kind != "wrapper" {
				path = filepath.Join(archiveRoot(n.Policy.Prefix), "current")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if kind == "wrapper" || kind == "current" {
				if err := writeFixtureExecutable(path, []byte("unmanaged"), 0755); err != nil {
					t.Fatal(err)
				}
			} else {
				target := n.Policy.Prefix
				if kind == "symlink-release" {
					target = filepath.Join(archiveRoot(n.Policy.Prefix), "replaced")
					if err := os.Symlink(n.Policy.Prefix, target); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := managedArchive(n.Policy.Prefix); err == nil {
				t.Fatal("adopted unmanaged archive layout")
			}
		})
	}
}
