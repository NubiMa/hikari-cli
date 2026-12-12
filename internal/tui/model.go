// Package tui implements the Hikari interactive terminal UI using Bubble Tea.
package tui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/NubiMa/hikari-cli/internal/app"
	"github.com/NubiMa/hikari-cli/internal/config"
	"github.com/NubiMa/hikari-cli/internal/provider"
	"github.com/NubiMa/hikari-cli/internal/session"
	"github.com/NubiMa/hikari-cli/internal/stream"
	"github.com/NubiMa/hikari-cli/internal/tui/commands"
	"github.com/NubiMa/hikari-cli/internal/tui/components"
	"github.com/NubiMa/hikari-cli/internal/tui/styles"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// ---------------------------------------------------------------------------
// View modes
// ---------------------------------------------------------------------------

type viewMode int

const (
	modeChat viewMode = iota
	modeProviderSelector
	modePersonaSelector
	modeModelSelector
	modeSessionSelector
	modeSessionManager
	modeHistoryBrowser
	modeThemeSelector
	modeHelp
	modeStatus
)

// ---------------------------------------------------------------------------
// Root Model
// ---------------------------------------------------------------------------

// Model is the root Bubble Tea model for the Hikari TUI.
type Model struct {
	app     *app.App
	session *session.Session

	// Layout
	width       int
	height      int
	showSidebar bool

	// Components
	chatView       components.ChatView
	input          components.InputModel
	selector       components.Selector
	sessionMgr     components.SessionManager
	historyBrowser components.HistoryBrowser

	// State
	mode        viewMode
	connected   bool
	statusMsg   string
	isError     bool
	eventCancel context.CancelFunc // cancels the current streaming request

	// Streaming
	eventCh     <-chan provider.Event
	isStreaming bool
}

// New creates a new TUI Model. Call Start() to run it.
func New(a *app.App) (*Model, error) {
	sess, err := a.NewSession()
	if err != nil {
		return nil, fmt.Errorf("creating session: %w", err)
	}

	// Load ASCII banner
	asciiName := "default"
	if a.Config != nil && a.Config.UI.ASCII != "" {
		asciiName = a.Config.UI.ASCII
	}
	asciiBanner := a.Themes.LoadASCII(asciiName, "")

	activePersona := a.Personas.Active()

	m := &Model{
		app:         a,
		session:     sess,
		input:       components.NewInputModel(),
		mode:        modeChat,
		showSidebar: true,
		chatView: components.ChatView{
			AsciiBanner:   asciiBanner,
			ActivePersona: activePersona.Name,
		},
	}

	return m, nil
}

// Start runs the Bubble Tea program.
func Start(a *app.App) error {
	m, err := New(a)
	if err != nil {
		return err
	}

	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion())
	_, err = p.Run()
	return err
}

// ---------------------------------------------------------------------------
// Init
// ---------------------------------------------------------------------------

func (m Model) Init() tea.Cmd {
	persona := m.app.Personas.Active()

	// Show greeting if persona has one
	if persona.Greeting != "" {
		m.chatView.AddMessage(provider.RoleAssistant, persona.Name, persona.Greeting)
	}

	return tea.Batch(
		m.input.Init(),
		connectCmd(m.app),
	)
}

// connectCmd attempts to connect the active provider in the background.
func connectCmd(a *app.App) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := a.ConnectActive(ctx)
		return connectedMsg{err: err}
	}
}

type connectedMsg struct{ err error }

// streamReadyMsg is sent once a Chat() call succeeds and carries the event
// channel back to Update() so it can be stored on the real Model value.
// This is necessary because handleSubmit runs inside a tea.Cmd closure where
// mutations to m are invisible to Bubble Tea.
type streamReadyMsg struct{ ch <-chan provider.Event }

