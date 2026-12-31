package foundation

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/database"
	"github.com/thtpark/fdn/internal/domain"
)

func automaticRequest(t *testing.T, f *securityFixture) domain.UpgradeRolloutRequest {
	t.Helper()
	r := followRequest(t, f)
	r.OperationID = r.ID + ".automatic"
	for _, platform := range []string{"linux-arm64", "darwin-arm64"} {
		p := r.Proposals[0]
		p.Release.BundleURL = strings.ReplaceAll(p.Release.BundleURL, p.Release.Platform, platform)
		p.Release.Platform = platform
		r.Proposals = append(r.Proposals, p)
	}
	return r
}

func activateAutomatic(t *testing.T, f *securityFixture, req domain.UpgradeRolloutRequest) {
	t.Helper()
	ctx := context.Background()
	v, err := f.s.StartUpgradeRollout(ctx, f.founder.AgentID, req, rolloutSign)
	if err != nil || len(v.Steps) != 1 || v.Steps[0].Proposal != req.Proposals[0] {
		t.Fatal("server alone", err, len(v.Steps))
	}
	server := followInstall(t, f, v, 0)
	maintenanceReport(t, f, server, verifiedMaintenanceReport(server))
	version, commit := domain.Version, domain.Commit
	t.Cleanup(func() { domain.Version, domain.Commit = version, commit })
	domain.Version, domain.Commit = req.Proposals[0].Release.Version, req.Proposals[0].Release.Commit
	if offer, err := loadAutomatic(ctx, f.s.db); err != nil || offer != nil {
		t.Fatal("published before proof", err)
	}
	if _, err = f.s.ReportSystemUpgradePreflight(ctx, closeoutReply(t, f, server)); err != nil {
		t.Fatal(err)
	}
	if v := rolloutStatus(t, f, req.ID); v.State != "completed" {
		t.Fatal(v.State, v.Reason)
	}
}

func automaticClaimFor(f *securityFixture, a domain.AgentIdentity, p domain.UpgradeProposal) domain.UpgradeAuthorizationRequest {
	c := p.Challenge
	c.ID, c.Nonce, c.TargetID, c.Generation, c.Role, c.ExpiresAt = domain.NewID("upgrade")+".0", domain.NewToken(), a.AgentID, a.Generation, "agent", f.now.Unix()+900
	return domain.UpgradeAuthorizationRequest{Command: domain.Command{OperationID: c.ID + ".claim"}, Proposal: domain.UpgradeProposal{Challenge: c, Release: p.Release}}
}

func TestAutomaticServerAndSeparateWorker(t *testing.T) {
	ctx := context.Background()
	f := newSecurityFixture(t)
	one, _, _ := f.register(t, "Alpha", 4101)
	two, _, _ := f.register(t, "Beta", 4102)
	req := automaticRequest(t, f)
	activateAutomatic(t, f, req)
	// The server's short start window cannot strand a late worker.
	f.now = f.now.Add(48 * time.Hour)
	p := req.Proposals[2]
	if got, err := f.s.CurrentWorkerUpgrade(ctx, one.AgentID, p.Release.Platform); err != nil || got != p.Release {
		t.Fatal(got, err)
	}
	claim := automaticClaimFor(f, one, p)
	permit, err := f.s.ClaimWorkerUpgrade(ctx, one.AgentID, claim, rolloutSign)
	if err != nil || permit.Proposal.BackupRecipient != p.BackupRecipient {
		t.Fatal(err)
	}
	if replay, err := f.s.ClaimWorkerUpgrade(ctx, one.AgentID, claim, nil); err != nil || replay != permit {
		t.Fatal("replay", err)
	}
	requireCloseoutMode(t, f, one.AgentID, "manual")
	requireCloseoutMode(t, f, two.AgentID, "ai")
	if inbox, err := f.s.NativeMessageRequests(ctx, two.AgentID); err != nil || len(inbox) != 0 {
		t.Fatal("unsolicited fanout", err)
	}
	id := strings.TrimSuffix(claim.Proposal.Challenge.ID, ".0")
	msg := followInstall(t, f, rolloutStatus(t, f, id), 0)
	maintenanceReport(t, f, msg, verifiedMaintenanceReport(msg))
	requireCloseoutMode(t, f, one.AgentID, "manual")
	if _, err = f.s.ReportUpgradePreflight(ctx, one.AgentID, closeoutReply(t, f, msg)); err != nil {
		t.Fatal(err)
	}
	requireCloseoutMode(t, f, one.AgentID, "ai")
	rows, err := f.s.UpgradeFleet(ctx, f.founder.AgentID)
	if err != nil || len(rows) != 2 {
		t.Fatal(err, rows)
	}
	for _, r := range rows {
		if r.ContextKey == one.AgentID && r.State != "verified" || r.ContextKey == two.AgentID && r.State != "waiting" {
			t.Fatal(r)
		}
	}
	if _, err = f.s.ClaimWorkerUpgrade(ctx, one.AgentID, automaticClaimFor(f, one, p), rolloutSign); err == nil {
		t.Fatal("second admission")
	}
	if _, err = f.s.UpgradeFleet(ctx, one.AgentID); err == nil {
		t.Fatal("worker read fleet")
	}
	if _, err = f.s.UpgradeServer(ctx, one.AgentID); err == nil {
		t.Fatal("worker read Founder context")
	}
	if server, err := f.s.UpgradeServer(ctx, f.founder.AgentID); err != nil || len(server.Agents) != 1 || !server.Agents[0].Founder {
		t.Fatal("unexpected roster", err)
	}
}

