package cli

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
	"github.com/thtpark/fdn/internal/secure"
	"github.com/thtpark/fdn/internal/upgrade"
)

func (a *app) messageWorker(ctx context.Context, r *resources, args []string) (any, error) {
	a.nativeOutput = true
	if len(args) == 1 && args[0] == "poll" {
		return nil, a.pollMaintenance(ctx, r)
	}
	if len(args) == 1 && args[0] == "claim" {
		return nil, a.claimMaintenance(ctx, r)
	}
	if err := requireArgs(args, 0); err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(a.in, domain.MaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > domain.MaxBody {
		return nil, domain.Fail(domain.Invalid, "maintenance mailbox request exceeds its size bound")
	}
	var request domain.MessageWorkerCommand
	if err := message.UnmarshalPayload(raw, &request); err != nil {
		return nil, err
	}
	if err := upgrade.ValidateMailboxCommand(request); err != nil {
		return nil, err
	}
	if request.Restarts || request.RestartReport != nil || request.RestartLease != nil {
		return nil, domain.Fail(domain.Denied, "worker identity ingress cannot coordinate native restarts")
	}
	reply := domain.MessageWorkerReply{Messages: []domain.Message{}}
	var actionErr error
	if request.Preflight {
		reply.Preflights, actionErr = api.Call[[]domain.UpgradePreflight](ctx, r.client, "GET", "/v1/upgrades/preflight-requests", nil)
	} else if request.PreflightReport != nil {
		var updated domain.UpgradePreflight
		updated, actionErr = api.Call[domain.UpgradePreflight](ctx, r.client, "POST",
			api.Path("upgrades", "preflight", request.PreflightReport.ID, "result"), *request.PreflightReport)
		if actionErr == nil {
			reply.Preflight = &updated
		}
	} else if request.Report != nil {
		var updated domain.Message
		updated, actionErr = api.Call[domain.Message](ctx, r.client, "POST", api.Path("messages", request.MessageID, "request"), *request.Report)
		if actionErr == nil {
			reply.Message = &updated
		}
	} else {
		reply.Messages, actionErr = api.Call[[]domain.Message](ctx, r.client, "GET", "/v1/message-requests", nil)
	}
	if actionErr != nil {
		reply.Error = domain.AsFault(actionErr)
	}
	data, err := message.MarshalPayload(reply)
	if err != nil {
		return nil, err
	}
	_, writeErr := a.out.Write(data)
	return nil, errors.Join(actionErr, writeErr)
}

func (a *app) requestWorker(ctx context.Context, args []string) (any, error) {
	flags := flag.NewFlagSet("request-worker", flag.ContinueOnError)
	path := flags.String("policy", "", "separately provisioned native maintenance policy")
	once := flags.Bool("once", false, "inspect at most one queued native request")
	if err := parse(flags, args); err != nil {
		return nil, err
	}
	if *path == "" {
		return nil, domain.Fail(domain.Invalid, "request-worker requires an explicit separately provisioned --policy")
	}
	policy, err := upgrade.ReadPolicy(*path)
	if err != nil {
		return nil, err
	}
	if data, err := os.ReadFile("/proc/self/cgroup"); err == nil {
		if strings.Contains(string(data), "fdn-worker-") || strings.Contains(string(data), "fdn-identity-") || strings.Contains(string(data), "fdn-foundation.service") || strings.Contains(string(data), "fdn-accounts.service") {
			return nil, domain.Fail(domain.Denied, "native request worker must be supervised independently of the services it stops")
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if err := secure.Dir(policy.StateDir); err != nil {
		return nil, err
	}
	lock, err := secure.Acquire(filepath.Join(policy.StateDir, "request-worker.lock"))
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	native := upgrade.NewNative(policy)
	if !*once && policy.Role == "agent" {
		return a.runReceiver(ctx, native, false, native.WorkerStep, true)
	}
	return a.runMaintenanceReceiver(ctx, native, *once, native.ControlStep)
}
