//go:build gui && (linux || darwin || windows)

package gui

import (
	"strings"
	"testing"

	"github.com/casapps/casai/src/app"
	"github.com/casapps/casai/src/common/i18n"
)

func TestGUILabelTranslationsExistInEveryLocale(t *testing.T) {
	keys := []string{
		"gui.error.agent_not_configured",
		"gui.approval.review_proposed",
		"gui.workspace.path.placeholder",
		"gui.workspace.path.accessible_label",
		"gui.workspace.open.button",
		"gui.workspace.open.accessible_hint",
		"gui.workspace.path.required",
		"gui.workspace.open.failed",
		"gui.workspace.choose.title",
		"gui.workspace.choose.description",
		"gui.chat.prompt.placeholder",
		"gui.chat.prompt.accessible_label",
		"gui.instance.input.failed",
		"gui.chat.transcript.you",
		"gui.chat.working",
		"gui.chat.request.failed",
		"gui.approval.approved.status",
		"gui.approval.declined.status",
		"gui.approval.approve.button",
		"gui.approval.approve.accessible_hint",
		"gui.approval.decline.button",
		"gui.approval.decline.accessible_hint",
		"gui.instance.service.unavailable",
		"gui.instance.list.failed",
		"gui.instance.none_running",
		"gui.instance.list.item",
		"gui.instance.create.failed",
		"gui.instance.started",
		"gui.instance.name.required.close",
		"gui.instance.close.failed",
		"gui.instance.closed",
		"gui.instance.name.required.switch",
		"gui.instance.attach.failed",
		"gui.instance.connected",
		"gui.instance.connection.closed",
		"gui.instance.transcript.remote",
		"gui.instance.exited",
		"gui.instance.detach.failed",
		"gui.instance.detached",
		"gui.instance.name.placeholder",
		"gui.instance.name.accessible_label",
		"gui.instance.list.button",
		"gui.instance.new.button",
		"gui.instance.switch.button",
		"gui.instance.close.button",
		"gui.instance.detach.button",
	}
	for _, language := range i18n.Languages() {
		locale, err := i18n.Load(language.Code)
		if err != nil {
			t.Fatalf("load %s locale: %v", language.Code, err)
		}
		for _, key := range keys {
			message, exists := locale.Messages[key]
			if !exists || strings.TrimSpace(message) == "" || message == key {
				t.Errorf("%s locale is missing GUI translation %q", language.Code, key)
			}
		}
	}
}

func TestGUIFormattedTranslationsReplaceNamedValues(t *testing.T) {
	for _, language := range i18n.Languages() {
		locale, err := i18n.Load(language.Code)
		if err != nil {
			t.Fatalf("load %s locale: %v", language.Code, err)
		}
		for _, test := range []struct {
			key    string
			values map[string]string
		}{
			{"gui.instance.started", map[string]string{"name": "build"}},
			{"gui.instance.list.item", map[string]string{"name": "build", "surface": "cli", "title": "Build", "state": "running"}},
			{"gui.approval.review_proposed", map[string]string{"path": "main.go", "before": "old", "proposed": "new"}},
		} {
			message := i18n.TranslateFormat(locale, test.key, test.values)
			if strings.Contains(message, "{") {
				t.Errorf("%s translation %q left a named value unresolved: %q", language.Code, test.key, message)
			}
		}
	}
}

func TestResolveGUIDarkMode(t *testing.T) {
	for _, test := range []struct {
		name       string
		systemDark bool
		wantDark   bool
	}{
		{name: "dark", systemDark: false, wantDark: true},
		{name: "light", systemDark: true, wantDark: false},
		{name: "system", systemDark: true, wantDark: true},
		{name: "system", systemDark: false, wantDark: false},
		{name: "invalid", systemDark: false, wantDark: true},
	} {
		if got := resolveGUIDarkMode(test.name, test.systemDark); got != test.wantDark {
			t.Errorf("resolveGUIDarkMode(%q, %t) = %t, want %t", test.name, test.systemDark, got, test.wantDark)
		}
	}
}

func TestApprovalBrokerRequiresExplicitResolution(t *testing.T) {
	broker := NewApprovalBroker()
	defer broker.Close()
	result := make(chan bool, 1)
	go func() {
		result <- broker.Approve(app.FileChange{Path: "main.go", Content: []byte("proposed")}, []byte("current"))
	}()
	request := <-broker.Requests()
	if request.Change.Path != "main.go" || string(request.Before) != "current" {
		t.Fatalf("approval request = %+v", request)
	}
	select {
	case <-result:
		t.Fatal("approval returned before an explicit decision")
	default:
	}
	request.Resolve(false)
	if approved := <-result; approved {
		t.Fatal("decline was returned as approval")
	}
}