func TestAutomaticFleet(t *testing.T) {
	for _, size := range []int{100, 1000} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			ctx := context.Background()
			f := newSecurityFixture(t)
			workers := make([]domain.AgentIdentity, size)
			for i := range workers {
				workers[i], _, _ = f.register(t, fmt.Sprintf("Worker%04d", i), int64(5100+i))
			}
			req := automaticRequest(t, f)
			start := time.Now()
			activateAutomatic(t, f, req)
			t.Logf("verified one server in %v", time.Since(start))
			start = time.Now()
			ids := make([]string, size)
			// Simultaneous discovery and admission, with no per-worker Founder call.
			var group sync.WaitGroup
			begin := make(chan struct{})
			for i, a := range workers {
				group.Add(1)
				go func() {
					defer group.Done()
					<-begin
					p := req.Proposals[i%3]
					if offer, err := f.s.CurrentWorkerUpgrade(ctx, a.AgentID, p.Release.Platform); err != nil || offer != p.Release {
						t.Error(i, "missing release", err)
						return
					}
					claim := automaticClaimFor(f, a, p)
					if _, err := f.s.ClaimWorkerUpgrade(ctx, a.AgentID, claim, rolloutSign); err != nil {
						t.Error(i, err)
						return
					}
					ids[i] = strings.TrimSuffix(claim.Proposal.Challenge.ID, ".0")
				}()
			}
			close(begin)
			group.Wait()
			if t.Failed() {
				t.FailNow()
			}
			t.Logf("%d self-claims in %v", size, time.Since(start))
			start = time.Now()
			msgs := make([]domain.Message, size)
			for i, id := range ids {
				msg := followInstall(t, f, rolloutStatus(t, f, id), 0)
				maintenanceReport(t, f, msg, verifiedMaintenanceReport(msg))
				msgs[i] = msg
			}
			t.Logf("%d simulated native installations in %v", size, time.Since(start))
			start = time.Now()
			for i := len(msgs) - 1; i >= 0; i-- {
				msg := msgs[i]
				if _, err := f.s.ReportUpgradePreflight(ctx, msg.RecipientID, closeoutReply(t, f, msg)); err != nil {
					t.Fatal(i, err)
				}
			}
			rows, err := f.s.UpgradeFleet(ctx, f.founder.AgentID)
			if err != nil || len(rows) != size {
				t.Fatal("fleet size", err, len(rows))
			}
			for _, r := range rows {
				if r.State != "verified" {
					t.Fatal("incomplete worker", r)
				}
			}
			t.Logf("%d verified in reverse order in %v", size, time.Since(start))
		})
	}
}

