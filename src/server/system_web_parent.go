package server

import (
	"context"
	"errors"
)

func runSystemWebParent(ctx context.Context, overrides startupOverrides) error {
	if ctx == nil {
		return errors.New("system server context is required")
	}
	return runPlatformSystemWebParent(ctx, overrides)
}
