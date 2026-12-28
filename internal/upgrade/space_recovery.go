package upgrade

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/secure"
)

// A failed stream copy may cause tar to exit with SIGPIPE. os/exec then
// returns the exit status in preference to the original writer error.
type tarOutputObserver struct {
	io.Writer
	failure error
}

func (w *tarOutputObserver) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if errors.Is(err, syscall.ENOSPC) {
		w.failure = err
	}
	return n, err
}

// Only live failure paths can produce this proof. A stale interrupted
// journal, or ENOSPC while saving unrelated metadata, is insufficient.
type backupSpaceFailure struct {
	error
	directory string
	header    os.FileInfo
	command   backupCommandEvidence
}

func (e *backupSpaceFailure) Unwrap() error { return e.error }

// age writes the header before the tar runner exists. This is the only
// case where no started command or process join is expected.
func backupHeaderFailure(directory string, file *os.File, cause error) error {
	info, statErr := file.Stat()
	closeErr := file.Close()
	if !errors.Is(cause, syscall.ENOSPC) || statErr != nil || closeErr != nil {
		return errors.Join(cause, statErr, closeErr)
	}
	result := backupStreamResult{State: "failed", Error: cause.Error()}
	err := errors.Join(cause, config.Write(filepath.Join(directory, "backup-result.json"), result))
	return &backupSpaceFailure{error: err, directory: directory, header: info}
}

func backupFailure(directory string, run *backupEvidenceRunner, cause, closeErr error) error {
	err := backupEvidenceError(cause)
	if run == nil || run.command.Path != "/usr/bin/tar" || run.command.PID <= 1 || !run.command.ProcessJoined {
		return err
	}
	// age buffers the final block and some filesystems defer errors until
	// sync. An unrelated failed tar plus a failed close is ambiguous.
	if errors.Is(run.runErr, syscall.ENOSPC) || (run.runErr == nil && errors.Is(closeErr, syscall.ENOSPC)) {
		return &backupSpaceFailure{error: err, directory: directory, command: run.command}
	}
	return err
}

