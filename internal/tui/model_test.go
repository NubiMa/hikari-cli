package tui_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/NubiMa/hikari-cli/internal/app"
	"github.com/NubiMa/hikari-cli/internal/config"
	"github.com/NubiMa/hikari-cli/internal/persona"
	"github.com/NubiMa/hikari-cli/internal/provider"
	"github.com/NubiMa/hikari-cli/internal/session"
	"github.com/NubiMa/hikari-cli/internal/theme"
	"github.com/NubiMa/hikari-cli/internal/tui"
	"github.com/NubiMa/hikari-cli/internal/tui/components"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func newTestModel(t *testing.T) (*tui.Model, *app.App) {
	t.Helper()
	tmp := t.TempDir()

	pm, err := persona.NewManager(tmp)
	if err != nil {
		t.Fatalf("persona.NewManager: %v", err)
	}
	sm, err := session.NewManager(tmp)
	if err != nil {
		t.Fatalf("session.NewManager: %v", err)
	}
	tm, err := theme.NewManager(tmp, tmp)
	if err != nil {
		t.Fatalf("theme.NewManager: %v", err)
	}

	reg := provider.NewRegistry()
	router := provider.NewRouter(reg)

	a := &app.App{
		Config:   &config.Config{},
		Registry: reg,
		Router:   router,
		Personas: pm,
		Sessions: sm,
		Themes:   tm,
	}

	m, err := tui.New(a)
	if err != nil {
		t.Fatalf("tui.New: %v", err)
	}
	return m, a
}

func updateModel(m tui.Model, msg tea.Msg) tui.Model {
	next, _ := m.Update(msg)
	return next.(tui.Model)
}

func TestModelChatScrollAndLayoutHeight(t *testing.T) {
	mp, a := newTestModel(t)
	m := *mp
	m = updateModel(m, tea.WindowSizeMsg{Width: 100, Height: 24})

	sess, err := a.Sessions.Create("ollama", "ollama", "hikari", "m")
	if err != nil {
		t.Fatalf("Sessions.Create: %v", err)
	}
	sess.Title = "Long Test Session"
	for i := 1; i <= 12; i++ {
		sess.AddMessage(provider.RoleUser, fmt.Sprintf("past user question %02d", i))
		sess.AddMessage(provider.RoleAssistant, fmt.Sprintf("past assistant answer %02d", i))
	}
	if err := a.Sessions.Save(sess); err != nil {
		t.Fatalf("Sessions.Save: %v", err)
	}

	m = updateModel(m, components.SessionSwitchMsg{ID: sess.ID})

	// Verify layout never overflows terminal height (header stays visible!)
	view := m.View()
	if h := lipgloss.Height(view); h > 24 {
		t.Errorf("expected rendered height <= 24, got %d", h)
	}
	firstLine := strings.Split(view, "\n")[0]
	if !strings.Contains(firstLine, "HIKARI") {
		t.Errorf("expected header HIKARI on line 0, got %q", firstLine)
	}
	if !strings.Contains(view, "past assistant answer 12") {
		t.Fatalf("expected latest message visible at bottom")
	}
	if strings.Contains(view, "past user question 01") {
		t.Fatalf("did not expect oldest message visible before scrolling")
	}

	// Mouse wheel up scrolls up to reveal older messages
	for i := 0; i < 30; i++ {
		m = updateModel(m, tea.MouseMsg{Button: tea.MouseButtonWheelUp})
	}
	scrolledView := m.View()
	if !strings.Contains(scrolledView, "past user question 01") {
		t.Fatalf("expected oldest message visible after mouse wheel up, got:\n%s", scrolledView)
	}
	if !strings.Contains(scrolledView, "0%") {
		t.Errorf("expected scroll percentage indicator in status bar, got:\n%s", scrolledView)
	}

	// Mouse wheel down scrolls back toward latest
	for i := 0; i < 30; i++ {
		m = updateModel(m, tea.MouseMsg{Button: tea.MouseButtonWheelDown})
	}
	if !strings.Contains(m.View(), "past assistant answer 12") {
		t.Fatalf("expected latest message visible after mouse wheel down")
	}

	// Keyboard Up / PgUp / Ctrl+Home / Ctrl+End
	m = updateModel(m, tea.KeyMsg{Type: tea.KeyCtrlHome})
	if !strings.Contains(m.View(), "past user question 01") {
		t.Fatalf("expected oldest message after Ctrl+Home")
	}
	m = updateModel(m, tea.KeyMsg{Type: tea.KeyCtrlEnd})
	if !strings.Contains(m.View(), "past assistant answer 12") {
		t.Fatalf("expected latest message after Ctrl+End")
	}

	m = updateModel(m, tea.KeyMsg{Type: tea.KeyPgUp})
	if strings.Contains(m.View(), "past assistant answer 12") {
		t.Fatalf("expected PgUp to scroll away from bottom")
	}
	m = updateModel(m, tea.KeyMsg{Type: tea.KeyPgDown})
	if !strings.Contains(m.View(), "past assistant answer 12") {
		t.Fatalf("expected PgDown to scroll back to bottom")
	}

	// Typing '/' opens command popup; total height must still fit <= 24 so header isn't clipped!
	m = updateModel(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	popupView := m.View()
	if h := lipgloss.Height(popupView); h > 24 {
		t.Errorf("expected height <= 24 with command popup open, got %d", h)
	}
	if !strings.Contains(strings.Split(popupView, "\n")[0], "HIKARI") {
		t.Errorf("expected header HIKARI to remain visible when command popup is open")
	}
}
