//go:build !darwin

package display

import "context"

func darwinKernelTCPListening(ctx context.Context, _, _ string) (bool, error) {
	return false, contextError(ctx)
}
