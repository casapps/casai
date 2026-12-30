package cli

import (
	"context"
	"fmt"

	"github.com/casapps/casai/src/app"
)

func init() {
	if err := app.RegisterSurface("cli", func(_ context.Context, request app.SurfaceRequest) error {
		if code := Run(request.Args); code != 0 {
			return app.ExitError{Code: code, Err: fmt.Errorf("CLI exited with status %d", code)}
		}
		return nil
	}); err != nil {
		panic(err)
	}
}
