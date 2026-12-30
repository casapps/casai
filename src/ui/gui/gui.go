//go:build gui && (linux || darwin || windows)

package gui

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gogpu/gogpu"
	"github.com/gogpu/ui/app"
	"github.com/gogpu/ui/core/button"
	"github.com/gogpu/ui/core/scrollview"
	"github.com/gogpu/ui/core/textfield"
	"github.com/gogpu/ui/desktop"
	"github.com/gogpu/ui/primitives"
	"github.com/gogpu/ui/state"
	"github.com/gogpu/ui/theme/material3"
	"github.com/gogpu/ui/widget"

	appcore "github.com/casapps/casai/src/app"
	"github.com/casapps/casai/src/common/display"
	"github.com/casapps/casai/src/common/i18n"
	"github.com/casapps/casai/src/common/license"
	"github.com/casapps/casai/src/support"
	"github.com/casapps/casai/src/ui/tui"
)

func IsGUICompiled() bool { return true }

func IsGUIAvailable() bool {
	environment := display.DetectDisplayEnv()
	return environment.HasDisplay && !environment.IsSSH && !environment.IsMosh
}

func LaunchGUI(ctx context.Context, conversation tui.Conversation, themeName string, approval *ApprovalBroker, openWorkspace tui.WorkspaceOpener, initialPath, languageCode string, instanceManagers ...*appcore.LocalInstances) error {
	locale, err := i18n.Load(languageCode)
	if err != nil {
		return fmt.Errorf("load GUI locale: %w", err)
	}
	if conversation == nil && openWorkspace == nil {
		return errors.New(locale.Text("gui.error.agent_not_configured"))
	}
	if !IsGUIAvailable() {
		return display.ErrGUIUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	guiText := func(key string) string { return locale.Text("gui." + key) }
	guiFormat := func(key string, values map[string]string) string {
		return i18n.TranslateFormat(locale, "gui."+key, values)
	}

	seed := widget.Hex(0x6750A4)
	activeDark := resolveGUIDarkMode(themeName, true)
	materialTheme := guiTheme(seed, activeDark)
	window := gogpu.NewApp(gogpu.DefaultConfig().WithTitle("casai").WithSize(1000, 720))
	transcript := state.NewSignal(locale.Text("page.home.lead"))
	input := state.NewSignal("")
	workspacePath := state.NewSignal(initialPath)
	workspaceError := state.NewSignal("")
	workspaceSelected := state.NewSignal(openWorkspace == nil)
	approvalStatus := state.NewSignal("")
	instanceName := state.NewSignal("")
	instanceStatus := state.NewSignal("")
	var instances *appcore.LocalInstances
	if len(instanceManagers) > 0 {
		instances = instanceManagers[0]
	}
	var transcriptMu sync.Mutex
	var approvalMu sync.Mutex
	var activeApproval *ApprovalRequest
	var workspaceCloser interface{ Close() error }
	var activeAttachment *appcore.InstanceAttachment
	var resetRoot func()
	showLicenses := false
	appendTranscript := func(entry string) {
		transcriptMu.Lock()
		defer transcriptMu.Unlock()
		transcript.Set(transcript.Get() + "\n\n" + entry)
	}
	if approval != nil {
		go func() {
			for {
				select {
				case request := <-approval.Requests():
					approvalMu.Lock()
					activeApproval = request
					approvalMu.Unlock()
					approvalStatus.Set(guiFormat("approval.review_proposed", map[string]string{
						"path":     request.Change.Path,
						"before":   string(request.Before),
						"proposed": string(request.Change.Content),
					}))
				case <-approval.Done():
					return
				}
			}
		}()
		defer approval.Close()
	}
	defer func() {
		if workspaceCloser != nil {
			_ = workspaceCloser.Close()
		}
		if activeAttachment != nil {
			_ = activeAttachment.Detach(context.Background())
		}
	}()
	buildContent := func(currentTheme *material3.Theme) *primitives.BoxWidget {
		licenseButton := button.New(button.Text(guiText("about.licenses.open")), button.PainterOpt(material3.ButtonPainter{Theme: currentTheme}), button.VariantOpt(button.Outlined), button.OnClick(func() {
			showLicenses = true
			if resetRoot != nil {
				resetRoot()
			}
		}))
		if showLicenses {
			content, readErr := license.Read()
			if readErr != nil {
				content = []byte(readErr.Error())
			}
			return primitives.Box(
				primitives.Text(guiText("about.licenses.title")).FontSize(28).Bold(),
				primitives.Text(guiFormat("about.licenses.metadata", map[string]string{"version": support.Version, "commit": support.CommitID, "built": support.BuildDate})),
				primitives.Box(scrollview.New(primitives.Text(string(content)))).Height(560).Padding(16).Rounded(10).Background(currentTheme.Colors.SurfaceVariant),
				button.New(button.Text(guiText("about.licenses.back")), button.PainterOpt(material3.ButtonPainter{Theme: currentTheme}), button.VariantOpt(button.Outlined), button.OnClick(func() {
					showLicenses = false
					if resetRoot != nil {
						resetRoot()
					}
				})),
			).Padding(24).Gap(16).Background(currentTheme.Colors.Background)
		}
		if !workspaceSelected.Get() {
			pathField := textfield.New(
				textfield.Placeholder(guiText("workspace.path.placeholder")),
				textfield.ValueSignal(workspacePath),
				textfield.A11yLabel(guiText("workspace.path.accessible_label")),
			)
			selectButton := button.New(
				button.Text(guiText("workspace.open.button")),
				button.A11yHint(guiText("workspace.open.accessible_hint")),
				button.PainterOpt(material3.ButtonPainter{Theme: currentTheme}),
				button.VariantOpt(button.Filled),
				button.OnClick(func() {
					path := strings.TrimSpace(workspacePath.Get())
					if path == "" {
						workspaceError.Set(guiText("workspace.path.required"))
						return
					}
					opened, closer, err := openWorkspace(path)
					if err != nil {
						workspaceError.Set(guiFormat("workspace.open.failed", map[string]string{"error": err.Error()}))
						return
					}
					conversation = opened
					workspaceCloser = closer
					workspaceError.Set("")
					workspaceSelected.Set(true)
					if resetRoot != nil {
						resetRoot()
					}
				}),
			)
			return primitives.Box(
				primitives.Text(guiText("workspace.choose.title")).FontSize(28).Bold(),
				primitives.Text(guiText("workspace.choose.description")),
				licenseButton,
				pathField,
				selectButton,
				primitives.Text("").ContentSignal(workspaceError.AsReadonly()),
			).Padding(24).Gap(16).Background(currentTheme.Colors.Background)
		}
		field := textfield.New(
			textfield.Placeholder(guiText("chat.prompt.placeholder")),
			textfield.ValueSignal(input),
			textfield.A11yLabel(guiText("chat.prompt.accessible_label")),
			textfield.OnSubmit(func(raw string) {
				prompt := strings.TrimSpace(raw)
				if prompt == "" {
					return
				}
				input.Set("")
				if activeAttachment != nil {
					attachment := activeAttachment
					go func() {
						if err := attachment.Input(ctx, []byte(prompt+"\r")); err != nil {
							instanceStatus.Set(guiFormat("instance.input.failed", map[string]string{"error": err.Error()}))
						}
					}()
					return
				}
				appendTranscript(guiText("chat.transcript.you") + "\n" + prompt + "\n\n" + guiText("chat.working"))
				go func() {
					response, err := conversation.Send(ctx, prompt)
					if err != nil {
						appendTranscript(guiText("chat.request.failed"))
						return
					}
					appendTranscript("casai:\n" + response)
				}()
			}),
		)
		resolvePending := func(approved bool) {
			approvalMu.Lock()
			pending := activeApproval
			activeApproval = nil
			approvalMu.Unlock()
			if pending == nil {
				return
			}
			pending.Resolve(approved)
			approvalStatus.Set("")
			if approved {
				appendTranscript(guiText("approval.approved.status"))
			} else {
				appendTranscript(guiText("approval.declined.status"))
			}
		}
		buttonPainter := material3.ButtonPainter{Theme: currentTheme}
		approveButton := button.New(button.Text(guiText("approval.approve.button")), button.A11yHint(guiText("approval.approve.accessible_hint")), button.PainterOpt(buttonPainter), button.VariantOpt(button.Filled), button.DisabledFn(func() bool { approvalMu.Lock(); defer approvalMu.Unlock(); return activeApproval == nil }), button.OnClick(func() { resolvePending(true) }))
		declineButton := button.New(button.Text(guiText("approval.decline.button")), button.A11yHint(guiText("approval.decline.accessible_hint")), button.PainterOpt(buttonPainter), button.VariantOpt(button.Outlined), button.DisabledFn(func() bool { approvalMu.Lock(); defer approvalMu.Unlock(); return activeApproval == nil }), button.OnClick(func() { resolvePending(false) }))
		listInstances := func() {
			if instances == nil {
				instanceStatus.Set(guiText("instance.service.unavailable"))
				return
			}
			go func() {
				records, err := instances.List(ctx)
				if err != nil {
					instanceStatus.Set(guiFormat("instance.list.failed", map[string]string{"error": err.Error()}))
					return
				}
				if len(records) == 0 {
					instanceStatus.Set(guiText("instance.none_running"))
					return
				}
				lines := make([]string, 0, len(records))
				for _, record := range records {
					lines = append(lines, guiFormat("instance.list.item", map[string]string{
						"name":    record.Name,
						"surface": record.Surface,
						"title":   record.Title,
						"state":   record.State,
					}))
				}
				instanceStatus.Set(strings.Join(lines, "\n"))
			}()
		}
		createInstance := func() {
			if instances == nil {
				instanceStatus.Set(guiText("instance.service.unavailable"))
				return
			}
			go func() {
				record, err := instances.Create(ctx, nil)
				if err != nil {
					instanceStatus.Set(guiFormat("instance.create.failed", map[string]string{"error": err.Error()}))
					return
				}
				instanceStatus.Set(guiFormat("instance.started", map[string]string{"name": record.Name}))
			}()
		}
		closeInstance := func() {
			name := strings.TrimSpace(instanceName.Get())
			if instances == nil || name == "" {
				instanceStatus.Set(guiText("instance.name.required.close"))
				return
			}
			go func() {
				if err := instances.Close(ctx, name); err != nil {
					instanceStatus.Set(guiFormat("instance.close.failed", map[string]string{"error": err.Error()}))
					return
				}
				instanceStatus.Set(guiFormat("instance.closed", map[string]string{"name": name}))
			}()
		}
		switchInstance := func() {
			name := strings.TrimSpace(instanceName.Get())
			if instances == nil || name == "" {
				instanceStatus.Set(guiText("instance.name.required.switch"))
				return
			}
			go func() {
				attachment, err := instances.Attach(ctx, name, 24, 80)
				if err != nil {
					instanceStatus.Set(guiFormat("instance.attach.failed", map[string]string{"error": err.Error()}))
					return
				}
				activeAttachment = attachment
				instanceStatus.Set(guiFormat("instance.connected", map[string]string{"name": name}))
				for {
					output, err := attachment.NextOutput(ctx)
					if err != nil {
						instanceStatus.Set(guiFormat("instance.connection.closed", map[string]string{"error": err.Error()}))
						activeAttachment = nil
						return
					}
					if data, decodeErr := base64.StdEncoding.DecodeString(output.Data); decodeErr == nil && len(data) > 0 {
						appendTranscript(guiFormat("instance.transcript.remote", map[string]string{"name": name}) + "\n" + safeGUIText(string(data)))
					}
					if output.EOF {
						instanceStatus.Set(guiText("instance.exited"))
						activeAttachment = nil
						return
					}
				}
			}()
		}
		detachInstance := func() {
			if activeAttachment == nil {
				return
			}
			attachment := activeAttachment
			activeAttachment = nil
			go func() {
				if err := attachment.Detach(ctx); err != nil {
					instanceStatus.Set(guiFormat("instance.detach.failed", map[string]string{"error": err.Error()}))
					return
				}
				instanceStatus.Set(guiText("instance.detached"))
			}()
		}
		instanceField := textfield.New(textfield.Placeholder(guiText("instance.name.placeholder")), textfield.ValueSignal(instanceName), textfield.A11yLabel(guiText("instance.name.accessible_label")))
		instanceButtons := primitives.HBox(
			button.New(button.Text(guiText("instance.list.button")), button.PainterOpt(buttonPainter), button.VariantOpt(button.Outlined), button.OnClick(listInstances)),
			button.New(button.Text(guiText("instance.new.button")), button.PainterOpt(buttonPainter), button.VariantOpt(button.Filled), button.OnClick(createInstance)),
			button.New(button.Text(guiText("instance.switch.button")), button.PainterOpt(buttonPainter), button.VariantOpt(button.Tonal), button.OnClick(switchInstance)),
			button.New(button.Text(guiText("instance.close.button")), button.PainterOpt(buttonPainter), button.VariantOpt(button.Outlined), button.OnClick(closeInstance)),
			button.New(button.Text(guiText("instance.detach.button")), button.PainterOpt(buttonPainter), button.VariantOpt(button.Outlined), button.OnClick(detachInstance)),
		).Gap(8)
		return primitives.Box(
			primitives.Text("casai").FontSize(28).Bold(),
			primitives.Text(locale.Text("page.home.title")).FontSize(15),
			licenseButton,
			primitives.Box(scrollview.New(primitives.Text("").ContentSignal(transcript.AsReadonly()))).Height(480).Padding(16).Rounded(10).Background(currentTheme.Colors.SurfaceVariant),
			primitives.Text("").ContentSignal(approvalStatus.AsReadonly()),
			primitives.HBox(approveButton, declineButton).Gap(12),
			instanceField,
			instanceButtons,
			primitives.Text("").ContentSignal(instanceStatus.AsReadonly()),
			field,
		).Padding(24).Gap(16).Background(currentTheme.Colors.Background)
	}
	uiApp := app.New(
		app.WithWindowProvider(window),
		app.WithPlatformProvider(window),
		app.WithEventSource(window.EventSource()),
		app.WithTheme(materialTheme.AsTheme()),
	)
	resetRoot = func() { uiApp.SetRoot(buildContent(materialTheme)) }
	uiApp.SetRoot(buildContent(materialTheme))
	if strings.EqualFold(themeName, "system") {
		animation := window.StartAnimation()
		defer animation.Stop()
		var elapsed time.Duration
		window.OnUpdate(func(delta float64) {
			elapsed += time.Duration(delta * float64(time.Second))
			if elapsed < time.Second {
				return
			}
			elapsed = 0
			dark := window.DarkMode()
			if dark == activeDark {
				return
			}
			activeDark = dark
			materialTheme = guiTheme(seed, dark)
			uiApp.SetTheme(materialTheme.AsTheme())
			uiApp.SetRoot(buildContent(materialTheme))
		})
	}
	return desktop.Run(window, uiApp)
}

func guiTheme(seed widget.Color, dark bool) *material3.Theme {
	if dark {
		return material3.NewDark(seed)
	}
	return material3.New(seed)
}

func resolveGUIDarkMode(themeName string, systemDark bool) bool {
	switch strings.ToLower(strings.TrimSpace(themeName)) {
	case "light":
		return false
	case "system":
		return systemDark
	default:
		return true
	}
}

func safeGUIText(value string) string {
	return strings.Map(func(character rune) rune {
		if character == '\n' || character == '\t' || !unicode.IsControl(character) {
			return character
		}
		return '�'
	}, value)
}
