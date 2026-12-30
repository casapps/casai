package gui

import (
	"context"
	"errors"
	"io"
	"os"
	"time"

	"github.com/casapps/casai/src/app"
	"github.com/casapps/casai/src/ui/tui"
)

func init() {
	if err := app.RegisterSurface("gui", runRegisteredSurface, IsGUICompiled()); err != nil {
		panic(err)
	}
}

func runRegisteredSurface(ctx context.Context, request app.SurfaceRequest) error {
	approval := NewApprovalBroker()
	defer approval.Close()
	openWorkspace := func(path string) (tui.Conversation, io.Closer, error) {
		timeout := request.Preferences.String("provider.timeout")
		if timeout == "" {
			timeout = "2m"
		}
		duration, err := time.ParseDuration(timeout)
		if err != nil {
			return nil, nil, errors.New("provider.timeout is invalid")
		}
		provider, err := app.NewProviderAgent(app.ProviderConfig{
			Type:      request.Preferences.String("provider.type"),
			BaseURL:   request.Preferences.String("provider.base_url"),
			Model:     request.Preferences.String("provider.model"),
			APIKey:    os.Getenv("CASAI_PROVIDER_API_KEY"),
			Timeout:   duration,
			UserAgent: "casai/" + request.Version,
		})
		if err != nil {
			return nil, nil, err
		}
		workspace, err := app.OpenWorkspace(path)
		if err != nil {
			return nil, nil, err
		}
		return app.NewWorkspaceSession(provider, workspace, approval.Approve), workspace, nil
	}
	return LaunchGUI(ctx, nil, request.Preferences.String("tui.theme"), approval, openWorkspace, ".", request.Preferences.String("defaults.lang"), request.Instances)
}
