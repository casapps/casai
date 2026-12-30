package tui

import (
	"context"
	"errors"
	"io"
	"os"
	"time"

	"github.com/casapps/casai/src/app"
)

func init() {
	if err := app.RegisterSurface("tui", runRegisteredSurface); err != nil {
		panic(err)
	}
}

func runRegisteredSurface(ctx context.Context, request app.SurfaceRequest) error {
	approval := NewApprovalBroker()
	defer approval.Close()
	openWorkspace := func(path string) (Conversation, io.Closer, error) {
		provider, err := configuredProvider(request)
		if err != nil {
			return nil, nil, err
		}
		workspace, err := app.OpenWorkspace(path)
		if err != nil {
			return nil, nil, err
		}
		return app.NewWorkspaceSession(provider, workspace, approval.Approve), workspace, nil
	}
	return RunWithOptions(ctx, nil, request.Preferences.String("tui.theme"), Options{
		Mouse:           request.Preferences.Bool("tui.mouse"),
		Unicode:         request.Preferences.Bool("tui.unicode"),
		Approval:        approval,
		WorkspaceOpener: WorkspaceOpener(openWorkspace),
		WorkspacePath:   ".",
		Instances:       request.Instances,
	})
}

func configuredProvider(request app.SurfaceRequest) (*app.ProviderAgent, error) {
	timeout := request.Preferences.String("provider.timeout")
	if timeout == "" {
		timeout = "2m"
	}
	duration, err := time.ParseDuration(timeout)
	if err != nil {
		return nil, errors.New("provider.timeout is invalid")
	}
	return app.NewProviderAgent(app.ProviderConfig{
		Type:      request.Preferences.String("provider.type"),
		BaseURL:   request.Preferences.String("provider.base_url"),
		Model:     request.Preferences.String("provider.model"),
		APIKey:    os.Getenv("CASAI_PROVIDER_API_KEY"),
		Timeout:   duration,
		UserAgent: "casai/" + request.Version,
	})
}