// ---------------------------------------------------------------------------
// Update
// ---------------------------------------------------------------------------

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {

	// -- Window resize --
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.input.SetWidth(msg.Width)
		m.selector.Width = msg.Width
		m.selector.Height = msg.Height
		m.sessionMgr.Width = msg.Width
		m.sessionMgr.Height = msg.Height
		m.historyBrowser.Width = msg.Width
		m.historyBrowser.Height = msg.Height
		m.syncChatSize()
		return m, nil

	// -- Modal loaders --
	case sessionEntriesLoadedMsg:
		m.sessionMgr = components.NewSessionManager(msg.entries, m.session.ID, m.width, m.height)
		m.mode = modeSessionManager
		return m, nil

	case historyLoadedMsg:
		m.historyBrowser = components.NewHistoryBrowser(msg.entries, m.session.ID, m.app.Sessions.Load, m.width, m.height)
		m.mode = modeHistoryBrowser
		return m, nil

	case modelsLoadedMsg:
		m.selector = components.Selector{
			Title:   "Select Model",
			Context: "model",
			Items:   msg.items,
			Width:   m.width,
			Height:  m.height,
		}
		m.mode = modeModelSelector
		return m, nil

	// -- Session Manager events --
	case components.SessionSwitchMsg:
		m.mode = modeChat
		if err := m.resumeSession(msg.ID); err != nil {
			m.statusMsg = "Failed to switch session: " + sanitiseError(err)
			m.isError = true
		}
		return m, nil

	case components.SessionNewMsg:
		m.mode = modeChat
		return m.homeSession()

	case components.SessionRenameMsg:
		if err := m.app.Sessions.Rename(msg.ID, msg.NewTitle); err != nil {
			m.statusMsg = "Failed to rename: " + sanitiseError(err)
			m.isError = true
			return m, nil
		}
		if m.session.ID == msg.ID {
			m.session.Title = msg.NewTitle
		}
		m.statusMsg = fmt.Sprintf("Renamed session to %q", msg.NewTitle)
		return m, nil

	case components.SessionDeleteMsg:
		if err := m.app.Sessions.Delete(msg.ID); err != nil {
			m.statusMsg = "Failed to delete: " + sanitiseError(err)
			m.isError = true
			return m, nil
		}
		if m.session.ID == msg.ID {
			return m.homeSession()
		}
		m.statusMsg = "Session deleted"
		return m, nil

	case components.SessionManagerCloseMsg:
		m.mode = modeChat
		m.statusMsg = ""
		return m, nil

	// -- History Browser events --
	case components.HistoryResumeMsg:
		m.mode = modeChat
		if err := m.resumeSession(msg.ID); err != nil {
			m.statusMsg = "Failed to resume session: " + sanitiseError(err)
			m.isError = true
		}
		return m, nil

	case components.HistoryExportMsg:
		exportDir := filepath.Join(config.Dir(), "exports")
		exportPath := filepath.Join(exportDir, fmt.Sprintf("session-%s.md", msg.ID))
		if err := m.app.Sessions.ExportMarkdown(msg.ID, exportPath); err != nil {
			m.statusMsg = "Failed to export: " + sanitiseError(err)
			m.isError = true
			return m, nil
		}
		m.statusMsg = fmt.Sprintf("Exported transcript to %s", exportPath)
		return m, nil

	case components.HistoryBrowserCloseMsg:
		m.mode = modeChat
		m.statusMsg = ""
		return m, nil

	// -- Provider connection result --
	case connectedMsg:
		if msg.err != nil {
			m.connected = false
			m.statusMsg = "Provider unavailable: " + sanitiseError(msg.err)
			m.isError = true
		} else {
			m.connected = true
			m.statusMsg = ""
			m.isError = false
		}
		return m, nil

	// -- Stream channel handoff --
	// streamReadyMsg arrives once Chat() returns successfully. We store the
	// channel on the real model here (inside Update) so that subsequent
	// NextEvent calls actually read from it.
	case streamReadyMsg:
		m.eventCh = msg.ch
		return m, stream.NextEvent(m.eventCh)

	// -- Streaming events --
	case stream.TokenMsg:
		m.chatView.AppendToken(msg.Content)
		return m, stream.NextEvent(m.eventCh)

	case stream.DoneMsg:
		persona := m.app.Personas.Active()
		m.chatView.CommitStreaming(persona.Name)
		m.isStreaming = false
		m.input.SetDisabled(false)
		m.statusMsg = ""
		// Save assistant response to session
		if len(m.chatView.Messages) > 0 {
			last := m.chatView.Messages[len(m.chatView.Messages)-1]
			m.session.AddMessage(provider.RoleAssistant, last.Content)
			_ = m.app.Sessions.Save(m.session)
		}
		return m, nil

	case stream.ErrorMsg:
		m.chatView.CommitStreaming(m.app.Personas.Active().Name)
		m.isStreaming = false
		m.input.SetDisabled(false)
		m.statusMsg = sanitiseError(msg.Err)
		m.isError = true
		return m, nil

	case stream.StatusMsg:
		m.statusMsg = msg.Content
		return m, stream.NextEvent(m.eventCh)

	// -- Mouse wheel scrolling --
	case tea.MouseMsg:
		if m.mode == modeChat {
			switch msg.Button {
			case tea.MouseButtonWheelUp:
				m.chatView.ScrollUp(3)
				return m, nil
			case tea.MouseButtonWheelDown:
				m.chatView.ScrollDown(3)
				return m, nil
			}
		}

	// -- Global keyboard shortcuts --
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c":
			if m.isStreaming && m.eventCancel != nil {
				m.eventCancel()
				m.isStreaming = false
				m.input.SetDisabled(false)
				m.chatView.CommitStreaming(m.app.Personas.Active().Name)
				m.statusMsg = "Generation cancelled"
				return m, nil
			}
			return m, tea.Quit

		case "tab":
			// Toggle sidebar context view
			if m.mode == modeChat && !strings.HasPrefix(m.input.Value(), "/") {
				m.showSidebar = !m.showSidebar
				m.syncChatSize()
				return m, nil
			}

		case "ctrl+l":
			m.chatView.ClearMessages()
			m.statusMsg = ""
			return m, nil
		}

		// Delegate keyboard to active modal picker / manager if open
		if m.mode == modeSessionManager {
			var cmd tea.Cmd
			m.sessionMgr, cmd = m.sessionMgr.Update(msg)
			return m, cmd
		}
		if m.mode == modeHistoryBrowser {
			var cmd tea.Cmd
			m.historyBrowser, cmd = m.historyBrowser.Update(msg)
			return m, cmd
		}
		if m.mode != modeChat {
			return m.updateSelector(msg)
		}

		// Chat scrolling keys (only in chat mode)
		switch msg.String() {
		case "pgup":
			m.chatView.ScrollUp(m.chatView.PageStep())
			return m, nil
		case "pgdown":
			m.chatView.ScrollDown(m.chatView.PageStep())
			return m, nil
		case "up", "ctrl+up":
			m.chatView.ScrollUp(1)
			return m, nil
		case "down", "ctrl+down":
			m.chatView.ScrollDown(1)
			return m, nil
		case "shift+up":
			m.chatView.ScrollUp(3)
			return m, nil
		case "shift+down":
			m.chatView.ScrollDown(3)
			return m, nil
		case "ctrl+home":
			m.chatView.ScrollToTop()
			return m, nil
		case "ctrl+end":
			m.chatView.ScrollToBottom()
			return m, nil
		}

	// -- Input events --
	case components.SubmitMsg:
		return m.handleSubmit(msg.Value)

	case components.CommandMsg:
		return m.handleCommand(msg)

	// -- Selector events --
	case components.SelectorChosenMsg:
		return m.handleSelectorChosen(msg)

	case components.SelectorCancelledMsg:
		m.mode = modeChat
		m.statusMsg = ""
		return m, nil
	}

	// Delegate to input component when in chat mode
	if m.mode == modeChat {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}

	if m.mode == modeSessionManager {
		var cmd tea.Cmd
		m.sessionMgr, cmd = m.sessionMgr.Update(msg)
		return m, cmd
	}

	if m.mode == modeHistoryBrowser {
		var cmd tea.Cmd
		m.historyBrowser, cmd = m.historyBrowser.Update(msg)
		return m, cmd
	}

	// Delegate to selector in picker modes
	return m.updateSelector(msg)
}

