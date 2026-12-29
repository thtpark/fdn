package upgrade

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func TestCapacityRefusalClassifier(t *testing.T) {
	for _, label := range []string{"backup", "package manager", "staging", "installation", "identity", "temporary", "application"} {
		msg := (&spaceShortfall{volume: label, available: 9 * spaceMiB, needed: 11 * spaceMiB}).Error()
		if !IsCapacityRefusal(msg) {
			t.Fatal(label)
		}
		for _, bad := range []string{msg + " ", msg[:len(msg)-1], strings.Replace(msg, label, "custom", 1),
			strings.Replace(msg, "9 MiB", "09 MiB", 1), strings.Replace(msg, "11 MiB", "9 MiB", 1),
			strings.Replace(msg, "9 MiB", "-1 MiB", 1), strings.Replace(msg, "11 MiB", "9999999999999999 MiB", 1)} {
			if IsCapacityRefusal(bad) {
				t.Fatal("accepted a different failure", bad)
			}
		}
	}
}

func TestSpaceRefusalBeforeShutdown(t *testing.T) {
	for _, stage := range []string{"staging", "backup"} {
		t.Run(stage, func(t *testing.T) {
			n, rec, signer, key := nativeFixture(t)
			permit := preparePermit(t, n, rec, signer, key)
			dir := filepath.Join(n.Policy.StateDir, permit.Proposal.Challenge.ID)
			n.freeBytes = func(path string) (int64, error) {
				_, err := os.Stat(filepath.Join(dir, "bundle"))
				if path == dir && (stage == "staging" || err == nil) {
					return 17 * spaceMiB, nil
				}
				return 100 << 30, nil
			}
			n.Lease = func(context.Context, domain.UpgradeLeaseRequest) (domain.UpgradeLease, error) {
				t.Fatal("requested lease despite insufficient space")
				return domain.UpgradeLease{}, nil
			}
			source := domain.Message{ID: "message_upgrade", RecipientID: n.Policy.TargetID, Revision: 1,
				Request: &domain.MessageActionState{State: "queued", Action: domain.MessageAction{Kind: "upgrade", Upgrade: &permit}}}
			var reason string
			n.Mailbox = func(_ context.Context, cmd domain.MessageWorkerCommand) (domain.MessageWorkerReply, error) {
				if cmd.Report == nil {
					return domain.MessageWorkerReply{Messages: []domain.Message{source}}, nil
				}
				source.Request.State = cmd.Report.State
				source.Revision++
				reason = cmd.Report.Reason
				updated := source
				return domain.MessageWorkerReply{Message: &updated}, nil
			}
			done, err := n.MessageStep(context.Background())
			var short *spaceShortfall
			if !done || !errors.As(err, &short) || short.volume != stage || domain.AsFault(err).Code != domain.Prerequisite || source.Request.State != "failed" ||
				!strings.Contains(reason, "17 MiB available") || !strings.Contains(reason, "before service shutdown") || strings.Contains(reason, dir) {
				t.Fatal("wrong failure or exposed private path", done, err, reason)
			}
			for _, call := range rec.calls {
				if call.Path == "/usr/bin/tar" || call.Path == "/bin/sh" || slices.Contains(call.Args, "stop") || slices.Contains(call.Args, "bootout") {
					t.Fatal("unexpected effect", call.Path)
				}
			}
			for _, name := range []string{"job.json", coldBackupArchive, "backup-command"} {
				requireBackupEntry(t, dir, name, false)
			}
			requireBackupEntry(t, dir, "release.zip", stage != "staging")
		})
	}
}

func TestPairedSpaceRefusalBeforeShutdown(t *testing.T) {
	f := newBackupRetentionFixture(t, false)
	n := f.bridge.Native
	n.freeBytes = func(string) (int64, error) { return 12 * spaceMiB, nil }
	var shortage *spaceShortfall
	if _, err := f.handle("prepare"); !errors.As(err, &shortage) || shortage.volume != "staging" {
		t.Fatal(err)
	}
	requireBackupEntry(t, f.failedDir, coldBackupArchive, true)
	requireBackupEntry(t, filepath.Join(n.Policy.StateDir, "internal-"+f.current.Proposal.Challenge.ID), "job.json", false)
}

