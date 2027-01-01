//go:build windows || darwin

package gui

import (
	"context"
	"time"

	"github.com/gogpu/gogpu"
	"github.com/gogpu/ui/app"
	"github.com/gogpu/ui/desktop"

	appcore "github.com/casapps/casai/src/app"
	"github.com/casapps/casai/src/common/display"
	"github.com/casapps/casai/src/ui/tui"
)

type desktopHost struct {
	*gogpu.App
}

func IsGUICompiled() bool { return true }

func IsGUIAvailable() bool {
	environment := display.DetectDisplayEnv()
	return environment.HasDisplay && !environment.IsSSH && !environment.IsMosh
}

func LaunchGUI(ctx context.Context, conversation tui.Conversation, themeName string, approval *ApprovalBroker, openWorkspace tui.WorkspaceOpener, initialPath, languageCode string, instanceManagers ...*appcore.LocalInstances) error {
	host := &desktopHost{App: gogpu.NewApp(gogpu.DefaultConfig().WithTitle("casai").WithSize(1000, 720))}
	return launchGUI(ctx, conversation, themeName, approval, openWorkspace, initialPath, languageCode, host, instanceManagers...)
}

func (host *desktopHost) Run(uiApp *app.App) error {
	return desktop.Run(host.App, uiApp)
}

func (host *desktopHost) WatchTheme(changed func(bool)) func() {
	animation := host.App.StartAnimation()
	var elapsed time.Duration
	host.App.OnUpdate(func(delta float64) {
		elapsed += time.Duration(delta * float64(time.Second))
		if elapsed < time.Second {
			return
		}
		elapsed = 0
		changed(host.App.DarkMode())
	})
	return animation.Stop
}
