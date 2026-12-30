package tui

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"strings"
	"unicode"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/casapps/casai/src/app"
	"github.com/casapps/casai/src/common/license"
	"github.com/casapps/casai/src/common/terminal"
	"github.com/casapps/casai/src/common/theme"
	"github.com/casapps/casai/src/support"
)

type Conversation interface {
	Send(context.Context, string) (string, error)
}

type WorkspaceOpener func(string) (Conversation, io.Closer, error)

type message struct {
	role    string
	content string
	err     bool
}

type responseMsg struct {
	content string
	err     error
}

type Model struct {
	conversation      Conversation
	input             textinput.Model
	styles            TUIStyles
	messages          []message
	width             int
	height            int
	sizeMode          terminal.SizeMode
	layout            LayoutConfig
	scrollOffset      int
	showHelp          bool
	showLicenses      bool
	licenseOffset     int
	working           bool
	ctx               context.Context
	mouseEnabled      bool
	useUnicode        bool
	approval          *ApprovalBroker
	pendingApproval   *ApprovalRequest
	approvalOffset    int
	workspaceOpener   WorkspaceOpener
	workspacePath     textinput.Model
	choosingWorkspace bool
	workspaceError    string
	workspaceCloser   io.Closer
	instances         *app.LocalInstances
	instanceRecords   []app.SocketRecord
	instanceIndex     int
	showInstances     bool
	instanceLoading   bool
	instanceError     string
	attachment        *app.InstanceAttachment
}

type Options struct {
	Mouse           bool
	Unicode         bool
	Approval        *ApprovalBroker
	WorkspaceOpener WorkspaceOpener
	WorkspacePath   string
	Instances       *app.LocalInstances
}

func NewModel(ctx context.Context, conversation Conversation, themeName string) Model {
	return NewModelWithOptions(ctx, conversation, themeName, Options{Mouse: true, Unicode: true})
}

func NewModelWithOptions(ctx context.Context, conversation Conversation, themeName string, options Options) Model {
	if ctx == nil {
		ctx = context.Background()
	}
	input := textinput.New()
	input.Placeholder = "Ask casai to inspect or change this project"
	input.Prompt = "> "
	input.Focus()
	workspacePath := textinput.New()
	size := terminal.NewTerminalSize(80, 24)
	workspacePath.Placeholder = "Path to the repository"
	workspacePath.Prompt = "Repository: "
	workspacePath.SetValue(options.WorkspacePath)
	workspacePath.SetWidth(size.Cols - 4)
	workspacePath.Focus()

	model := Model{
		conversation: conversation,
		input:        input,
		styles:       StylesFromTerminalPalette(theme.TerminalPaletteFor(themeName, os.Getenv("COLORFGBG"))),
		messages: []message{{
			role:    "assistant",
			content: "Describe a coding task. The assistant will use the configured model and project tools.",
		}},
		width:             size.Cols,
		height:            size.Rows,
		sizeMode:          size.Mode,
		layout:            GetLayoutConfig(size.Mode),
		ctx:               ctx,
		mouseEnabled:      options.Mouse,
		useUnicode:        options.Unicode,
		approval:          options.Approval,
		workspaceOpener:   options.WorkspaceOpener,
		workspacePath:     workspacePath,
		choosingWorkspace: options.WorkspaceOpener != nil,
		instances:         options.Instances,
	}
	model.input.SetWidth(size.Cols - 4)
	return model
}

func Run(ctx context.Context, conversation Conversation, themeName string) error {
	return RunWithOptions(ctx, conversation, themeName, Options{Mouse: true, Unicode: true})
}

