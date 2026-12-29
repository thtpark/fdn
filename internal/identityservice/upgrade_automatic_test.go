package identityservice

import (
	"net/url"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
)

func TestAutomaticUpgradeProxyExactRoutesAndNativeSelectors(t *testing.T) {
	claim, err := message.MarshalPayload(domain.UpgradeAuthorizationRequest{
		Command: domain.Command{OperationID: domain.NewID("upgrade") + ".0.claim"},
	})
	if err != nil {
		t.Fatal(err)
	}
	check := func(method, path string, allowed bool) {
		t.Helper()
		u, err := url.Parse(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := ordinaryPath(method, u); got != allowed {
			t.Errorf("%s %s allowed=%v", method, path, got)
		}
	}
	for _, route := range []struct {
		method, path string
		packet       message.Request
	}{
		{"GET", "/v1/upgrades/server", message.Request{Operation: "query.upgrades.server"}},
		{"GET", "/v1/upgrades/fleet", message.Request{Operation: "query.upgrades.fleet"}},
		{"GET", "/v1/upgrades/current/linux-amd64", message.Request{Operation: "query.upgrades.current.by_id", Target: "linux-amd64"}},
		{"GET", "/v1/upgrades/current/linux-arm64", message.Request{Operation: "query.upgrades.current.by_id", Target: "linux-arm64"}},
		{"GET", "/v1/upgrades/current/darwin-arm64", message.Request{Operation: "query.upgrades.current.by_id", Target: "darwin-arm64"}},
		{"POST", "/v1/upgrades/claim", message.Request{Operation: "command.upgrades.claim", Payload: claim}},
	} {
		check(route.method, route.path, true)
		for _, suffix := range []string{"?", "?&", "?target=other", "?force=true", "/", "/agent_other", "#fragment"} {
			check(route.method, route.path+suffix, false)
		}
		for _, method := range []string{"GET", "POST", "HEAD", "DELETE"} {
			if method != route.method {
				check(method, route.path, false)
			}
		}
		if err := api.ValidateOrdinaryMessage(route.packet); err != nil {
			t.Fatal("valid operation declined", route.path, err)
		}
		method, path, err := api.MessageSelector(route.packet)
		if err != nil || method != route.method || path != route.path {
			t.Fatal("unexpected operation mapping", route.path, method, path, err)
		}
		changed := route.packet
		changed.Query = map[string]string{"target": "other"}
		if err := api.ValidateOrdinaryMessage(changed); err == nil || domain.AsFault(err).Code != domain.Invalid {
			t.Fatal("query override", route.path, err)
		}
	}
	for _, platform := range []string{"", "linux", "windows-amd64", "darwin-amd64", "Linux-amd64", "linux%2Damd64", "..", "linux-amd64/other"} {
		check("GET", "/v1/upgrades/current/"+platform, false)
		request := message.Request{Operation: "query.upgrades.current.by_id", Target: platform}
		if err := api.ValidateOrdinaryMessage(request); err == nil || domain.AsFault(err).Code != domain.Invalid {
			t.Fatal("accepted unsupported native platform", platform, err)
		}
	}
}