// ---------------------------------------------------------------------------
// Submit (send message to provider)
// ---------------------------------------------------------------------------

func (m Model) handleSubmit(text string) (tea.Model, tea.Cmd) {
	if text == "" || m.isStreaming {
		return m, nil
	}

	p, _, err := m.app.Router.Active()
	if err != nil {
		m.statusMsg = err.Error()
		m.isError = true
		return m, nil
	}

	persona := m.app.Personas.Active()

	// Add user message to view and session
	m.chatView.AddMessage(provider.RoleUser, "You", text)
	m.session.AddMessage(provider.RoleUser, text)
	_ = m.app.Sessions.Save(m.session)

	// Build history with system prompt prepended
	history := buildHistory(persona.SystemPrompt, m.session)

	m.isStreaming = true
	m.input.SetDisabled(true)
	m.statusMsg = fmt.Sprintf("%s is thinking…", persona.Name)
	m.isError = false

	ctx, cancel := context.WithCancel(context.Background())
	m.eventCancel = cancel

	return m, func() tea.Msg {
		ch, err := p.Chat(ctx, history, text)
		if err != nil {
			cancel()
			return stream.ErrorMsg{Err: err}
		}
		// Return streamReadyMsg so Update() can store ch on the real Model.
		// We must NOT touch m.eventCh here — this closure captures a copy of m.
		return streamReadyMsg{ch: ch}
	}
}

