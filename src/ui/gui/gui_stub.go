//go:build !gui || (!linux && !darwin && !windows)

package gui

import (
	"context"
	"errors"

	"github.com/casapps/casai/src/app"
	"github.com/casapps/casai/src/ui/tui"
)

func IsGUICompiled() bool { return false }

func IsGUIAvailable() bool { return false }

type ApprovalBroker struct{}

func NewApprovalBroker() *ApprovalBroker { return &ApprovalBroker{} }

func (broker *ApprovalBroker) Approve(app.FileChange, []byte) bool { return false }

func (broker *ApprovalBroker) Close() {}

func LaunchGUI(context.Context, tui.Conversation, string, *ApprovalBroker, tui.WorkspaceOpener, string, string, ...*app.LocalInstances) error {
	return errors.New("gui_unavailable: this binary does not include GUI support")
}