// Called only after both services stopped and the backup's work lock
// closed, with the native upgrade lock still held. Preserve the original
// failure for MessageStep, which alone persists and delivers its report.
func (n *Native) recoverBackupSpace(ctx context.Context, directory string, job nativeJob, cause error) error {
	failure, ok := cause.(*backupSpaceFailure)
	if !ok || failure.directory != directory || n.Policy.Role != "agent" || ctx.Err() != nil {
		return cause
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if err := n.checkInterruptedBackup(directory, job, failure); err != nil {
		return errors.Join(cause, err)
	}
	return errors.Join(cause, n.restoreReportingIdentity(ctx, job))
}

func (n *Native) checkInterruptedBackup(directory string, job nativeJob, failure *backupSpaceFailure) error {
	p := n.Policy
	c := job.Permit.Proposal.Challenge
	if job.State != "stopping" || job.Backup != "" || !domain.ValidHash(job.Fence) ||
		!domain.ValidOperation(c.ID) || directory != filepath.Join(p.StateDir, c.ID) ||
		c.TargetID != p.TargetID || c.InstanceID != p.InstanceID || c.Role != p.Role || c.PolicySHA256 != n.policyHash() ||
		job.Permit.Proposal.Release.Platform != runtime.GOOS+"-"+runtime.GOARCH {
		return domain.Fail(domain.Conflict, "interrupted backup does not match the paused native worker")
	}
	if err := protected(directory, uint32(os.Geteuid())); err != nil {
		return err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	var retained nativeJob
	var challenge domain.UpgradeChallenge
	if !decodeBackupMetadata(root, "job.json", &retained) || retained != job ||
		!decodeBackupMetadata(root, "challenge.json", &challenge) || challenge != c {
		return domain.Fail(domain.Conflict, "native journal changed after backup interruption")
	}
	ca, err := secure.ReadPublic(p.CAFile, domain.MaxBody)
	if err != nil {
		return err
	}
	if err := verifyPermit(job.Permit, ca, n.Now(), true); err != nil {
		return err
	}
	var stream backupStreamResult
	if raw, err := readBackupMetadata(root, "backup-result.json"); err == nil {
		if config.Decode(raw, &stream) != nil || stream.State != "failed" || stream.Error == "" {
			return domain.Fail(domain.Conflict, "native backup failure evidence changed")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if failure.header != nil {
		info, err := root.Lstat(coldBackupArchive)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Nlink != 1 || !os.SameFile(info, failure.header) || !info.Mode().IsRegular() ||
			info.Mode().Perm()&0077 != 0 || info.Size() != failure.header.Size() ||
			!info.ModTime().Equal(failure.header.ModTime()) || secure.CheckOwner(info) != nil {
			return domain.Fail(domain.Conflict, "interrupted archive header changed")
		}
		if _, err := root.Lstat("backup-command"); !os.IsNotExist(err) {
			return domain.Fail(domain.Conflict, "unexpected command evidence before archive header completion")
		}
		return nil
	}
	archive, _, err := openBackupArchive(root)
	if err != nil {
		return err
	}
	if err := archive.Close(); err != nil {
		return err
	}
	evidence, err := openBackupJob(root, "backup-command")
	if err != nil {
		return err
	}
	defer evidence.Close()
	var started, result backupCommandEvidence
	cmd := failure.command
	want := backupCommandEvidence{Path: cmd.Path, Args: cmd.Args, PID: cmd.PID, StartedAt: cmd.StartedAt}
	if !decodeBackupMetadata(evidence, "started.json", &started) || !reflect.DeepEqual(started, want) {
		return domain.Fail(domain.Conflict, "native backup process evidence changed")
	}
	if raw, err := readBackupMetadata(evidence, "result.json"); err == nil {
		if config.Decode(raw, &result) != nil || !reflect.DeepEqual(result, cmd) {
			return domain.Fail(domain.Conflict, "native backup process join evidence changed")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (n *Native) restoreReportingIdentity(ctx context.Context, job nativeJob) (err error) {
	state, err := n.applicationState()
	if err != nil {
		return err
	}
	daemon, err := n.applicationLock(filepath.Join(state, "daemon.lock"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, daemon.Close()) }()
	work, err := n.applicationLock(filepath.Join(state, "work.lock"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, work.Close()) }()

	p, c := n.Policy, job.Permit.Proposal.Challenge
	generation, err := n.restartGeneration()
	if err != nil {
		return err
	}
	if generation != c.Generation {
		return domain.Fail(domain.Conflict, "native worker identity changed during backup")
	}
	for _, name := range []string{"agent-cli", "agent-service", "agent-identity"} {
		var observed struct{ Version, Commit string }
		if err := n.jsonCommand(ctx, filepath.Join(p.BinaryDir, name), []string{"--version"}, true, &observed); err != nil {
			return err
		}
		if observed.Version != c.CurrentVersion || observed.Commit != c.CurrentCommit {
			return domain.Fail(domain.Conflict, "native worker source changed during backup")
		}
	}
	fence, clear, err := n.idleState(ctx)
	if err != nil {
		return err
	}
	if !clear || fence != job.Fence {
		return domain.Fail(domain.Prerequisite, "native worker session fence is active or changed during backup")
	}
	if err := n.checkReportingServices(ctx, false); err != nil {
		return err
	}
	// Do not use services("start"): it would start the runner too.
	if runtime.GOOS == "linux" {
		err = n.command(ctx, "/usr/bin/systemctl", []string{"--user", "--job-mode=fail", "start", "fdn-identity-" + p.Name + ".service"}, true, nil)
	} else {
		uid, _, accountErr := p.account()
		if accountErr != nil {
			return accountErr
		}
		plist := filepath.Join(p.Home, "Library", "LaunchAgents", "org.foundation.identity."+p.Name+".plist")
		err = n.command(ctx, "/bin/launchctl", []string{"bootstrap", "gui/" + strconv.Itoa(uid), plist}, true, nil)
	}
	if err != nil {
		return err
	}
	if err := n.readyAfterIdentity(ctx, generation); err != nil {
		return err
	}
	return n.checkReportingServices(ctx, true)
}

func (n *Native) checkReportingServices(ctx context.Context, identityRunning bool) error {
	var status struct {
		OS, Name         string
		Identity, Worker struct{ Running *bool }
	}
	p := n.Policy
	if err := n.jsonCommand(ctx, filepath.Join(p.BinaryDir, "agent-identity"),
		[]string{"service", "status", "--input", p.ServiceOptions}, true, &status); err != nil {
		return err
	}
	if status.OS != runtime.GOOS || status.Name != p.Name || status.Worker.Running == nil || *status.Worker.Running ||
		status.Identity.Running == nil || *status.Identity.Running != identityRunning {
		return domain.Fail(domain.Conflict, "cannot confirm the stopped runner and expected identity service after backup interruption")
	}
	return nil
}
