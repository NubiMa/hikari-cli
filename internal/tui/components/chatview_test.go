package components_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/NubiMa/hikari-cli/internal/provider"
	"github.com/NubiMa/hikari-cli/internal/tui/components"
	"github.com/charmbracelet/lipgloss"
)

func TestChatViewScrollUpDownClamping(t *testing.T) {
	var cv components.ChatView
	cv.SetSize(80, 12)

	for i := 1; i <= 10; i++ {
		cv.AddMessage(provider.RoleUser, "You", fmt.Sprintf("user message %02d", i))
		cv.AddMessage(provider.RoleAssistant, "Hikari", fmt.Sprintf("assistant reply %02d", i))
	}

	// Initially pinned to bottom
	if cv.IsScrolled() {
		t.Fatal("expected IsScrolled() == false initially")
	}
	bottomView := cv.View()
	if !strings.Contains(bottomView, "assistant reply 10") {
		t.Fatalf("expected latest message visible at bottom, got:\n%s", bottomView)
	}
	if strings.Contains(bottomView, "user message 01") {
		t.Fatalf("did not expect oldest message visible at bottom")
	}

	// Scroll way past the top; offset must clamp so a small ScrollDown moves immediately
	cv.ScrollUp(1000)
	if !cv.IsScrolled() {
		t.Fatal("expected IsScrolled() == true when scrolled up")
	}
	if status := cv.ScrollStatus(); !strings.HasPrefix(status, "↑ 0%") {
		t.Errorf("expected top scroll status starting with '↑ 0%%', got %q", status)
	}
	topView := cv.View()
	if !strings.Contains(topView, "user message 01") {
		t.Fatalf("expected oldest message visible at top, got:\n%s", topView)
	}
	if strings.Contains(topView, "assistant reply 10") {
		t.Fatalf("did not expect latest message visible at top")
	}

	// Because ScrollUp clamped to maxOffset, scrolling down by 3 immediately moves away from line 0
	cv.ScrollDown(3)
	afterDown := cv.View()
	if strings.Contains(afterDown, "user message 01") {
		t.Fatalf("expected first message to scroll off top immediately after ScrollDown(3)")
	}

	// ScrollToTop / ScrollToBottom
	cv.ScrollToTop()
	if !strings.Contains(cv.View(), "user message 01") {
		t.Fatalf("expected oldest message after ScrollToTop")
	}
	cv.ScrollToBottom()
	if cv.IsScrolled() {
		t.Fatal("expected IsScrolled() == false after ScrollToBottom")
	}
	if !strings.Contains(cv.View(), "assistant reply 10") {
		t.Fatalf("expected latest message after ScrollToBottom")
	}
}

func TestChatViewScrollWhenShort(t *testing.T) {
	var cv components.ChatView
	cv.SetSize(80, 20)
	cv.AddMessage(provider.RoleUser, "You", "short hello")

	cv.ScrollUp(10)
	if cv.IsScrolled() {
		t.Fatal("expected IsScrolled() == false when content fits in viewport")
	}
	if cv.ScrollStatus() != "" {
		t.Errorf("expected empty ScrollStatus, got %q", cv.ScrollStatus())
	}
	out := cv.View()
	if !strings.Contains(out, "short hello") {
		t.Fatalf("expected short message to remain visible, got:\n%s", out)
	}
	if got := lipgloss.Height(out); got != 20 {
		t.Errorf("expected padded height 20, got %d", got)
	}
}

func TestChatViewWrapAndExactDimensions(t *testing.T) {
	var cv components.ChatView
	cv.SetSize(50, 10)

	longURL := "https://example.com/" + strings.Repeat("segment/", 12) + "end"
	styled := lipgloss.NewStyle().Bold(true).Render("Styled header") + "\n" +
		"Emoji line 🎉🚀✨ and CJK 日本語テスト that should wrap cleanly without overflowing"
	for i := 0; i < 4; i++ {
		cv.AddMessage(provider.RoleUser, "You", longURL)
		cv.AddMessage(provider.RoleAssistant, "Hikari", styled)
	}

	out := cv.View()
	if got := lipgloss.Height(out); got != 10 {
		t.Errorf("expected exact height 10, got %d", got)
	}
	for idx, line := range strings.Split(out, "\n") {
		if w := lipgloss.Width(line); w > 50 {
			t.Errorf("line %d exceeded width 50 (got %d): %q", idx, w, line)
		}
	}
}

func TestChatViewStreamingPreservesScrollPosition(t *testing.T) {
	var cv components.ChatView
	cv.SetSize(60, 8)
	for i := 1; i <= 6; i++ {
		cv.AddMessage(provider.RoleUser, "You", fmt.Sprintf("turn %d", i))
		cv.AddMessage(provider.RoleAssistant, "Hikari", fmt.Sprintf("reply %d", i))
	}

	cv.ScrollToTop()
	before := cv.View()
	if !strings.Contains(before, "turn 1") {
		t.Fatalf("expected turn 1 at top before streaming, got:\n%s", before)
	}

	// Incoming tokens while scrolled up should keep the user's top view intact
	cv.AppendToken("streaming line 1\n")
	cv.AppendToken("streaming line 2\n")
	cv.AppendToken("streaming line 3\n")
	during := cv.View()
	if !strings.Contains(during, "turn 1") {
		t.Fatalf("expected turn 1 to remain visible while streaming scrolled up, got:\n%s", during)
	}

	cv.CommitStreaming("Hikari")
	after := cv.View()
	if !strings.Contains(after, "turn 1") {
		t.Fatalf("expected turn 1 to remain visible after CommitStreaming, got:\n%s", after)
	}
}