// buildHistory constructs the message list to send to the provider,
// prepending the system prompt if one is defined.
func buildHistory(systemPrompt string, sess *session.Session) []provider.Message {
	var history []provider.Message
	if systemPrompt != "" {
		history = append(history, provider.Message{
			Role:    provider.RoleSystem,
			Content: systemPrompt,
		})
	}
	history = append(history, sess.ProviderHistory()...)
	return history
}

// ---------------------------------------------------------------------------
// Commands
// ---------------------------------------------------------------------------

func (m Model) handleCommand(msg components.CommandMsg) (tea.Model, tea.Cmd) {
	switch msg.Command {
	case "help":
		m.chatView.AddMessage(provider.RoleSystem, "Hikari", commands.HelpText())
		return m, nil

	case "clear":
		m.chatView.ClearMessages()
		m.session.Messages = nil
		_ = m.app.Sessions.Save(m.session)
		persona := m.app.Personas.Active()
		if persona.Greeting != "" {
			m.chatView.AddMessage(provider.RoleAssistant, persona.Name, persona.Greeting)
		}
		return m, nil

	case "exit":
		return m, tea.Quit

	case "update":
		// We can't safely self-update from inside the alt-screen TUI process.
		// Quit and re-exec with the update subcommand so it runs in a clean terminal.
		return m, tea.ExecProcess(
			updateExecCmd(),
			func(err error) tea.Msg {
				// After the update process exits, quit the TUI too.
				return tea.QuitMsg{}
			},
		)

	case "status":
		return m.showStatus()

	case "provider":
		return m.openProviderSelector()

	case "persona":
		return m.openPersonaSelector()

	case "model":
		return m.openModelSelector()

	case "session":
		return m.openSessionManager()

	case "history":
		return m.openHistoryBrowser()

	case "home", "new":
		return m.homeSession()

	case "log":
		return m.showLog()

	case "theme":
		return m.openThemeSelector()

	default:
		m.statusMsg = fmt.Sprintf("Unknown command: /%s  (try /help)", msg.Command)
		m.isError = true
		return m, nil
	}
}

// showStatus checks health for all configured providers with rich diagnostics.
func (m Model) showStatus() (tea.Model, tea.Cmd) {
	var b strings.Builder
	b.WriteString(styles.Bold.Render("Provider Status"))
	b.WriteString("\n\n")

	for _, name := range m.app.Router.AvailableNames() {
		prov, err := m.app.Registry.Get(name)
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		status, statusErr := prov.Status(ctx)
		cancel()

		caps := prov.Capabilities()

		// Status dot + label
		var statusLabel string
		if statusErr != nil || !status.Connected {
			statusLabel = styles.ProviderDisconnected.Render("○ Offline")
		} else {
			statusLabel = styles.ProviderConnected.Render("● Online")
		}

		latencyStr := ""
		if status.Latency > 0 {
			latencyStr = fmt.Sprintf("  %dms", status.Latency.Milliseconds())
		}

		// Header line: name + status + latency
		b.WriteString(fmt.Sprintf("  %-16s %s%s\n", styles.Bold.Render(name), statusLabel, styles.Muted.Render(latencyStr)))

		// Endpoint
		if status.Endpoint != "" {
			b.WriteString(styles.Muted.Render(fmt.Sprintf("    Endpoint: %s\n", status.Endpoint)))
		}

		// Status message
		if status.Message != "" {
			b.WriteString(styles.Muted.Render(fmt.Sprintf("    Status:   %s\n", status.Message)))
		}

		// Detailed diagnostic lines (models list, auth hints, etc.)
		for _, d := range status.Details {
			b.WriteString(styles.Muted.Render("    " + d + "\n"))
		}

		// Capabilities summary
		b.WriteString(styles.Muted.Render(fmt.Sprintf(
			"    Caps:     streaming=%v  tools=%v  memory=%v  agent=%v\n",
			caps.Streaming, caps.ToolCalling, caps.Memory, caps.AgentExecution)))
		b.WriteString("\n")
	}

	m.chatView.AddMessage(provider.RoleSystem, "Hikari", b.String())
	return m, nil
}

