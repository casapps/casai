package server

import (
	"context"
	"time"
)

func runDatabaseChecks(ctx context.Context, checks ...func(context.Context) (bool, error)) (bool, error) {
	recovered := false
	for _, check := range checks {
		if check == nil {
			continue
		}
		probeContext, cancel := context.WithTimeout(ctx, 2*time.Second)
		wasRecovered, err := check(probeContext)
		cancel()
		if err != nil {
			return recovered, err
		}
		recovered = recovered || wasRecovered
	}
	return recovered, nil
}
