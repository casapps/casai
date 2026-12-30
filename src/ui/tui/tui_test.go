package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/casapps/casai/src/app"
	"github.com/casapps/casai/src/common/terminal"
)

type testConversation struct {
	response string
	err      error
	prompt   string
}

func (c *testConversation) Send(_ context.Context, prompt string) (string, error) {
	c.prompt = prompt
	return c.response, c.err
}

func TestGetLayoutConfigCoversTerminalBreakpoints(t *testing.T) {
	tests := []struct {
		mode       terminal.SizeMode
		showSide   bool
		showBorder bool
	}{
		{mode: terminal.SizeModeMicro},
		{mode: terminal.SizeModeMinimal},
		{mode: terminal.SizeModeCompact, showBorder: true},
		{mode: terminal.SizeModeStandard, showBorder: true},
		{mode: terminal.SizeModeWide, showBorder: true, showSide: true},
		{mode: terminal.SizeModeUltrawide, showBorder: true, showSide: true},
		{mode: terminal.SizeModeMassive, showBorder: true, showSide: true},
	}
	for _, test := range tests {
		layout := GetLayoutConfig(test.mode)
		if layout.ShowBorders != test.showBorder || layout.ShowSidebar != test.showSide {
			t.Errorf("GetLayoutConfig(%v) = %+v", test.mode, layout)
		}
	}
}

func TestModelRespondsToResizeAndKeepsNarrowLayout(t *testing.T) {
	model := NewModel(context.Background(), &testConversation{}, "dark")
	updated, _ := model.Update(tea.WindowSizeMsg{Width: 39, Height: 9})
	got := updated.(Model)
	if got.sizeMode != terminal.SizeModeMicro || got.layout.ShowSidebar || got.width != 39 || got.height != 9 {
		t.Fatalf("resized model = %+v", got)
	}
}

func TestModelSubmitsPromptAndDisplaysResponse(t *testing.T) {
	conversation := &testConversation{response: "Updated the requested code."}
	model := NewModel(context.Background(), conversation, "dark")
	model.input.SetValue("  Fix this function  ")
	command := model.submit()
	if command == nil || !model.working {
		t.Fatal("submit() did not start a response")
	}
	updated, _ := model.Update(command())
	got := updated.(Model)
	if conversation.prompt != "Fix this function" {
		t.Fatalf("prompt = %q, want trimmed prompt", conversation.prompt)
	}
	if got.working || got.messages[len(got.messages)-1].content != conversation.response {
		t.Fatalf("response was not added to the transcript: %+v", got.messages)
	}
}

func TestModelDisplaysConversationErrors(t *testing.T) {
	wantErr := errors.New("provider unavailable")
	conversation := &testConversation{err: wantErr}
	model := NewModel(context.Background(), conversation, "dark")
	model.input.SetValue("help")
	command := model.submit()
	updated, _ := model.Update(command())
	got := updated.(Model)
	last := got.messages[len(got.messages)-1]
	if !last.err || last.content != wantErr.Error() {
		t.Fatalf("last message = %+v, want visible provider error", last)
	}
}

func TestRunRejectsMissingConversation(t *testing.T) {
	if err := Run(context.Background(), nil, "dark"); err == nil {
		t.Fatal("Run(nil) error = nil, want not-configured error")
	}
}

func TestInstancePanelCommandsAndMessages(t *testing.T) {
	model := NewModel(context.Background(), &testConversation{}, "dark")
	model.showInstances = true
	if rendered := model.renderInstances(); !strings.Contains(rendered, "No instances are running") {
		t.Fatalf("empty instance panel = %q", rendered)
	}
	for name, command := range map[string]tea.Cmd{
		"list":   model.loadInstances(),
		"create": model.createInstance(),
		"close":  model.closeSelectedInstance(),
		"attach": model.attachSelectedInstance(),
	} {
		if command == nil {
			t.Errorf("%s command is nil", name)
			continue
		}
		if result := command(); result == nil {
			t.Errorf("%s command returned no result", name)
		}
	}
	if command := model.waitInstanceOutput(); command != nil {
		t.Fatal("detached model waits for instance output")
	}
	if command := model.sendInstanceInput(); command != nil {
		t.Fatal("detached model sends instance input")
	}
	updated, _ := model.Update(instanceListMsg{err: errors.New("offline")})
	got := updated.(Model)
	if got.instanceLoading || got.instanceError != "offline" {
		t.Fatalf("instance list failure state = loading:%v error:%q", got.instanceLoading, got.instanceError)
	}
	updated, _ = got.Update(instanceActionMsg{message: "closed", err: errors.New("denied")})
	got = updated.(Model)
	if got.instanceError != "denied" {
		t.Fatalf("instance action error = %q", got.instanceError)
	}
	updated, _ = got.Update(instanceAttachMsg{err: errors.New("unavailable")})
	got = updated.(Model)
	if got.instanceError != "unavailable" || got.attachment != nil {
		t.Fatalf("instance attach failure state = %+v", got)
	}
	updated, _ = got.Update(instanceOutputMsg{output: app.InstanceOutput{Data: "%%%", EOF: true}})
	got = updated.(Model)
	if got.attachment != nil {
		t.Fatal("EOF did not clear the instance attachment")
	}
}