// showLog displays the path to the log file and the last few entries.
func (m Model) showLog() (tea.Model, tea.Cmd) {
	var b strings.Builder
	b.WriteString(styles.Bold.Render("Application Log"))
	b.WriteString("\n\n")

	logPath := m.app.LogPath
	b.WriteString(styles.Muted.Render("Log file: " + logPath))
	b.WriteString("\n\n")

	// Read the last ~20 lines of the log for quick inspection.
	data, err := os.ReadFile(logPath)
	if err != nil {
		b.WriteString(styles.Muted.Render("(could not read log file: " + err.Error() + ")"))
	} else {
		lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		const tail = 20
		if len(lines) > tail {
			b.WriteString(styles.Muted.Render(fmt.Sprintf("(showing last %d of %d lines)\n\n", tail, len(lines))))
			lines = lines[len(lines)-tail:]
		}
		for _, l := range lines {
			b.WriteString(l)
			b.WriteString("\n")
		}
	}

	b.WriteString("\n")
	b.WriteString(styles.Muted.Render("Tip: tail -f " + logPath + "  to monitor live"))

	m.chatView.AddMessage(provider.RoleSystem, "Hikari", b.String())
	if m.app.Logger != nil {
		m.app.Logger.Printf("user ran /log")
	}
	return m, nil
}

// homeSession discards the current session and starts a fresh one,
// effectively returning the user to the "home" / welcome screen.
func (m Model) homeSession() (tea.Model, tea.Cmd) {
	if m.isStreaming && m.eventCancel != nil {
		m.eventCancel()
		m.isStreaming = false
		m.input.SetDisabled(false)
	}

	newSess, err := m.app.NewSession()
	if err != nil {
		m.statusMsg = "Could not create new session: " + sanitiseError(err)
		m.isError = true
		return m, nil
	}

	m.session = newSess
	m.chatView.ClearMessages()
	m.statusMsg = "Returned home. Type a prompt or /help."
	m.isError = false

	if m.app.Logger != nil {
		m.app.Logger.Printf("user returned home (new session %s)", newSess.ID)
	}
	return m, nil
}

// resumeSession loads a session by ID and replays its messages into the chat view.
func (m *Model) resumeSession(id string) error {
	sess, err := m.app.Sessions.Load(id)
	if err != nil {
		return err
	}
	m.session = sess
	m.chatView.ClearMessages()
	persona := m.app.Personas.Active()
	for _, msg := range sess.Messages {
		switch msg.Role {
		case provider.RoleUser:
			m.chatView.AddMessage(provider.RoleUser, "You", msg.Content)
		case provider.RoleAssistant:
			pName := persona.Name
			if sess.Persona != "" {
				pName = sess.Persona
			}
			m.chatView.AddMessage(provider.RoleAssistant, pName, msg.Content)
		}
	}
	m.statusMsg = fmt.Sprintf("Resumed session: %s", sess.Title)
	m.isError = false
	return nil
}

func (m Model) openProviderSelector() (tea.Model, tea.Cmd) {
	names := m.app.Router.AvailableNames()
	items := make([]components.SelectorItem, len(names))
	for i, n := range names {
		pType := "unknown"
		model := ""
		if m.app.Config != nil {
			if cfg, ok := m.app.Config.Providers[n]; ok {
				pType = cfg.Type
				model = cfg.Model
			}
		}
		sub := fmt.Sprintf("Type: %s", pType)
		if model != "" {
			sub += fmt.Sprintf("  ·  Model: %s", model)
		}
		items[i] = components.SelectorItem{
			ID:    n,
			Label: n,
			Sub:   sub,
		}
	}
	m.selector = components.Selector{
		Title:    "Select Provider",
		Context:  "provider",
		Items:    items,
		ActiveID: m.app.Router.ActiveName(),
		Width:    m.width,
		Height:   m.height,
	}
	m.mode = modeProviderSelector
	return m, nil
}