func RunWithOptions(ctx context.Context, conversation Conversation, themeName string, options Options) error {
	if conversation == nil && options.WorkspaceOpener == nil {
		return errors.New("coding agent is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	program := tea.NewProgram(NewModelWithOptions(ctx, conversation, themeName, options))
	model, err := program.Run()
	if final, ok := model.(Model); ok && final.workspaceCloser != nil {
		if closeErr := final.workspaceCloser.Close(); err == nil {
			err = closeErr
		}
	}
	if final, ok := model.(Model); ok && final.attachment != nil {
		if closeErr := final.attachment.Detach(context.Background()); err == nil {
			err = closeErr
		}
	}
	return err
}

func (m Model) Init() tea.Cmd {
	commands := []tea.Cmd{textinput.Blink}
	if command := m.waitForApproval(); command != nil {
		commands = append(commands, command)
	}
	return tea.Batch(commands...)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = max(msg.Width, 1)
		m.height = max(msg.Height, 1)
		m.sizeMode = terminal.CalculateSizeMode(m.width, m.height)
		m.layout = GetLayoutConfig(m.sizeMode)
		m.input.SetWidth(max(m.width-4, 1))
		m.scrollToBottom()
		return m, nil
	case responseMsg:
		m.working = false
		if msg.err != nil {
			m.messages = append(m.messages, message{role: "error", content: msg.err.Error(), err: true})
		} else {
			m.messages = append(m.messages, message{role: "assistant", content: msg.content})
		}
		m.scrollToBottom()
		return m, nil
	case instanceListMsg:
		m.instanceLoading = false
		m.instanceError = ""
		if msg.err != nil {
			m.instanceError = msg.err.Error()
			return m, nil
		}
		m.instanceRecords = msg.records
		if m.instanceIndex >= len(m.instanceRecords) {
			m.instanceIndex = max(len(m.instanceRecords)-1, 0)
		}
		return m, nil
	case instanceActionMsg:
		m.instanceLoading = false
		if msg.err != nil {
			m.instanceError = msg.err.Error()
			return m, nil
		}
		m.instanceError = msg.message
		if msg.refresh && m.instances != nil {
			return m, m.loadInstances()
		}
		return m, nil
	case instanceAttachMsg:
		m.instanceLoading = false
		if msg.err != nil {
			m.instanceError = msg.err.Error()
			return m, nil
		}
		m.attachment = msg.attachment
		m.showInstances = false
		m.messages = append(m.messages, message{role: "assistant", content: "Attached to instance " + msg.name + ". Enter a line to send it to the remote terminal; Esc detaches."})
		return m, m.waitInstanceOutput()
	case instanceOutputMsg:
		if msg.err != nil {
			m.messages = append(m.messages, message{role: "error", content: "Instance connection closed: " + msg.err.Error(), err: true})
			m.attachment = nil
			return m, nil
		}
		if content, err := base64.StdEncoding.DecodeString(msg.output.Data); err == nil && len(content) > 0 {
			m.messages = append(m.messages, message{role: "assistant", content: safeTerminalText(string(content))})
			m.scrollToBottom()
		}
		if msg.output.EOF {
			m.attachment = nil
			return m, nil
		}
		return m, m.waitInstanceOutput()
	case workspaceResultMsg:
		if msg.err != nil {
			m.workspaceError = msg.err.Error()
			return m, nil
		}
		m.conversation = msg.conversation
		m.workspaceCloser = msg.closer
		m.choosingWorkspace = false
		m.workspaceError = ""
		m.input.Focus()
		return m, nil
	case approvalMsg:
		m.pendingApproval = msg.request
		m.approvalOffset = 0
		return m, nil
	case tea.KeyPressMsg:
		if m.choosingWorkspace {
			if msg.String() == "ctrl+c" || msg.String() == "esc" {
				return m, tea.Quit
			}
			if msg.String() == "enter" || msg.String() == "return" {
				path := strings.TrimSpace(m.workspacePath.Value())
				if path == "" {
					m.workspaceError = "Enter a repository directory to continue."
					return m, nil
				}
				opener := m.workspaceOpener
				return m, func() tea.Msg {
					conversation, closer, err := opener(path)
					return workspaceResultMsg{conversation: conversation, closer: closer, err: err}
				}
			}
			var command tea.Cmd
			m.workspacePath, command = m.workspacePath.Update(msg)
			return m, command
		}
		if m.pendingApproval != nil {
			switch msg.String() {
			case "y":
				return m.resolveApproval(true)
			case "n", "esc":
				return m.resolveApproval(false)
			case "ctrl+c":
				m.pendingApproval.Resolve(false)
				return m, tea.Quit
			case "up", "k":
				m.approvalOffset = max(0, m.approvalOffset-1)
				return m, nil
			case "down", "j":
				m.approvalOffset = min(m.approvalMaxOffset(), m.approvalOffset+1)
				return m, nil
			case "pgup":
				m.approvalOffset = max(0, m.approvalOffset-m.pageSize())
				return m, nil
			case "pgdown":
				m.approvalOffset = min(m.approvalMaxOffset(), m.approvalOffset+m.pageSize())
				return m, nil
			default:
				return m, nil
			}
		}
		if m.showInstances {
			switch msg.String() {
			case "esc", "i":
				m.showInstances = false
				return m, nil
			case "up", "k":
				m.instanceIndex = max(0, m.instanceIndex-1)
				return m, nil
			case "down", "j":
				m.instanceIndex = min(max(len(m.instanceRecords)-1, 0), m.instanceIndex+1)
				return m, nil
			case "r":
				m.instanceLoading = true
				return m, m.loadInstances()
			case "n":
				return m, m.createInstance()
			case "x":
				return m, m.closeSelectedInstance()
			case "enter", "return":
				return m, m.attachSelectedInstance()
			default:
				return m, nil
			}
		}
		if m.showLicenses {
			switch msg.String() {
			case "esc", "l":
				m.showLicenses = false
				m.licenseOffset = 0
				return m, nil
			case "up", "k":
				m.licenseOffset = max(0, m.licenseOffset-1)
				return m, nil
			case "down", "j":
				m.licenseOffset = min(m.licenseMaxOffset(), m.licenseOffset+1)
				return m, nil
			case "pgup":
				m.licenseOffset = max(0, m.licenseOffset-m.pageSize())
				return m, nil
			case "pgdown":
				m.licenseOffset = min(m.licenseMaxOffset(), m.licenseOffset+m.pageSize())
				return m, nil
			default:
				return m, nil
			}
		}
		if m.attachment != nil {
			switch msg.String() {
			case "esc":
				attachment := m.attachment
				m.attachment = nil
				return m, func() tea.Msg {
					return instanceActionMsg{message: "Detached from the instance.", err: attachment.Detach(m.ctx)}
				}
			case "enter", "return":
				return m, m.sendInstanceInput()
			case "ctrl+c", "q":
				attachment := m.attachment
				m.attachment = nil
				return m, func() tea.Msg {
					return instanceActionMsg{message: "Detached from the instance.", err: attachment.Detach(m.ctx)}
				}
			}
		}
		switch msg.String() {
		case "ctrl+c", "esc":
			return m, tea.Quit
		case "q":
			if strings.TrimSpace(m.input.Value()) == "" {
				return m, tea.Quit
			}
		case "?":
			m.showHelp = !m.showHelp
			return m, nil
		case "l":
			m.showLicenses = true
			m.licenseOffset = 0
			return m, nil
		case "i":
			m.showInstances = true
			m.instanceLoading = true
			return m, m.loadInstances()
		case "up", "k":
			if m.scrollOffset > 0 {
				m.scrollOffset--
			}
			return m, nil
		case "down", "j":
			m.scrollOffset = min(m.maxScrollOffset(), m.scrollOffset+1)
			return m, nil
		case "pgup":
			m.scrollOffset = max(0, m.scrollOffset-m.pageSize())
			return m, nil
		case "pgdown":
			m.scrollOffset = min(m.maxScrollOffset(), m.scrollOffset+m.pageSize())
			return m, nil
		case "enter", "return":
			command := m.submit()
			return m, command
		}
	}

	var command tea.Cmd
	m.input, command = m.input.Update(msg)
	return m, command
}

func (m Model) View() tea.View {
	if m.choosingWorkspace {
		lines := []string{m.styles.Title.Render("Choose a repository"), "", "Enter the directory casai may inspect and change. It can act only within this directory.", m.workspacePath.View()}
		if m.workspaceError != "" {
			lines = append(lines, m.styles.Error.Render(m.workspaceError))
		}
		lines = append(lines, "", "Enter: open repository    Esc: quit")
		return m.newView(strings.Join(lines, "\n"))
	}
	if m.pendingApproval != nil {
		return m.newView(m.renderApproval())
	}
	if m.showHelp {
		return m.newView(m.renderHelp())
	}
	if m.showLicenses {
		return m.newView(m.renderLicenses())
	}
	if m.showInstances {
		return m.newView(m.renderInstances())
	}

	contentWidth := max(m.width-4, 1)
	var lines []string
	if m.layout.ShowHeader {
		separator := " · "
		if !m.useUnicode {
			separator = " - "
		}
		lines = append(lines, m.styles.Title.Render("casai"+separator+"coding assistant"), "")
	}
	transcript := m.transcriptLines(contentWidth)
	visibleHeight := max(m.height-5, 1)
	start := min(m.scrollOffset, max(len(transcript)-visibleHeight, 0))
	end := min(start+visibleHeight, len(transcript))
	if start < end {
		lines = append(lines, transcript[start:end]...)
	}
	for len(lines) < max(m.height-3, 1) {
		lines = append(lines, "")
	}
	if m.attachment != nil {
		lines = append(lines, m.styles.Muted.Render("Remote instance attached · Enter sends a line · Esc detaches"), m.input.View())
	} else if m.working {
		lines = append(lines, m.styles.Muted.Render("Thinking…"))
	} else {
		lines = append(lines, m.input.View())
	}
	if m.layout.ShowFooter {
		lines = append(lines, m.styles.Muted.Render(m.helpLine()))
	}
	return m.newView(strings.Join(lines, "\n"))
}

type workspaceResultMsg struct {
	conversation Conversation
	closer       io.Closer
	err          error
}

type instanceListMsg struct {
	records []app.SocketRecord
	err     error
}
type instanceActionMsg struct {
	message string
	err     error
	refresh bool
}
type instanceAttachMsg struct {
	name       string
	attachment *app.InstanceAttachment
	err        error
}
type instanceOutputMsg struct {
	output app.InstanceOutput
	err    error
}

func (m Model) renderInstances() string {
	lines := []string{m.styles.Title.Render("Running instances"), ""}
	if m.instanceLoading {
		lines = append(lines, "Loading instance list…")
	}
	if len(m.instanceRecords) == 0 && !m.instanceLoading {
		lines = append(lines, "No instances are running.")
	}
	for index, record := range m.instanceRecords {
		prefix := "  "
		if index == m.instanceIndex {
			prefix = "> "
		}
		lines = append(lines, prefix+safeTerminalText(record.Name)+" · "+safeTerminalText(record.Surface)+" · "+safeTerminalText(record.Title)+" · "+record.State)
	}
	if m.instanceError != "" {
		lines = append(lines, "", m.styles.Error.Render(safeTerminalText(m.instanceError)))
	}
	lines = append(lines, "", "Enter: switch  n: new instance  x: close  r: refresh  Esc/i: return")
	return strings.Join(lines, "\n")
}

func (m Model) loadInstances() tea.Cmd {
	if m.instances == nil {
		return func() tea.Msg { return instanceListMsg{err: errors.New("local instance service is unavailable")} }
	}
	return func() tea.Msg {
		records, err := m.instances.List(m.ctx)
		return instanceListMsg{records: records, err: err}
	}
}

func (m Model) createInstance() tea.Cmd {
	if m.instances == nil {
		return func() tea.Msg { return instanceActionMsg{err: errors.New("local instance service is unavailable")} }
	}
	return func() tea.Msg {
		_, err := m.instances.Create(m.ctx, nil)
		return instanceActionMsg{message: "Instance creation requested.", err: err, refresh: err == nil}
	}
}

func (m Model) closeSelectedInstance() tea.Cmd {
	if m.instances == nil || len(m.instanceRecords) == 0 {
		return func() tea.Msg { return instanceActionMsg{err: errors.New("select a running instance first")} }
	}
	name := m.instanceRecords[m.instanceIndex].Name
	return func() tea.Msg {
		err := m.instances.Close(m.ctx, name)
		return instanceActionMsg{message: "Instance closed.", err: err, refresh: err == nil}
	}
}

func (m Model) attachSelectedInstance() tea.Cmd {
	if m.instances == nil || len(m.instanceRecords) == 0 {
		return func() tea.Msg { return instanceAttachMsg{err: errors.New("select a running instance first")} }
	}
	record := m.instanceRecords[m.instanceIndex]
	return func() tea.Msg {
		attachment, err := m.instances.Attach(m.ctx, record.Name, m.height, m.width)
		return instanceAttachMsg{name: record.Name, attachment: attachment, err: err}
	}
}

func (m Model) waitInstanceOutput() tea.Cmd {
	attachment := m.attachment
	if attachment == nil {
		return nil
	}
	return func() tea.Msg {
		output, err := attachment.NextOutput(m.ctx)
		return instanceOutputMsg{output: output, err: err}
	}
}

func (m *Model) sendInstanceInput() tea.Cmd {
	if m.attachment == nil {
		return nil
	}
	data := []byte(m.input.Value() + "\r")
	m.input.SetValue("")
	attachment := m.attachment
	return func() tea.Msg { return instanceActionMsg{err: attachment.Input(m.ctx, data)} }
}

type approvalMsg struct{ request *ApprovalRequest }

func (m Model) waitForApproval() tea.Cmd {
	if m.approval == nil {
		return nil
	}
	return func() tea.Msg {
		select {
		case request := <-m.approval.Requests():
			return approvalMsg{request: request}
		case <-m.approval.Done():
			return nil
		}
	}
}

func (m Model) resolveApproval(approved bool) (tea.Model, tea.Cmd) {
	m.pendingApproval.Resolve(approved)
	m.pendingApproval = nil
	m.approvalOffset = 0
	return m, m.waitForApproval()
}

func (m Model) renderApproval() string {
	request := m.pendingApproval
	lines := []string{
		m.styles.Title.Render("Review proposed file change"),
		"",
		"Path: " + safeTerminalText(request.Change.Path),
		"Current and proposed contents are shown below.",
		"Approval applies the change only after the provider finishes successfully.",
		"",
		m.styles.Warning.Render("--- current ---"),
	}
	lines = append(lines, m.wrapApproval(string(request.Before))...)
	lines = append(lines, "", m.styles.Success.Render("--- proposed ---"))
	lines = append(lines, m.wrapApproval(string(request.Change.Content))...)
	visible := max(m.height-8, 1)
	start := min(m.approvalOffset, max(len(lines)-visible, 0))
	end := min(start+visible, len(lines))
	body := strings.Join(lines[start:end], "\n")
	return body + "\n\n" + m.styles.Title.Render("Apply? y: approve   n/Esc: decline   ↑/↓: review")
}

func (m Model) wrapApproval(content string) []string {
	width := max(m.width-4, 1)
	content = safeTerminalText(content)
	if content == "" {
		return []string{"(empty file)"}
	}
	wrapped := lipgloss.Wrap(content, width, "")
	return strings.Split(wrapped, "\n")
}

func safeTerminalText(value string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			return r
		}
		return '�'
	}, value)
}

