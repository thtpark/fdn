package api

import (
	"context"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/upgrade"
)

type healthMonitor struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (s *Server) startHealthMonitor(interval, timeout time.Duration) *healthMonitor {
	ctx, cancel := context.WithCancel(context.Background())
	monitor := &healthMonitor{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(monitor.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			// Check the stored approval independently of the Founder connection.
			drain, done := context.WithTimeout(ctx, timeout)
			advanceErr := s.Store.AdvanceServerDrain(drain, func(p domain.UpgradePermit) (string, error) {
				s.identity.mu.RLock()
				key := s.identity.key
				s.identity.mu.RUnlock()
				if len(key) == 0 {
					return "", domain.Fail(domain.Unavailable, "waiting for server identity")
				}
				return upgrade.SignPermit(p, key)
			})
			done()
			if advanceErr != nil && ctx.Err() == nil {
				s.Log.Warn("server upgrade drain check failed", "code", domain.AsFault(advanceErr).Code)
			}
			check, stop := context.WithTimeout(ctx, timeout)
			err := s.Store.SweepHealth(check)
			stop()
			if err != nil && ctx.Err() == nil {
				s.Log.Warn("health observation sweep failed", "code", domain.AsFault(err).Code)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return monitor
}

func (m *healthMonitor) close() {
	if m != nil {
		m.cancel()
		<-m.done
	}
}

func (s *Server) healthRoutes() {
	read(s, "GET /v1/agents/{id}/diagnostics", func(r *operationRequest, a domain.Agent) (domain.AgentDiagnostics, error) {
		return s.Store.AgentDiagnostics(r.Context(), a.ID, r.PathValue("id"))
	})
	read(s, "GET /v1/messages/{id}/diagnostics", func(r *operationRequest, a domain.Agent) (domain.MessageDiagnostics, error) {
		return s.Store.MessageDiagnostics(r.Context(), a.ID, r.PathValue("id"))
	})
}