func TestBackupCoverageFiltersExactCachesOnly(t *testing.T) {
	n, _, _, _ := nativeFixture(t)
	workspace := filepath.Join(filepath.Dir(n.Policy.ConfigFile), "workspaces")
	put := func(rel string) string {
		path := filepath.Join(workspace, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	keep := []string{
		put("app/.build/source.swift"), put("app/.build/checkouts/project/.git/config"),
		put("app/node_modules/edited-source"), put("app/.git/objects/obj"),
		put("app/.build/go-cache-copy/file"), put("app/other/.build/go-cache/.git/index"),
		put("app/[test]/.build/go-cache/file"), put("app/.next/cache/pinned/data"),
	}
	drop := []string{put("app/.build/go-cache/tmp"), put("app/node_modules/.vite/tmp")}
	link := filepath.Join(workspace, "link", ".build", "go-cache")
	if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(workspace, link); err != nil {
		t.Fatal(err)
	}
	keep = append(keep, link)
	n.Policy.BackupPaths = append(n.Policy.BackupPaths, workspace, filepath.Dir(keep[7]))
	plan, err := n.planColdBackup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.excluded) != len(drop) {
		t.Fatal(plan.excluded)
	}
	args, err := n.backupArgs(plan.roots, plan)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the host tar's absolute-path matching, including near-misses.
	data, err := exec.Command("/usr/bin/tar", args...).Output()
	if err != nil {
		t.Fatal(err)
	}
	z, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	archive := tar.NewReader(z)
	names := map[string]bool{}
	for {
		h, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names["/"+strings.TrimPrefix(h.Name, "/")] = true
	}
	for _, path := range append(keep, n.Policy.ConfigFile, n.Policy.CAFile, n.Policy.IdentityConfig, n.Policy.ServiceOptions) {
		if !names[path] {
			t.Errorf("missing required entry %q", path)
		}
	}
	for _, path := range drop {
		if names[path] {
			t.Errorf("retained cache file %q", path)
		}
	}
	if _, err := n.backupArgs(plan.roots[1:], plan); domain.AsFault(err).Code != domain.Conflict {
		t.Fatal("roots changed", err)
	}
	vanished := filepath.Dir(drop[1])
	if err := os.Remove(drop[1]); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(vanished); err != nil {
		t.Fatal(err)
	}
	args, err = n.backupArgs(plan.roots, plan)
	if err != nil || slices.Contains(args, "--exclude="+vanished) {
		t.Fatal("retained vanished exclusion", err)
	}
	put("app/.build/go-cache/.git/HEAD")
	if _, err := n.backupArgs(plan.roots, plan); domain.AsFault(err).Code != domain.Conflict {
		t.Fatal("cache turned into a repo", err)
	}
}

func TestBoundedBackupCompressionEstimate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	const size = 128 * spaceMiB
	if err = file.Truncate(size); err != nil {
		t.Fatal(err)
	}
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	var survey backupSurvey
	if err := survey.add(nil, path, info); err != nil {
		t.Fatal(err)
	}
	small, err := survey.estimate(context.Background())
	if err != nil || small >= size || small < 64*spaceMiB {
		t.Fatal("compressible archive", small, err)
	}
	for _, s := range survey.samples {
		buf := make([]byte, sampleBytes)
		rand.Read(buf)
		if _, err := file.WriteAt(buf, s.offset-sampleBytes/2); err != nil {
			t.Fatal(err)
		}
	}
	updated, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	for i := range survey.samples {
		survey.samples[i].info = updated
	}
	large, err := survey.estimate(context.Background())
	if err != nil || large < size+64*spaceMiB {
		t.Fatal("incompressible archive", large, err)
	}
	if err := file.Truncate(0); err != nil {
		t.Fatal(err)
	}
	if changed, err := survey.estimate(context.Background()); err != nil || changed != large {
		t.Fatal("stale samples", changed, err)
	}
	for i := 0; i < 512; i++ {
		if err := survey.add(nil, path, info); err != nil {
			t.Fatal(err)
		}
	}
	if len(survey.samples) > maxSamples {
		t.Fatal(len(survey.samples))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := survey.estimate(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestReserveWriterStopsBeforeUsingReceiptSpace(t *testing.T) {
	available := reportReserve + 64
	var out bytes.Buffer
	w := backupSpaceWriter{dst: &out, free: func(string) (int64, error) { return available, nil }}
	if _, err := w.Write(make([]byte, 64)); err != nil {
		t.Fatal(err)
	}
	available -= 64
	if _, err := w.Write([]byte{1}); !errors.Is(err, syscall.ENOSPC) || out.Len() != 64 {
		t.Fatal(out.Len(), err)
	}
}

func TestFinalSpaceCheckRequiresCurrentLease(t *testing.T) {
	for _, mode := range []string{"shortage", "lease expired", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			n, rec, signer, key := nativeFixture(t)
			permit := preparePermit(t, n, rec, signer, key)
			dir := filepath.Join(n.Policy.StateDir, permit.Proposal.Challenge.ID)
			lease := n.Lease
			issued := false
			n.Lease = func(ctx context.Context, req domain.UpgradeLeaseRequest) (domain.UpgradeLease, error) {
				grant, err := lease(ctx, req)
				issued = true
				return grant, err
			}
			n.freeBytes = func(path string) (int64, error) {
				if issued && path == dir {
					switch mode {
					case "shortage":
						return operatingReserve, nil
					case "lease expired":
						late := n.Now().Add(31 * time.Second)
						n.Now = func() time.Time { return late }
					case "cancelled":
						cancel()
					}
				}
				return 100 << 30, nil
			}
			_, err := n.Handle(ctx, domain.UpgradeNativeRequest{Action: "prepare", ID: permit.Proposal.Challenge.ID, Permit: &permit})
			if !issued {
				t.Fatal("lease request missing", err)
			}
			var shortage *spaceShortfall
			switch mode {
			case "shortage":
				if !errors.As(err, &shortage) || shortage.volume != "backup" {
					t.Fatal("space not rechecked after lease", err)
				}
			case "lease expired":
				if domain.AsFault(err).Code != domain.Denied {
					t.Fatal("stale lease allowed", err)
				}
			case "cancelled":
				if !errors.Is(err, context.Canceled) {
					t.Fatal("ignored cancellation", err)
				}
			}
			requireBackupEntry(t, dir, "job.json", false)
			for _, call := range rec.calls {
				if slices.Contains(call.Args, "bootout") || slices.Contains(call.Args, "stop") {
					t.Fatal("stopped services after losing space")
				}
			}
		})
	}
}

func TestSurveyHardLinksAndChangedSamples(t *testing.T) {
	root := t.TempDir()
	one, two := filepath.Join(root, "one"), filepath.Join(root, "two")
	if err := os.WriteFile(one, make([]byte, 4<<20), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(one, two); err != nil {
		t.Fatal(err)
	}
	var survey backupSurvey
	for _, name := range []string{one, two} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := survey.add(nil, name, info); err != nil {
			t.Fatal(err)
		}
	}
	if survey.logical != 4<<20 || survey.headers < 2048 || len(survey.samples) != 1 {
		t.Fatal(survey.logical, survey.headers, len(survey.samples))
	}
	if err := os.Remove(one); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(two, one); err != nil {
		t.Fatal(err)
	}
	if got := survey.samples[0].percent(make([]byte, sampleBytes), gzip.NewWriter(io.Discard)); got != 100 {
		t.Fatal("followed a replaced sample link", got)
	}
}

func TestPairedBackupSpaceCheckedAfterStaging(t *testing.T) {
	f := newBackupRetentionFixture(t, false)
	n := f.bridge.Native
	dir := filepath.Join(n.Policy.StateDir, "internal-"+f.current.Proposal.Challenge.ID)
	n.freeBytes = func(path string) (int64, error) {
		if _, err := os.Stat(filepath.Join(dir, "payload.tar.gz")); err == nil && path == dir {
			return 1, nil
		}
		return 100 << 30, nil
	}
	var shortage *spaceShortfall
	if _, err := f.handle("prepare"); !errors.As(err, &shortage) || shortage.volume != "backup" {
		t.Fatal(err)
	}
	requireBackupEntry(t, f.failedDir, coldBackupArchive, true)
	requireBackupEntry(t, dir, "job.json", false)
}

func TestPairedArchiveChecksInstallVolumeBeforeExtraction(t *testing.T) {
	f := newBackupRetentionFixture(t, false)
	n := f.bridge.Native
	n.freeBytes = func(path string) (int64, error) {
		if path == archiveRoot(n.Policy.Prefix) {
			return 1, nil
		}
		return 100 << 30, nil
	}
	f.bridge.Trust.Extract = func([]byte, string, []domain.SoftwarePayload) error {
		t.Fatal("extracted paired archive to a full mount")
		return nil
	}
	var shortage *spaceShortfall
	if _, err := f.handle("prepare"); !errors.As(err, &shortage) || shortage.volume != "archive staging" {
		t.Fatal(err)
	}
	requireBackupEntry(t, f.failedDir, coldBackupArchive, true)
}

func TestBusyDuringBackupSurveyPreventsAdmission(t *testing.T) {
	n, rec, signer, key := nativeFixture(t)
	permit := preparePermit(t, n, rec, signer, key)
	dir := filepath.Join(n.Policy.StateDir, permit.Proposal.Challenge.ID)
	n.freeBytes = func(path string) (int64, error) {
		if _, err := os.Stat(filepath.Join(dir, "bundle")); err == nil && path == dir {
			rec.busy = true
		}
		return 100 << 30, nil
	}
	n.Lease = func(context.Context, domain.UpgradeLeaseRequest) (domain.UpgradeLease, error) {
		t.Fatal("requested admission while work was pending")
		return domain.UpgradeLease{}, nil
	}
	_, err := n.Handle(context.Background(), domain.UpgradeNativeRequest{Action: "prepare", ID: permit.Proposal.Challenge.ID, Permit: &permit})
	if !rec.busy || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatal("missed work that appeared during the scan", err)
	}
	requireBackupEntry(t, dir, "job.json", false)
}