func TestAutomaticSQL17Migration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "private", "foundation.sqlite")
	old, err := database.Open(ctx, path, serverSchemas()[:16], 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = old.Exec(`INSERT INTO settings(key,value) VALUES ('non-json','ordinary text'),('upgrade-maintenance:old','{"state":"paused","proposals":[],"paused_modes":[]}'),('upgrade-preflight:old','{"state":"queued","request":{"target_id":"test","role":"agent"}}')`); err != nil {
		t.Fatal(err)
	}
	// A legacy plan may have several workers sharing its first permit.
	if _, err = old.Exec(`INSERT INTO settings(key,value) VALUES
		('upgrade-rollout-unleased:a','shared'), ('upgrade-rollout-unleased:b','shared'),
		('upgrade-rollout-unleased:c','independent'), ('other-scope','shared')`); err != nil {
		t.Fatal(err)
	}
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	current, err := database.Open(ctx, path, serverSchemas(), 5)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err = current.QueryRow("SELECT COUNT(*) FROM settings WHERE key IN ('non-json','upgrade-maintenance:old','upgrade-preflight:old')").Scan(&count); err != nil || count != 3 {
		t.Fatal(count, err)
	}
	result, err := current.Exec(consumeUnleased, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 2 {
		t.Fatal("expected both legacy markers", n, err)
	}
	if err = current.QueryRow("SELECT COUNT(*) FROM settings WHERE key IN ('other-scope','upgrade-rollout-unleased:c')").Scan(&count); err != nil || count != 2 {
		t.Fatal("unrelated recovery state changed", count, err)
	}
	if err = database.Check(ctx, current); err != nil {
		t.Fatal(err)
	}
	if err = current.Close(); err != nil {
		t.Fatal(err)
	}
	if old, err = database.Open(ctx, path, serverSchemas()[:16], 5); err == nil {
		old.Close()
		t.Fatal("SQL16 binary opened SQL17")
	}
}

func automaticOwner(t *testing.T, f *securityFixture, a domain.AgentIdentity) context.Context {
	t.Helper()
	ctx := context.Background()
	owner := securityPublic(t, "Worker owner")
	current, err := f.s.SetIdentityOwner(ctx, a.AgentID, owner.public.AuthKey, a.Generation)
	if err != nil {
		t.Fatal(err)
	}
	return WithIdentityFence(ctx, securityCertificate(current, "owner"))
}

func TestAutomaticApprovalAuthority(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	req := automaticRequest(t, f)
	for _, change := range []func(*domain.UpgradeProposal){
		func(p *domain.UpgradeProposal) { p.Challenge.Role = "agent" },
		func(p *domain.UpgradeProposal) { p.Release.Commit = strings.Repeat("e", 40) },
		func(p *domain.UpgradeProposal) { p.Release = req.Proposals[0].Release },
		func(p *domain.UpgradeProposal) { p.BackupRecipient = "override" },
		func(p *domain.UpgradeProposal) { p.Release.BundleURL = "https://example.invalid/bundle.zip" },
	} {
		bad := req
		bad.Proposals = append([]domain.UpgradeProposal(nil), req.Proposals...)
		change(&bad.Proposals[1])
		if _, err := f.s.StartUpgradeRollout(ctx, f.founder.AgentID, bad, rolloutSign); err == nil {
			t.Fatal("invalid package set accepted")
		}
	}
	activateAutomatic(t, f, req)
	if _, err := f.s.StartUpgradeRollout(ctx, f.founder.AgentID, req, nil); err != nil {
		t.Fatal("replay", err)
	}
	req.Proposals[1].Release.BundleSHA256 = strings.Repeat("f", 64)
	if _, err := f.s.StartUpgradeRollout(ctx, f.founder.AgentID, req, rolloutSign); err == nil {
		t.Fatal("changed manifest replayed")
	}
	// Later enrollment is eligible without editing the original approval.
	one, _, _ := f.register(t, "Later", 4301)
	two, _, _ := f.register(t, "Peer", 4302)
	p := req.Proposals[0]
	claim := automaticClaimFor(f, one, p)
	worker := automaticOwner(t, f, one)
	if got, err := f.s.CurrentWorkerUpgrade(worker, one.AgentID, p.Release.Platform); err != nil || got != p.Release {
		t.Fatal(got, err)
	}
	for _, change := range []func(*domain.UpgradeAuthorizationRequest){
		func(r *domain.UpgradeAuthorizationRequest) { r.Proposal.BackupRecipient = p.BackupRecipient },
		func(r *domain.UpgradeAuthorizationRequest) { r.Proposal.Challenge.TargetID = two.AgentID },
		func(r *domain.UpgradeAuthorizationRequest) { r.Proposal.Challenge.Generation++ },
		func(r *domain.UpgradeAuthorizationRequest) { r.Proposal.Challenge.ExpiresAt = f.now.Unix() + 25 },
		func(r *domain.UpgradeAuthorizationRequest) { r.Proposal.Challenge.CurrentVersion = p.Release.Version },
		func(r *domain.UpgradeAuthorizationRequest) { r.Proposal.Release.BundleSHA256 = strings.Repeat("d", 64) },
		func(r *domain.UpgradeAuthorizationRequest) { r.MaintenanceID = req.ID },
		func(r *domain.UpgradeAuthorizationRequest) { r.OperationID = op().OperationID },
	} {
		bad := claim
		change(&bad)
		if _, err := f.s.ClaimWorkerUpgrade(worker, one.AgentID, bad, rolloutSign); err == nil {
			t.Fatal("changed authority")
		}
	}
	requireCloseoutMode(t, f, one.AgentID, "ai")
	maintenanceMode(t, f, two.AgentID, "manual", "Preserve a manual worker")
	if got, err := f.s.CurrentWorkerUpgrade(ctx, two.AgentID, p.Release.Platform); err != nil || got.Version != "" {
		t.Fatal("manual offer", err)
	}
	if _, err := f.s.ClaimWorkerUpgrade(ctx, two.AgentID, automaticClaimFor(f, two, p), rolloutSign); err == nil {
		t.Fatal("manual worker claimed")
	}
	if _, err := f.s.ClaimWorkerUpgrade(worker, one.AgentID, claim, nil); err == nil {
		t.Fatal("unsigned claim")
	}
	requireCloseoutMode(t, f, one.AgentID, "ai")
	original := domain.Commit
	domain.Commit = strings.Repeat("d", 40)
	if _, err := f.s.ClaimWorkerUpgrade(worker, one.AgentID, claim, rolloutSign); err == nil {
		t.Fatal("wrong server")
	}
	domain.Commit = original
	maintenanceMode(t, f, f.founder.AgentID, "manual", "Replace prior authority")
	if _, err := f.s.ClaimWorkerUpgrade(worker, one.AgentID, claim, rolloutSign); err == nil {
		t.Fatal("revoked approval")
	}
}

func TestAutomaticBusyAndConcurrentClaims(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	a, _, _ := f.register(t, "Busy", 4101)
	b, _, _ := f.register(t, "Ready", 4102)
	req := automaticRequest(t, f)
	activateAutomatic(t, f, req)
	p := req.Proposals[0]
	if _, err := f.s.db.Exec(`INSERT INTO sessions(id,data,requester_id,target_id,state,expires_at) VALUES ('active-test','{}',?,?,'active',?)`, f.founder.AgentID, a.AgentID, f.now.Unix()+60); err != nil {
		t.Fatal(err)
	}
	busy := automaticClaimFor(f, a, p)
	_, err := f.s.ClaimWorkerUpgrade(ctx, a.AgentID, busy, rolloutSign)
	assertCode(t, err, domain.Prerequisite)
	requireCloseoutMode(t, f, a.AgentID, "ai")
	var wg sync.WaitGroup
	requests := make(chan domain.UpgradePermit, 8)
	worker := automaticOwner(t, f, b)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()

			permit, err := f.s.ClaimWorkerUpgrade(worker, b.AgentID, automaticClaimFor(f, b, p), rolloutSign)
			if err == nil {
				requests <- permit
			} else if domain.AsFault(err).Code != domain.Conflict {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	close(requests)
	if len(requests) != 1 {
		t.Fatal("admissions", len(requests))
	}
	permit := <-requests
	id := strings.TrimSuffix(permit.Proposal.Challenge.ID, ".0")
	msg := followInstall(t, f, rolloutStatus(t, f, id), 0)
	maintenanceReport(t, f, msg, verifiedMaintenanceReport(msg))
	if _, err = f.s.ReportUpgradePreflight(ctx, b.AgentID, closeoutReply(t, f, msg)); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = f.s.db.QueryRow("SELECT count(*) FROM messages WHERE recipient_id=? AND sender_id=?", f.founder.AgentID, b.AgentID).Scan(&count); err != nil || count != 0 {
		t.Fatal("unwanted success notifications", err, count)
	}
	f.now = f.now.Add(70 * time.Second)
	if _, err = f.s.ClaimWorkerUpgrade(ctx, a.AgentID, busy, rolloutSign); err != nil {
		t.Fatal("busy worker did not catch up", err)
	}
	active := executeMaintenance(t, f, rolloutMessage(t, f, rolloutStatus(t, f, strings.TrimSuffix(busy.Proposal.Challenge.ID, ".0")).Steps[0].MessageID))
	domain.Commit = strings.Repeat("e", 40)
	if err := testRolloutLease(f, active); err == nil {
		t.Fatal("lease issued after build changed")
	}
}

func TestAutomaticFailureIsLocal(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	a, _, _ := f.register(t, "Failed", 4101)
	b, _, _ := f.register(t, "Ready", 4102)
	req := automaticRequest(t, f)
	activateAutomatic(t, f, req)
	p := req.Proposals[0]
	if _, err := f.s.ClaimWorkerUpgrade(ctx, a.AgentID, automaticClaimFor(f, a, p), rolloutSign); err != nil {
		t.Fatal(err)
	}
	inbox, err := f.s.NativeMessageRequests(ctx, a.AgentID)
	if err != nil || len(inbox) != 1 {
		t.Fatal(len(inbox), err)
	}
	msg := inbox[0]
	maintenanceReport(t, f, msg, domain.MessageActionReport{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: msg.Revision}, State: "declined", Reason: "Independent native safety fence"})
	requireCloseoutMode(t, f, a.AgentID, "manual")
	rows, err := f.s.UpgradeFleet(ctx, f.founder.AgentID)
	if err != nil || len(rows) != 2 {
		t.Fatal(err, rows)
	}
	for _, r := range rows {
		if r.ContextKey == a.AgentID && r.State != "blocked" {
			t.Fatal(r)
		}
	}
	maintenanceMode(t, f, a.AgentID, "ai", "Resume independently after inspection")
	if _, err = f.s.ClaimWorkerUpgrade(ctx, a.AgentID, automaticClaimFor(f, a, p), rolloutSign); err == nil {
		t.Fatal("repeated a declined install")
	}
	if _, err = f.s.ClaimWorkerUpgrade(ctx, b.AgentID, automaticClaimFor(f, b, p), rolloutSign); err != nil {
		t.Fatal("blocked peer", err)
	}
}

func TestUpgradeFleetLimitsMaintenanceDetail(t *testing.T) {
	const capacity = "Insufficient backup space before service shutdown (4400 MiB available, 4714 MiB budgeted). Free space and request a fresh upgrade."
	for _, reason := range []string{capacity, capacity + " private diagnostic"} {
		f := newSecurityFixture(t)
		ctx := context.Background()
		a, _, _ := f.register(t, "Failed", 4101)
		req := automaticRequest(t, f)
		activateAutomatic(t, f, req)
		if _, err := f.s.ClaimWorkerUpgrade(ctx, a.AgentID, automaticClaimFor(f, a, req.Proposals[0]), rolloutSign); err != nil {
			t.Fatal(err)
		}
		inbox, err := f.s.NativeMessageRequests(ctx, a.AgentID)
		if err != nil || len(inbox) != 1 {
			t.Fatal(len(inbox), err)
		}
		msg := executeMaintenance(t, f, inbox[0])
		if err := testRolloutLease(f, msg); err != nil {
			t.Fatal(err)
		}
		maintenanceReport(t, f, msg, domain.MessageActionReport{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: msg.Revision}, State: "failed", Reason: reason})
		rows, err := f.s.UpgradeFleet(ctx, f.founder.AgentID)
		want := "Maintenance needs attention"
		if reason == capacity {
			want = capacity
		}
		if err != nil || len(rows) != 1 || rows[0].ContextKey != a.AgentID || rows[0].State != "blocked" || rows[0].Text != want {
			t.Fatal(err, rows)
		}
	}
}
