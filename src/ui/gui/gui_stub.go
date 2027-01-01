//go:build !linux && !darwin && !windows

package gui

import (
	"context"
	"errors"

	"github.com/casapps/casai/src/app"
	"github.com/casapps/casai/src/ui/tui"
)

func IsGUICompiled() bool { return false }

func IsGUIAvailable() bool { return false }

func LaunchGUI(context.Context, tui.Conversation, string, *ApprovalBroker, tui.WorkspaceOpener, string, string, ...*app.LocalInstances) error {
	return errors.New("gui_unavailable: this target does not include GUI support")
}