func (m Model) approvalMaxOffset() int {
	if m.pendingApproval == nil {
		return 0
	}
	lines := 9 + len(m.wrapApproval(string(m.pendingApproval.Before))) + len(m.wrapApproval(string(m.pendingApproval.Change.Content)))
	return max(lines-max(m.height-8, 1), 0)
}

func (m Model) newView(content string) tea.View {
	view := tea.NewView(content)
	if m.mouseEnabled {
		view.MouseMode = tea.MouseModeCellMotion
	}
	return view
}

func (m *Model) submit() tea.Cmd {
	if m.working {
		return nil
	}
	prompt := strings.TrimSpace(m.input.Value())
	if prompt == "" {
		return nil
	}
	m.messages = append(m.messages, message{role: "user", content: prompt})
	m.input.SetValue("")
	m.working = true
	m.scrollToBottom()
	conversation := m.conversation
	ctx := m.ctx
	return func() tea.Msg {
		answer, err := conversation.Send(ctx, prompt)
		return responseMsg{content: answer, err: err}
	}
}

func (m Model) transcriptLines(width int) []string {
	var lines []string
	for _, item := range m.messages {
		role := strings.ToUpper(item.role)
		style := m.styles.Assistant
		if item.role == "user" {
			style = m.styles.User
		} else if item.err {
			style = m.styles.Error
		}
		lines = append(lines, style.Render(role)+":")
		wrapped := strings.Split(lipgloss.Wrap(safeTerminalText(item.content), max(width-2, 1), ""), "\n")
		for _, line := range wrapped {
			lines = append(lines, "  "+line)
		}
		lines = append(lines, "")
	}
	return lines
}

