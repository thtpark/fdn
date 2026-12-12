package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/secure"
	"github.com/thtpark/fdn/internal/upgrade"
)

func mustWriteFileMode(t *testing.T, path string, data []byte, dirMode, fileMode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, fileMode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, fileMode); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupFoundationDefaultsDryRunKeepReleasesAndSafetyGuards(t *testing.T) {
	baseTmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(baseTmp, "home")
	t.Setenv("HOME", home)
	// Ensure executableArchivePrefix doesn't pick up an unrelated prefix; use isolated repo/.local/.foundation.
	repo := filepath.Join(baseTmp, "workspace", "fdn")
	prefix := filepath.Join(repo, ".local", ".foundation")
	configFile := filepath.Join(prefix, "config", "agent.json")
	stateDir := filepath.Join(prefix, "state")

	if env, code := invoke(t, "agent", []string{"--config", configFile, "config", "init", "--state", stateDir}, nil); code != 0 || !env.OK {
		t.Fatalf("config init failed: %+v (%d)", env.Error, code)
	}

	// 1. Setup lib/fdn releases: active 0.3.82, superseded 0.3.81 (newer) & 0.3.80 (older), staging .install.tmp
	libRoot := filepath.Join(prefix, "lib", "fdn")
	rel80 := filepath.Join(libRoot, "fdn-0.3.80-darwin-arm64")
	rel81 := filepath.Join(libRoot, "fdn-0.3.81-darwin-arm64")
	rel82 := filepath.Join(libRoot, "fdn-0.3.82-darwin-arm64")
	staging := filepath.Join(libRoot, ".install.12345")
	for _, r := range []string{rel80, rel81, rel82, staging} {
		mustWriteFileMode(t, filepath.Join(r, "bin", "agent-cli"), bytes.Repeat([]byte("B"), 4096), 0755, 0755)
	}
	now := time.Now()
	_ = os.Chtimes(rel80, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	_ = os.Chtimes(rel81, now.Add(-1*time.Hour), now.Add(-1*time.Hour))
	_ = os.Chtimes(rel82, now, now)
	if err := os.Symlink(rel82, filepath.Join(libRoot, "current")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(prefix, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(libRoot, "current", "bin", "agent-cli"), filepath.Join(prefix, "bin", "agent-cli")); err != nil {
		t.Fatal(err)
	}

	// Legacy pre-lib/fdn internal-release + prefix/current symlink
	legacyRel := filepath.Join(prefix, "releases", "internal-release_deadbeef")
	mustWriteFileMode(t, filepath.Join(legacyRel, "bin", "agent-cli"), []byte("old-internal"), 0755, 0755)
	if err := os.Symlink(legacyRel, filepath.Join(prefix, "current")); err != nil {
		t.Fatal(err)
	}

	// 2. Setup native updater policy + LaunchAgent auto-discovery + settled vs unsettled jobs
	updaterRoot := filepath.Join(baseTmp, "updater-founder")
	updaterState := filepath.Join(updaterRoot, "state")
	if err := secure.Dir(updaterRoot); err != nil {
		t.Fatal(err)
	}
	if err := secure.Dir(updaterState); err != nil {
		t.Fatal(err)
	}
	policyPath := filepath.Join(updaterRoot, "updater.json")
	pol := upgrade.Policy{
		Role:       "agent",
		Name:       "founder",
		InstanceID: "instance_test",
		TargetID:   "agent_founder",
		CAFile:     filepath.Join(updaterRoot, "ca.pem"),
		StateDir:   updaterState,
		Method:     "archive",
		Prefix:     prefix,
		BinaryDir:  filepath.Join(prefix, "bin"),
		User:       "founder",
		Home:       home,
		ConfigFile: configFile,
	}
	if err := config.Write(policyPath, pol); err != nil {
		t.Fatal(err)
	}
	mustWriteFileMode(t, filepath.Join(updaterRoot, "bootstrap-release_old1", "agent-service"), []byte("bootstrap"), 0700, 0700)

	plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>ProgramArguments</key><array>
<string>` + filepath.Join(prefix, "bin", "agent-service") + `</string>
<string>--config</string><string>` + configFile + `</string>
<string>software-worker</string>
<string>--updater-policy</string><string>` + policyPath + `</string>
</array></dict></plist>`
	mustWriteFileMode(t, filepath.Join(home, "Library", "LaunchAgents", "org.foundation.maintenance.founder.plist"), []byte(plist), 0700, 0600)

	// Settled verified job -> archives cleaned, receipts kept
	settledJob := filepath.Join(updaterState, "internal-r55.native.0")
	mustWriteFileMode(t, filepath.Join(settledJob, "job.json"), []byte(`{"state":"verified"}`), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(settledJob, "ack"), []byte("deadbeef"), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(settledJob, "before-upgrade.tar.age"), bytes.Repeat([]byte("A"), 8192), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(settledJob, "payload.tar.gz"), bytes.Repeat([]byte("P"), 2048), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(settledJob, "challenge.json"), []byte(`{"id":"r55"}`), 0700, 0600)

	// Settled failed-before-managed-activation job -> archive cleaned, recovery receipt kept
	failedSettledJob := filepath.Join(updaterState, "internal-gui0352.native.0")
	mustWriteFileMode(t, filepath.Join(failedSettledJob, "job.json"), []byte(`{"state":"failed-before-managed-activation"}`), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(failedSettledJob, "ack"), []byte("cafebabe"), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(failedSettledJob, "before-upgrade.tar.age"), bytes.Repeat([]byte("F"), 4096), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(failedSettledJob, "recovery-abort", "receipt.json"), []byte(`{"state":"completed"}`), 0700, 0600)

	// Unsettled installing job -> MUST be preserved
	activeJob := filepath.Join(updaterState, "internal-active.native.0")
	mustWriteFileMode(t, filepath.Join(activeJob, "job.json"), []byte(`{"state":"installing"}`), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(activeJob, "ack"), []byte("feedface"), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(activeJob, "before-upgrade.tar.age"), []byte("keep-active"), 0700, 0600)

	// Unacknowledged internal job -> MUST be preserved
	unackedJob := filepath.Join(updaterState, "internal-noack.native.0")
	mustWriteFileMode(t, filepath.Join(unackedJob, "job.json"), []byte(`{"state":"verified"}`), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(unackedJob, "before-upgrade.tar.age"), []byte("keep-unacked"), 0700, 0600)

	// Hardlinked archive -> MUST be preserved (Nlink != 1)
	hardlinkJob := filepath.Join(updaterState, "internal-hardlink.native.0")
	mustWriteFileMode(t, filepath.Join(hardlinkJob, "job.json"), []byte(`{"state":"verified"}`), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(hardlinkJob, "ack"), []byte("12345678"), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(hardlinkJob, "before-upgrade.tar.age"), []byte("keep-hardlink"), 0700, 0600)
	if err := os.Link(filepath.Join(hardlinkJob, "before-upgrade.tar.age"), filepath.Join(hardlinkJob, "alias")); err != nil {
		t.Fatal(err)
	}

	// 3. Setup rollout_backups: upgrade-records, maintenance, .local/deployments
	upgRec := filepath.Join(prefix, "upgrade-records", "0.3.43")
	mustWriteFileMode(t, filepath.Join(upgRec, "agent1-before-upgrade.offhost.tar.age"), bytes.Repeat([]byte("U"), 4096), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(upgRec, "fdn-0.3.43-source.bundle"), bytes.Repeat([]byte("S"), 2048), 0700, 0600)
	macho := append([]byte{0xcf, 0xfa, 0xed, 0xfe}, bytes.Repeat([]byte{0}, largeBinaryThreshold)...)
	mustWriteFileMode(t, filepath.Join(upgRec, "custom-founder-cli"), macho, 0700, 0700)
	mustWriteFileMode(t, filepath.Join(upgRec, "plan.json"), []byte(`{"version":2}`), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(upgRec, "plan.json.agekey"), []byte("AGE-SECRET-KEY-1TEST"), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(upgRec, "plan.json.lock"), nil, 0700, 0600)

	maintDir := filepath.Join(prefix, "maintenance", "upgrade-0.3.6")
	mustWriteFileMode(t, filepath.Join(maintDir, "mac-before.tar.gz.age"), bytes.Repeat([]byte("M"), 2048), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(maintDir, "recovery.agekey"), []byte("AGE-SECRET-KEY-1MAINT"), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(maintDir, "result.json"), []byte(`{"ok":true}`), 0700, 0600)

	deployDir := filepath.Join(repo, ".local", "deployments", "rollout-0.3.81")
	mustWriteFileMode(t, filepath.Join(deployDir, "founder-before-0381.tar.age"), bytes.Repeat([]byte("D"), 4096), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(deployDir, "darwin-arm64", "agent-cli"), []byte("bin"), 0700, 0755)
	mustWriteFileMode(t, filepath.Join(deployDir, "__pycache__", "rollout.cpython-312.pyc"), []byte("pyc"), 0755, 0644)
	mustWriteFileMode(t, filepath.Join(deployDir, "recovery.agekey"), []byte("AGE-SECRET-KEY-1DEPLOY"), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(deployDir, "known_hosts"), []byte("compute.1 ssh-ed25519 AAAA"), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(deployDir, "prior_modes.json"), []byte(`{"agent1":"ai"}`), 0700, 0600)

	// 4. Foundation.previous.app without Foundation.app -> must NOT be removed yet
	prevApp := filepath.Join(home, "Applications", "Foundation.previous.app")
	mustWriteFileMode(t, filepath.Join(prevApp, "Contents", "Info.plist"), []byte("0.4.30"), 0755, 0644)

	// 5. Lock occupied check: holding upgrade.lock blocks non-dry-run cleanup without deleting anything
	heldLock, err := secure.Acquire(filepath.Join(updaterState, "upgrade.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if env, code := invoke(t, "agent", []string{"--config", configFile, "cleanup"}, nil); code != 6 || env.OK {
		_ = heldLock.Close()
		t.Fatalf("expected occupied upgrade.lock to fail with Prerequisite (6), got code=%d env=%+v", code, env)
	}
	// Dry-run works even while lock is held and deletes nothing
	dryEnv, code := invoke(t, "agent", []string{"--config", configFile, "cleanup", "--dry-run", "--keep-releases", "1"}, nil)
	if err := heldLock.Close(); err != nil {
		t.Fatal(err)
	}
	if code != 0 || !dryEnv.OK {
		t.Fatalf("dry-run cleanup failed: %+v (%d)", dryEnv.Error, code)
	}
	var dryReport CleanupReport
	if err := json.Unmarshal(dryEnv.Data, &dryReport); err != nil {
		t.Fatal(err)
	}
	if !dryReport.DryRun || dryReport.RetainedReleases != 1 || dryReport.UpdaterPolicy != policyPath || dryReport.TotalItems == 0 {
		t.Fatalf("unexpected dry-run report: %+v", dryReport)
	}
	// Verify Foundation.previous.app was NOT counted while Foundation.app is absent
	for _, cat := range dryReport.Categories {
		if cat.Category == "previous_app" && cat.ItemsRemoved != 0 {
			t.Fatalf("Foundation.previous.app must not be removed while Foundation.app is missing: %+v", cat)
		}
	}
	// Confirm dry-run did not delete files
	if _, err := os.Stat(rel80); err != nil {
		t.Fatal("dry-run deleted superseded release", err)
	}
	if _, err := os.Stat(filepath.Join(settledJob, "before-upgrade.tar.age")); err != nil {
		t.Fatal("dry-run deleted updater backup", err)
	}

	// Now create active Foundation.app so Foundation.previous.app becomes eligible
	curApp := filepath.Join(home, "Applications", "Foundation.app")
	mustWriteFileMode(t, filepath.Join(curApp, "Contents", "Info.plist"), []byte("0.4.31"), 0755, 0644)

	// Run real cleanup keeping 1 superseded release (0.3.81)
	applyEnv, code := invoke(t, "agent", []string{"--config", configFile, "cleanup", "--keep-releases", "1"}, nil)
	if code != 0 || !applyEnv.OK {
		t.Fatalf("cleanup --keep-releases 1 failed: %+v (%d)", applyEnv.Error, code)
	}
	var applyReport CleanupReport
	if err := json.Unmarshal(applyEnv.Data, &applyReport); err != nil {
		t.Fatal(err)
	}
	if applyReport.DryRun || applyReport.RetainedReleases != 1 || applyReport.TotalBytesFreed <= 0 {
		t.Fatalf("unexpected apply report: %+v", applyReport)
	}

	// Verify removed paths
	for _, gone := range []string{
		rel80,
		legacyRel,
		filepath.Join(prefix, "current"),
		filepath.Join(updaterRoot, "bootstrap-release_old1"),
		filepath.Join(settledJob, "before-upgrade.tar.age"),
		filepath.Join(settledJob, "payload.tar.gz"),
		filepath.Join(failedSettledJob, "before-upgrade.tar.age"),
		filepath.Join(upgRec, "agent1-before-upgrade.offhost.tar.age"),
		filepath.Join(upgRec, "fdn-0.3.43-source.bundle"),
		filepath.Join(upgRec, "custom-founder-cli"),
		filepath.Join(maintDir, "mac-before.tar.gz.age"),
		filepath.Join(deployDir, "founder-before-0381.tar.age"),
		filepath.Join(deployDir, "darwin-arm64"),
		filepath.Join(deployDir, "__pycache__"),
		prevApp,
	} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed, got err=%v", gone, err)
		}
	}

	// Verify preserved paths
	for _, kept := range []string{
		rel82,
		rel81,
		staging,
		filepath.Join(settledJob, "job.json"),
		filepath.Join(settledJob, "ack"),
		filepath.Join(settledJob, "challenge.json"),
		filepath.Join(failedSettledJob, "job.json"),
		filepath.Join(failedSettledJob, "recovery-abort", "receipt.json"),
		filepath.Join(activeJob, "before-upgrade.tar.age"),
		filepath.Join(unackedJob, "before-upgrade.tar.age"),
		filepath.Join(hardlinkJob, "before-upgrade.tar.age"),
		filepath.Join(upgRec, "plan.json"),
		filepath.Join(upgRec, "plan.json.agekey"),
		filepath.Join(upgRec, "plan.json.lock"),
		filepath.Join(maintDir, "recovery.agekey"),
		filepath.Join(maintDir, "result.json"),
		filepath.Join(deployDir, "recovery.agekey"),
		filepath.Join(deployDir, "known_hosts"),
		filepath.Join(deployDir, "prior_modes.json"),
		curApp,
	} {
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("expected %s to be preserved, got err=%v", kept, err)
		}
	}

	// Second pass with default --keep-releases 0 removes rel81 while preserving active rel82
	if env, code := invoke(t, "agent", []string{"--config", configFile, "cleanup"}, nil); code != 0 || !env.OK {
		t.Fatalf("cleanup --keep-releases 0 failed: %+v (%d)", env.Error, code)
	}
	if _, err := os.Lstat(rel81); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed with --keep-releases 0", rel81)
	}
	if _, err := os.Lstat(rel82); err != nil {
		t.Fatalf("active release %s must remain intact: %v", rel82, err)
	}
}

func TestCleanupBrokenCurrentLinkSkipsReleaseDeletion(t *testing.T) {
	baseTmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(baseTmp, "home"))
	prefix := filepath.Join(baseTmp, ".foundation")
	configFile := filepath.Join(prefix, "config", "agent.json")
	if env, code := invoke(t, "agent", []string{"--config", configFile, "config", "init", "--state", filepath.Join(prefix, "state")}, nil); code != 0 || !env.OK {
		t.Fatalf("config init failed: %+v (%d)", env.Error, code)
	}
	rel := filepath.Join(prefix, "lib", "fdn", "fdn-0.3.82-darwin-arm64")
	mustWriteFileMode(t, filepath.Join(rel, "bin", "agent-cli"), []byte("bin"), 0755, 0755)
	// No lib/fdn/current symlink: release directory must NOT be deleted.
	if env, code := invoke(t, "agent", []string{"--config", configFile, "cleanup", "--prefix", prefix}, nil); code != 0 || !env.OK {
		t.Fatalf("cleanup failed: %+v (%d)", env.Error, code)
	}
	if _, err := os.Stat(rel); err != nil {
		t.Fatalf("release dir deleted despite missing current symlink: %v", err)
	}
}

func TestCleanupDevXcodeAndAllPreservesKeysGitWorktreesAndActiveSessions(t *testing.T) {
	baseTmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(baseTmp, "home")
	t.Setenv("HOME", home)
	t.Setenv("COPILOT_SESSION_ID", "session-active")

	wsRoot := filepath.Join(baseTmp, "foundation")
	repo := filepath.Join(wsRoot, "fdn")
	iosRepo := filepath.Join(wsRoot, "fdn-ui-ios")
	macRepo := filepath.Join(wsRoot, "fdn-ui-macos")
	extraWS := filepath.Join(baseTmp, "extra-ws")

	prefix := filepath.Join(repo, ".local", ".foundation")
	configFile := filepath.Join(prefix, "config", "agent.json")
	if env, code := invoke(t, "agent", []string{"--config", configFile, "config", "init", "--state", filepath.Join(prefix, "state")}, nil); code != 0 || !env.OK {
		t.Fatalf("config init failed: %+v (%d)", env.Error, code)
	}

	// 1. Stale .local Go caches adjacent to .local/.foundation
	mustWriteFileMode(t, filepath.Join(repo, ".local", "Library", "Caches", "go-build", "00", "obj"), bytes.Repeat([]byte("C"), 1024), 0755, 0644)
	mustWriteFileMode(t, filepath.Join(repo, ".local", "readonly-vnc-go-cache", "01", "obj"), bytes.Repeat([]byte("V"), 1024), 0755, 0644)

	// 2. Sibling UI repos & extra workspace .build + fdn-ui-ios/.local TestFlight artifacts and credentials
	mustWriteFileMode(t, filepath.Join(iosRepo, ".build", "arm64-apple-macosx", "debug.db"), []byte("swiftpm"), 0755, 0644)
	mustWriteFileMode(t, filepath.Join(macRepo, ".build", "arm64-apple-macosx", "release.db"), []byte("swiftpm"), 0755, 0644)
	mustWriteFileMode(t, filepath.Join(extraWS, ".build", "cache.bin"), []byte("extra"), 0755, 0644)

	iosLocal := filepath.Join(iosRepo, ".local")
	mustWriteFileMode(t, filepath.Join(iosLocal, "FdnFounderView-31.xcarchive", "Info.plist"), []byte("archive"), 0755, 0644)
	mustWriteFileMode(t, filepath.Join(iosLocal, "TestFlight13-iPhone.xcresult", "Data"), []byte("xcresult"), 0755, 0644)
	mustWriteFileMode(t, filepath.Join(iosLocal, "TestFlight13-shared-snapshots", "home.png"), []byte("png"), 0755, 0644)
	mustWriteFileMode(t, filepath.Join(iosLocal, "FdnFounderView.ipa"), []byte("ipa"), 0755, 0644)
	mustWriteFileMode(t, filepath.Join(iosLocal, "testflight9-archive.log"), []byte("log"), 0755, 0644)
	// Preserved iOS credentials/receipts
	mustWriteFileMode(t, filepath.Join(iosLocal, "AuthKey_Q4ZTUK7B62.p8"), []byte("PRIVATE-AUTH-KEY"), 0755, 0600)
	mustWriteFileMode(t, filepath.Join(iosLocal, "distribution.cer"), []byte("CERT"), 0755, 0644)
	mustWriteFileMode(t, filepath.Join(iosLocal, "CertificateSigningRequest.certSigningRequest"), []byte("CSR"), 0755, 0644)
	mustWriteFileMode(t, filepath.Join(iosLocal, "asc-issuer-id.txt"), []byte("issuer-uuid"), 0755, 0600)
	mustWriteFileMode(t, filepath.Join(iosLocal, "testflight31-delivery-uuid.txt"), []byte("delivery-uuid"), 0755, 0600)

	// 3. Copilot session-state: old session vs active session vs git worktree inside old session
	oldFiles := filepath.Join(home, ".copilot", "session-state", "session-old", "files")
	mustWriteFileMode(t, filepath.Join(oldFiles, "internal-0349-before.tar.age"), bytes.Repeat([]byte("T"), 4096), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(oldFiles, "ios-verified.xcresult", "Info.plist"), []byte("xc"), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(oldFiles, "upgrade-0.1.9", "agent-cli"), []byte("bin"), 0700, 0755)
	mustWriteFileMode(t, filepath.Join(oldFiles, "upgrade-0.1.9", "operator-key"), []byte("SSH-KEY"), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(oldFiles, "upgrade-0.1.9", "backup-identity"), []byte("AGE-KEY"), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(oldFiles, "plan.json.agekey"), []byte("AGE-PLAN-KEY"), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(oldFiles, "notes.md"), []byte("# Notes"), 0700, 0600)
	// Nested git worktree inside oldFiles must NOT be touched
	worktreeDir := filepath.Join(oldFiles, "worktree-source")
	mustWriteFileMode(t, filepath.Join(worktreeDir, ".git"), []byte("gitdir: /somewhere"), 0700, 0600)
	mustWriteFileMode(t, filepath.Join(worktreeDir, "artifact.tar.gz"), []byte("in-git-worktree"), 0700, 0600)

	// Active session must NOT be touched
	activeFiles := filepath.Join(home, ".copilot", "session-state", "session-active", "files")
	mustWriteFileMode(t, filepath.Join(activeFiles, "in-progress.tar.age"), []byte("active-session-tar"), 0700, 0600)

	// 4. Global Xcode Archives & DerivedData
	xcodeArchives := filepath.Join(home, "Library", "Developer", "Xcode", "Archives")
	xcodeDerived := filepath.Join(home, "Library", "Developer", "Xcode", "DerivedData")
	mustWriteFileMode(t, filepath.Join(xcodeArchives, "2026-12-01", "App.xcarchive", "Info.plist"), []byte("arch"), 0755, 0644)
	mustWriteFileMode(t, filepath.Join(xcodeDerived, "Foundation-abc123", "Build", "Intermediates.noindex", "obj.o"), []byte("obj"), 0755, 0644)

	// Default cleanup (no --dev/--xcode/--all) must leave dev & Xcode artifacts untouched
	if env, code := invoke(t, "agent", []string{"--config", configFile, "cleanup"}, nil); code != 0 || !env.OK {
		t.Fatalf("default cleanup failed: %+v (%d)", env.Error, code)
	}
	if _, err := os.Stat(filepath.Join(iosRepo, ".build")); err != nil {
		t.Fatal("default cleanup removed .build without --dev")
	}
	if _, err := os.Stat(filepath.Join(xcodeArchives, "2026-12-01")); err != nil {
		t.Fatal("default cleanup removed Xcode Archives without --xcode")
	}

	// Run cleanup --all --workspace extraWS
	allEnv, code := invoke(t, "agent", []string{"--config", configFile, "cleanup", "--all", "--workspace", extraWS}, nil)
	if code != 0 || !allEnv.OK {
		t.Fatalf("cleanup --all failed: %+v (%d)", allEnv.Error, code)
	}
	var report CleanupReport
	if err := json.Unmarshal(allEnv.Data, &report); err != nil {
		t.Fatal(err)
	}
	if report.TotalItems == 0 || report.TotalBytesFreed == 0 {
		t.Fatalf("expected items removed by --all: %+v", report)
	}

	// Verify removed dev & Xcode items
	for _, gone := range []string{
		filepath.Join(repo, ".local", "Library", "Caches"),
		filepath.Join(repo, ".local", "readonly-vnc-go-cache"),
		filepath.Join(iosRepo, ".build"),
		filepath.Join(macRepo, ".build"),
		filepath.Join(extraWS, ".build"),
		filepath.Join(iosLocal, "FdnFounderView-31.xcarchive"),
		filepath.Join(iosLocal, "TestFlight13-iPhone.xcresult"),
		filepath.Join(iosLocal, "TestFlight13-shared-snapshots"),
		filepath.Join(iosLocal, "FdnFounderView.ipa"),
		filepath.Join(iosLocal, "testflight9-archive.log"),
		filepath.Join(oldFiles, "internal-0349-before.tar.age"),
		filepath.Join(oldFiles, "ios-verified.xcresult"),
		filepath.Join(oldFiles, "upgrade-0.1.9", "agent-cli"),
		filepath.Join(xcodeArchives, "2026-12-01"),
		filepath.Join(xcodeDerived, "Foundation-abc123"),
	} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed by --all, got err=%v", gone, err)
		}
	}

	// Verify preserved runtime, credentials, active session, git worktree, and Xcode root dirs
	for _, kept := range []string{
		configFile,
		filepath.Join(prefix, "state", "local.sqlite"),
		filepath.Join(iosLocal, "AuthKey_Q4ZTUK7B62.p8"),
		filepath.Join(iosLocal, "distribution.cer"),
		filepath.Join(iosLocal, "CertificateSigningRequest.certSigningRequest"),
		filepath.Join(iosLocal, "asc-issuer-id.txt"),
		filepath.Join(iosLocal, "testflight31-delivery-uuid.txt"),
		filepath.Join(oldFiles, "upgrade-0.1.9", "operator-key"),
		filepath.Join(oldFiles, "upgrade-0.1.9", "backup-identity"),
		filepath.Join(oldFiles, "plan.json.agekey"),
		filepath.Join(oldFiles, "notes.md"),
		filepath.Join(worktreeDir, "artifact.tar.gz"),
		filepath.Join(activeFiles, "in-progress.tar.age"),
		xcodeArchives,
		xcodeDerived,
	} {
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("expected %s to be preserved, got err=%v", kept, err)
		}
	}
}

func TestCleanupRejectsInvalidOptions(t *testing.T) {
	baseTmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(baseTmp, "home"))
	configFile := filepath.Join(baseTmp, "config", "agent.json")
	if env, code := invoke(t, "agent", []string{"--config", configFile, "config", "init", "--state", filepath.Join(baseTmp, "state")}, nil); code != 0 || !env.OK {
		t.Fatalf("config init failed: %+v (%d)", env.Error, code)
	}
	wsDir := filepath.Join(baseTmp, "ws")
	if err := os.MkdirAll(wsDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, badArgs := range [][]string{
		{"cleanup", "--keep-releases", "-1"},
		{"cleanup", "--keep-releases", "65"},
		{"cleanup", "--prefix", "relative/prefix"},
		{"cleanup", "--workspace", wsDir}, // requires --dev or --all
		{"cleanup", "--dev", "--workspace", "relative/ws"},
		{"cleanup", "--unknown-flag"},
	} {
		if env, code := invoke(t, "agent", append([]string{"--config", configFile}, badArgs...), nil); code == 0 || env.OK {
			t.Fatalf("expected %v to fail, got ok env=%+v", badArgs, env)
		}
	}
}