func TestModelAppliesMouseAndUnicodePreferences(t *testing.T) {
	model := NewModelWithOptions(context.Background(), &testConversation{}, "dark", Options{})
	if model.mouseEnabled || model.useUnicode {
		t.Fatalf("disabled preferences were ignored: mouse=%v unicode=%v", model.mouseEnabled, model.useUnicode)
	}
	view := model.View()
	if view.MouseMode != tea.MouseModeNone {
		t.Fatalf("mouse mode = %v, want disabled", view.MouseMode)
	}
	if got := model.helpLine(); got != "j/k: scroll  Enter: send  ?: help  l: licenses/credits  q: quit" {
		t.Fatalf("ASCII help line = %q", got)
	}

	model = NewModelWithOptions(context.Background(), &testConversation{}, "dark", Options{Mouse: true, Unicode: true})
	if view := model.View(); view.MouseMode != tea.MouseModeCellMotion {
		t.Fatalf("mouse mode = %v, want cell motion", view.MouseMode)
	}
}

func TestModelShowsEmbeddedLicensesFromTUIShortcut(t *testing.T) {
	model := NewModel(context.Background(), &testConversation{}, "dark")
	updated, _ := model.Update(tea.KeyPressMsg{Code: 'l'})
	model = updated.(Model)
	if !model.showLicenses {
		t.Fatal("license shortcut did not open the license view")
	}
	view := model.View().Content
	for _, want := range []string{"Open Source Licenses", "Version:", "Commit:", "Built:", "# 1. Source Code", "MIT License"} {
		if !strings.Contains(view, want) {
			t.Errorf("license view omitted %q", want)
		}
	}
	updated, _ = model.Update(tea.KeyPressMsg{Code: 27})
	if updated.(Model).showLicenses {
		t.Fatal("Esc did not close the license view")
	}
}

func TestApprovalBrokerWaitsForExplicitResolution(t *testing.T) {
	broker := NewApprovalBroker()
	defer broker.Close()
	result := make(chan bool, 1)
	go func() {
		result <- broker.Approve(app.FileChange{Path: "main.go", Content: []byte("updated")}, []byte("current"))
	}()
	request := <-broker.Requests()
	if request.Change.Path != "main.go" || string(request.Before) != "current" {
		t.Fatalf("approval request = %+v", request)
	}
	select {
	case <-result:
		t.Fatal("approval returned before the user resolved the request")
	default:
	}
	request.Resolve(true)
	if approved := <-result; !approved {
		t.Fatal("explicit approval was not returned to the session")
	}
}

func TestApprovalViewShowsReviewContentAndControls(t *testing.T) {
	model := NewModel(context.Background(), &testConversation{}, "dark")
	model.pendingApproval = &ApprovalRequest{Change: app.FileChange{Path: "src/main.go", Content: []byte("new content")}, Before: []byte("old content")}
	view := model.View().Content
	for _, want := range []string{"src/main.go", "old content", "new content", "y: approve", "n/Esc: decline"} {
		if !strings.Contains(view, want) {
			t.Errorf("approval view does not contain %q", want)
		}
	}
}

func TestTerminalTextReplacesControlCharacters(t *testing.T) {
	got := safeTerminalText("safe\x1b[31m\x07\ntext")
	if strings.ContainsAny(got, "\x1b\x07") || !strings.Contains(got, "\n") {
		t.Fatalf("sanitized terminal text = %q", got)
	}
}