func (m Model) renderHelp() string {
	return strings.Join([]string{
		m.styles.Title.Render("casai help"),
		"",
		"Enter  send message",
		"↑/k   scroll up",
		"↓/j   scroll down",
		"?     close this help",
		"l     open source licenses / credits",
		"q     quit when the prompt is empty",
		"Esc   quit",
		"",
		m.helpLine(),
	}, "\n")
}

func (m Model) renderLicenses() string {
	content, err := license.Read()
	if err != nil {
		return m.styles.Error.Render("Could not read embedded open source licenses: " + err.Error())
	}
	lines := strings.Split(string(content), "\n")
	visible := max(m.height-4, 1)
	start := min(m.licenseOffset, max(len(lines)-visible, 0))
	end := min(start+visible, len(lines))
	header := m.styles.Title.Render("Open Source Licenses · l or Esc to close")
	metadata := "Version: " + support.Version + " · Commit: " + support.CommitID + " · Built: " + support.BuildDate
	return strings.Join(append([]string{header, metadata}, lines[start:end]...), "\n")
}

func (m Model) licenseMaxOffset() int {
	content, err := license.Read()
	if err != nil {
		return m.licenseOffset
	}
	return max(len(strings.Split(string(content), "\n"))-max(m.height-4, 1), 0)
}

func (m Model) helpLine() string {
	if m.sizeMode <= terminal.SizeModeMinimal {
		return "?:help l:licenses/credits q:quit"
	}
	if m.sizeMode == terminal.SizeModeCompact {
		if m.useUnicode {
			return "↑↓/jk:scroll  enter:send  ?:help  l:licenses/credits  q:quit"
		}
		return "j/k:scroll  enter:send  ?:help  l:licenses/credits  q:quit"
	}
	if m.useUnicode {
		return "↑/↓ or j/k: scroll  Enter: send  ?: help  l: licenses/credits  q: quit"
	}
	return "j/k: scroll  Enter: send  ?: help  l: licenses/credits  q: quit"
}

func (m Model) pageSize() int { return max(m.height-5, 1) }

func (m Model) maxScrollOffset() int {
	return max(len(m.transcriptLines(max(m.width-4, 1)))-m.pageSize(), 0)
}

func (m *Model) scrollToBottom() { m.scrollOffset = m.maxScrollOffset() }
