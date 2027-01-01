package api

import (
	"context"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
	"github.com/thtpark/fdn/internal/message"
)

type discoveryCache struct {
	mu      sync.Mutex
	session *message.Session
	until   time.Time
	result  domain.ProtocolManifest
	loading chan struct{}
}

// Discover negotiates over an authenticated channel. Cache the local session
// briefly because a desktop proxy may renew its remote connection independently.
func (c *Client) Discover(ctx context.Context) (domain.ProtocolManifest, error) {
	m, err := c.discover(ctx)
	m.Selected = maps.Clone(m.Selected)
	m.Notices = slices.Clone(m.Notices)
	m.Unsupported = slices.Clone(m.Unsupported)
	return m, err
}

func (c *Client) discover(ctx context.Context) (domain.ProtocolManifest, error) {
	if !c.IsMessageClient() {
		m, err := Call[domain.ProtocolManifest](ctx, c, "GET", "/v1/protocol?profile="+url.QueryEscape(evolution.Profile), nil)
		if err == nil {
			err = evolution.Validate(m, evolution.Profile)
		}
		return m, err
	}
	return c.discoverProfile(ctx, evolution.Profile, &c.messages.discovery)
}

func (c *Client) discoverProfile(ctx context.Context, profile string, cache *discoveryCache) (domain.ProtocolManifest, error) {
	var empty domain.ProtocolManifest
	for {
		session, err := c.messageSession(ctx)
		if err != nil {
			return empty, err
		}
		cache.mu.Lock()
		if cache.session == session && time.Now().Before(cache.until) {
			m := cache.result
			cache.mu.Unlock()
			return m, nil
		}
		if waiting := cache.loading; waiting != nil {
			cache.mu.Unlock()
			select {
			case <-ctx.Done():
				return empty, ctx.Err()
			case <-waiting:
				continue
			}
		}
		cache.loading = make(chan struct{})
		previousProfile := cache.result.Profile
		cache.mu.Unlock()
		var m domain.ProtocolManifest
		check, cancel := context.WithTimeout(ctx, 5*time.Second)
		requested := profile
		probe := func() ([]byte, error) {
			return session.Call(check, message.Request{Operation: "query.protocol", Query: map[string]string{"profile": requested}})
		}
		data, err := probe()
		// Only an older server's explicit rejection of the read-only profile
		// name permits a v1 probe. Never retry a business command, malformed
		// discovery result or established v2 session under a weaker profile.
		if err != nil && domain.AsFault(err).Code == domain.Invalid && requested == evolution.Profile && previousProfile != evolution.Profile {
			requested = evolution.LegacyProfile
			data, err = probe()
		}
		cancel()
		if err == nil {
			err = message.UnmarshalPayload(data, &m)
			if err == nil {
				err = evolution.Validate(m, requested)
			}
		}
		cache.mu.Lock()
		// Releases before bootstrap v1 reject discovery at the operation
		// allowlist. They may still understand the original exact operation.
		// Never retry a business request or downgrade an established profile.
		if err != nil && domain.AsFault(err).Code == domain.Denied && profile == evolution.Profile && cache.result.Bootstrap == 0 {
			m, err = empty, nil
		}
		if err == nil {
			cache.session, cache.result, cache.until = session, m, time.Now().Add(time.Minute)
		}
		close(cache.loading)
		cache.loading = nil
		cache.mu.Unlock()
		return m, err
	}
}

func (c *Client) selectOperation(ctx context.Context, request *message.Request) error {
	base := capabilityBase(request.Operation)
	if !evolution.Supports(base) && !evolution.SupportsCompletion(base) {
		return nil
	}
	m, err := c.discover(ctx)
	if err != nil {
		return err
	}
	if evolution.SupportsResponsibilityV2(base) {
		if m.Bootstrap != 0 {
			ext, err := c.discoverProfile(ctx, evolution.ResponsibilityOffer, &c.messages.responsibilityDiscovery)
			if err != nil {
				return err
			}
			if name := ext.Selected[base]; name != "" {
				request.Operation = name
				return nil
			}
		}
		// Only send data that the older definition can represent. Validate
		// encoded bytes so raw JSON, pointers and typed inputs behave alike.
		if base == "command.responsibilities" {
			var legacy domain.ResponsibilityRequest
			if err := versionOneLimits.UnmarshalPayload(request.Payload, &legacy); err != nil {
				return domain.Fail(domain.Prerequisite, "the connected Foundation release does not support responsibility handoffs")
			}
		}
		if m.Bootstrap == 0 {
			request.Operation = base + "." + responsibility098
			return nil
		}
	}
	if m.Bootstrap == 0 || m.Profile == evolution.LegacyProfile {
		if base == evolution.Claim || base == evolution.Settlement {
			request.Operation = base
		} else if m.Bootstrap == 0 {
			if old := frozenOperation(base, strings.TrimPrefix(request.Operation, base+".")); old != "" {
				request.Operation = old
			}
		}
		if evolution.SupportsCompletion(base) && len(request.Payload) > 0 {
			// Fail locally before sending a new field using an old operation.
			spec := messageCatalog()[request.Operation]
			if spec != nil && spec.inputType != nil {
				if err := versionOneLimits.UnmarshalPayload(request.Payload, reflect.New(spec.inputType).Interface()); err != nil {
					return domain.Fail(domain.Prerequisite, "this request requires the new Foundation task contract")
				}
			}
		}
		if m.Bootstrap == 0 || base == evolution.Claim {
			return nil
		}
	}
	name, ok := m.Selected[base]
	if !ok {
		return domain.Fail(domain.Prerequisite, "this operation is unavailable on the connected Foundation release; review protocol and history before upgrading")
	}
	request.Operation = name
	return nil
}
