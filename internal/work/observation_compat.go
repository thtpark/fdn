package work

import (
	"context"

	"github.com/thtpark/fdn/internal/integrations"
	"github.com/thtpark/fdn/internal/integrations/githubwatch"
	"github.com/thtpark/fdn/internal/integrations/githubwatch/reader"
)

// Existing watches keep their trigger, permissions and observation receipts.
// New integrations can use the locally authorized reader interface.
func observerFor(trigger string) func(context.Context, string) (integrations.Observation, error) {
	if trigger == githubwatch.Trigger {
		return reader.Observe
	}
	return nil
}