func (m Model) openPersonaSelector() (tea.Model, tea.Cmd) {
	personas := m.app.Personas.All()
	items := make([]components.SelectorItem, len(personas))
	for i, p := range personas {
		items[i] = components.SelectorItem{
			ID:    p.Name,
			Label: p.Name,
			Sub:   p.Description,
		}
	}
	m.selector = components.Selector{
		Title:    "Select Persona",
		Context:  "persona",
		Items:    items,
		ActiveID: m.app.Personas.Active().Name,
		Width:    m.width,
		Height:   m.height,
	}
	m.mode = modePersonaSelector
	return m, nil
}

func (m Model) openModelSelector() (tea.Model, tea.Cmd) {
	p, _, err := m.app.Router.Active()
	if err != nil || !p.Capabilities().Models {
		m.statusMsg = "Active provider does not support model listing"
		m.isError = true
		return m, nil
	}

	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		models, err := p.Models(ctx)
		if err != nil {
			return stream.ErrorMsg{Err: err}
		}
		items := make([]components.SelectorItem, len(models))
		for i, mod := range models {
			items[i] = components.SelectorItem{ID: mod.ID, Label: mod.Name, Sub: mod.Description}
		}
		return modelsLoadedMsg{items: items}
	}
}

type modelsLoadedMsg struct{ items []components.SelectorItem }

func (m Model) openSessionManager() (tea.Model, tea.Cmd) {
	return m, func() tea.Msg {
		entries, err := m.app.Sessions.List()
		if err != nil {
			return stream.ErrorMsg{Err: err}
		}
		return sessionEntriesLoadedMsg{entries: entries}
	}
}

type sessionEntriesLoadedMsg struct{ entries []session.ListEntry }

func (m Model) openHistoryBrowser() (tea.Model, tea.Cmd) {
	return m, func() tea.Msg {
		entries, err := m.app.Sessions.List()
		if err != nil {
			return stream.ErrorMsg{Err: err}
		}
		return historyLoadedMsg{entries: entries}
	}
}

type historyLoadedMsg struct{ entries []session.ListEntry }

func (m Model) openThemeSelector() (tea.Model, tea.Cmd) {
	themes := m.app.Themes.All()
	items := make([]components.SelectorItem, len(themes))
	for i, t := range themes {
		items[i] = components.SelectorItem{ID: t.Name, Label: t.Name, Sub: t.Description}
	}
	m.selector = components.Selector{
		Title:    "Select Theme",
		Context:  "theme",
		Items:    items,
		ActiveID: m.app.Themes.Active().Name,
		Width:    m.width,
		Height:   m.height,
	}
	m.mode = modeThemeSelector
	return m, nil
}

func (m Model) updateSelector(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	m.selector, cmd = m.selector.Update(msg)
	return m, cmd
}

func (m Model) handleSelectorChosen(msg components.SelectorChosenMsg) (tea.Model, tea.Cmd) {
	m.mode = modeChat

	switch msg.Context {
	case "provider":
		if err := m.app.Router.SetActive(msg.Item.ID); err != nil {
			m.statusMsg = err.Error()
			m.isError = true
			return m, nil
		}
		m.connected = false
		m.statusMsg = fmt.Sprintf("Connecting to %s…", msg.Item.ID)
		return m, connectCmd(m.app)

	case "persona":
		if err := m.app.Personas.SetActive(msg.Item.ID); err != nil {
			m.statusMsg = err.Error()
			m.isError = true
			return m, nil
		}
		p := m.app.Personas.Active()
		m.chatView.ActivePersona = p.Name
		m.statusMsg = fmt.Sprintf("Switched to persona: %s", msg.Item.ID)
		if p.Greeting != "" {
			m.chatView.AddMessage(provider.RoleAssistant, p.Name, p.Greeting)
		}

	case "model":
		m.statusMsg = fmt.Sprintf("Model set to: %s", msg.Item.ID)

	case "session":
		if err := m.resumeSession(msg.Item.ID); err != nil {
			m.statusMsg = "Failed to load session: " + sanitiseError(err)
			m.isError = true
			return m, nil
		}

	case "theme":
		if err := m.app.Themes.SetActive(msg.Item.ID); err != nil {
			m.statusMsg = err.Error()
			m.isError = true
			return m, nil
		}
		styles.ApplyTheme(m.app.Themes.Active())
		m.statusMsg = fmt.Sprintf("Theme: %s", msg.Item.ID)
	}

	return m, nil
}

