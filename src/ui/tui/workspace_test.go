package tui

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestWorkspaceChooserExplainsRepositoryScope(t *testing.T) {
	model := NewModelWithOptions(context.Background(), nil, "dark", Options{
		WorkspaceOpener: func(string) (Conversation, io.Closer, error) {
			return nil, nil, nil
		},
		WorkspacePath: ".",
	})
	view := model.View()
	if !strings.Contains(view.Content, "Choose a repository") || !strings.Contains(view.Content, "only within this directory") {
		t.Fatalf("workspace chooser does not explain repository scope: %q", view.Content)
	}
}

type workspaceTestConversation struct{}

func (workspaceTestConversation) Send(context.Context, string) (string, error) { return "done", nil }

func TestWorkspaceResultEntersConversationView(t *testing.T) {
	model := NewModelWithOptions(context.Background(), nil, "dark", Options{
		WorkspaceOpener: func(string) (Conversation, io.Closer, error) {
			return workspaceTestConversation{}, nil, nil
		},
	})
	updated, _ := model.Update(workspaceResultMsg{conversation: workspaceTestConversation{}})
	selected := updated.(Model)
	if selected.choosingWorkspace {
		t.Fatal("workspace chooser remained visible after a successful selection")
	}
	if strings.Contains(selected.View().Content, "Choose a repository") {
		t.Fatal("conversation view still shows the repository chooser")
	}
}
