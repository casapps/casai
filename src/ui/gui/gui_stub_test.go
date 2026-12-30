//go:build !gui || (!linux && !darwin && !windows)

package gui

import (
	"context"
	"strings"
	"testing"

	"github.com/casapps/casai/src/app"
)

func TestGUIUnavailableBuildContract(t *testing.T) {
	if IsGUICompiled() || IsGUIAvailable() {
		t.Fatal("a binary without the GUI build tag reports GUI support")
	}
	broker := NewApprovalBroker()
	if broker == nil || broker.Approve(app.FileChange{}, nil) {
		t.Fatal("unavailable GUI approval broker accepted a change")
	}
	broker.Close()
	err := LaunchGUI(context.Background(), nil, "dark", broker, nil, ".", "en")
	if err == nil || !strings.Contains(err.Error(), "gui_unavailable") {
		t.Fatalf("LaunchGUI() error = %v, want gui_unavailable", err)
	}
}