// ---------------------------------------------------------------------------
// View
// ---------------------------------------------------------------------------

func (m Model) View() string {
	if m.width == 0 {
		return "Loading Hikari…"
	}

	activeProv := m.app.Router.ActiveName()
	activePersona := m.app.Personas.Active().Name

	activeModel := ""
	activeType := ""
	if m.app.Config != nil {
		if pcfg, ok := m.app.Config.Providers[activeProv]; ok {
			activeModel = pcfg.Model
			activeType = pcfg.Type
		}
	}

	// 1. Header Bar
	header := components.Header{
		Width:        m.width,
		ProviderName: activeProv,
		PersonaName:  activePersona,
		ModelName:    activeModel,
		SessionTitle: m.session.Title,
		Connected:    m.connected,
		ShowSidebar:  m.showSidebar,
	}.View()

	// 2. Modal Overlay Dialog (if active)
	if m.mode != modeChat {
		statusBar := components.StatusBar{
			Width:       m.width,
			Message:     m.statusMsg,
			IsError:     m.isError,
			IsStreaming: m.isStreaming,
		}.View()
		modalH := m.height - lipgloss.Height(header) - lipgloss.Height(statusBar)
		if modalH < 2 {
			modalH = 2
		}
		var modalView string
		switch m.mode {
		case modeSessionManager:
			modalView = m.sessionMgr.View()
		case modeHistoryBrowser:
			modalView = m.historyBrowser.View()
		default:
			modalView = m.selector.View()
		}
		centered := lipgloss.Place(m.width, modalH, lipgloss.Center, lipgloss.Center, modalView)
		return header + "\n" + centered + "\n" + statusBar
	}

	// 3. Input Field (measured before chat area so command popup never overflows screen)
	m.input.SetWidth(m.width)
	inputStr := m.input.View()

	// 4. Middle Content (Chat View + optional Sidebar)
	sidebarW := m.sidebarWidth()
	chatW := m.width - sidebarW
	chatH := m.height - lipgloss.Height(header) - lipgloss.Height(inputStr) - 2
	if chatH < 2 {
		chatH = 2
	}
	m.chatView.SetSize(chatW, chatH)
	chatStr := m.chatView.View()

	statusBar := components.StatusBar{
		Width:       m.width,
		Message:     m.statusMsg,
		IsError:     m.isError,
		IsStreaming: m.isStreaming,
		ScrollText:  m.chatView.ScrollStatus(),
	}.View()

	var middleStr string
	if sidebarW > 0 {
		sidebarView := components.Sidebar{
			Width:        sidebarW,
			Height:       chatH,
			ProviderName: activeProv,
			ProviderType: activeType,
			ModelName:    activeModel,
			Connected:    m.connected,
			Persona:      m.app.Personas.Active(),
			Session:      m.session,
		}.View()
		middleStr = lipgloss.JoinHorizontal(lipgloss.Top, chatStr, sidebarView)
	} else {
		middleStr = chatStr
	}

	return lipgloss.JoinVertical(lipgloss.Left,
		header,
		middleStr,
		inputStr,
		statusBar,
	)
}

func (m Model) sidebarWidth() int {
	if m.showSidebar && m.width >= 90 {
		return 28
	}
	return 0
}

func (m *Model) syncChatSize() {
	if m.width <= 0 || m.height <= 0 {
		return
	}
	m.chatView.SetSize(m.width-m.sidebarWidth(), m.chatHeight())
}

// chatHeight returns the number of lines available for the chat area.
func (m Model) chatHeight() int {
	// header(2) + input(3) + statusbar(2) = 7 lines
	reserved := 7
	h := m.height - reserved
	if h < 2 {
		h = 2
	}
	return h
}

// sanitiseError trims and cleans sensitive error text.
func sanitiseError(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// updateExecCmd returns an *exec.Cmd that re-runs the current binary with the
// "update" subcommand. Used by the /update TUI command to run the updater in
// a clean terminal after the TUI alt-screen is released.
func updateExecCmd() *exec.Cmd {
	exe, err := os.Executable()
	if err != nil {
		// Fallback: hope hikari is on PATH
		exe = "hikari"
	}
	cmd := exec.Command(exe, "update") //nolint:gosec // exe is our own binary
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd
}
