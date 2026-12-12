package components

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/NubiMa/hikari-cli/internal/provider"
	"github.com/NubiMa/hikari-cli/internal/tui/styles"
	"github.com/charmbracelet/x/ansi"
)

// ChatMessage is a rendered message entry in the chat view.
type ChatMessage struct {
	Role      provider.Role
	Name      string // persona name or "You"
	Content   string
	Timestamp time.Time
}

// ChatView holds and renders the conversation message list with visual polish.
type ChatView struct {
	Width         int
	Height        int
	Messages      []ChatMessage
	Streaming     string // current in-progress assistant token accumulator
	IsStreaming   bool
	scrollOffset  int
	AsciiBanner   string
	ActivePersona string
}

// SetSize updates the viewport dimensions and clamps the scroll offset.
func (c *ChatView) SetSize(width, height int) {
	c.Width = width
	c.Height = height
	c.clampScroll()
}

// AddMessage appends a completed message to the view.
func (c *ChatView) AddMessage(role provider.Role, name, content string) {
	c.Messages = append(c.Messages, ChatMessage{
		Role:      role,
		Name:      name,
		Content:   content,
		Timestamp: time.Now(),
	})
	// Reset scroll on new message to show latest content
	c.scrollOffset = 0
}

// AppendToken appends a streaming token to the current in-progress response.
func (c *ChatView) AppendToken(token string) {
	prevLines := 0
	if c.scrollOffset > 0 {
		prevLines = len(c.renderLines())
	}
	c.Streaming += token
	c.IsStreaming = true
	if c.scrollOffset > 0 {
		newLines := len(c.renderLines())
		if delta := newLines - prevLines; delta > 0 {
			c.scrollOffset += delta
		}
		c.clampScroll()
	}
}

// CommitStreaming moves the accumulated streaming content into Messages and
// resets the streaming state.
func (c *ChatView) CommitStreaming(assistantName string) {
	prevLines := 0
	if c.scrollOffset > 0 {
		prevLines = len(c.renderLines())
	}
	if c.Streaming != "" {
		c.Messages = append(c.Messages, ChatMessage{
			Role:      provider.RoleAssistant,
			Name:      assistantName,
			Content:   c.Streaming,
			Timestamp: time.Now(),
		})
	}
	c.Streaming = ""
	c.IsStreaming = false
	if c.scrollOffset > 0 {
		newLines := len(c.renderLines())
		if delta := newLines - prevLines; delta > 0 {
			c.scrollOffset += delta
		}
		c.clampScroll()
	}
}

// ClearMessages removes all messages from the view.
func (c *ChatView) ClearMessages() {
	c.Messages = nil
	c.Streaming = ""
	c.IsStreaming = false
	c.scrollOffset = 0
}

// ScrollUp scrolls the view up by n lines, clamped to the top of history.
func (c *ChatView) ScrollUp(n int) {
	if n <= 0 {
		return
	}
	c.scrollOffset += n
	c.clampScroll()
}

// ScrollDown scrolls the view down by n lines, clamped to the bottom.
func (c *ChatView) ScrollDown(n int) {
	if n <= 0 {
		return
	}
	c.scrollOffset -= n
	if c.scrollOffset < 0 {
		c.scrollOffset = 0
	}
}

// ScrollToTop jumps to the oldest message line.
func (c *ChatView) ScrollToTop() {
	c.scrollOffset = c.maxScrollOffset()
}

// ScrollToBottom jumps to the latest message line.
func (c *ChatView) ScrollToBottom() {
	c.scrollOffset = 0
}

// PageStep returns the line step for PageUp / PageDown scrolling.
func (c ChatView) PageStep() int {
	step := c.visibleHeight() - 2
	if step < 1 {
		return 1
	}
	return step
}

// IsScrolled reports whether the view is currently scrolled up above the latest lines.
func (c ChatView) IsScrolled() bool {
	return c.scrollOffset > 0 && c.maxScrollOffset() > 0
}

// ScrollStatus returns a short human-readable scroll position indicator when scrolled up.
func (c ChatView) ScrollStatus() string {
	maxOff := c.maxScrollOffset()
	if maxOff <= 0 || c.scrollOffset <= 0 {
		return ""
	}
	off := c.scrollOffset
	if off > maxOff {
		off = maxOff
	}
	pct := int(math.Round(float64(maxOff-off) / float64(maxOff) * 100))
	return fmt.Sprintf("↑ %d%% (%d lines up)", pct, off)
}

func (c ChatView) visibleHeight() int {
	if c.Height <= 0 {
		return 20
	}
	return c.Height
}

func (c ChatView) wrapWidth() int {
	if c.Width <= 0 {
		return 72
	}
	// ChatArea has Padding(0, 1) (2), bar prefix is 4, optional scrollbar + gap is 2.
	w := c.Width - 8
	if w < 8 {
		w = 8
	}
	return w
}

func (c ChatView) renderLines() []string {
	if len(c.Messages) == 0 && !c.IsStreaming {
		return nil
	}

	wrapW := c.wrapWidth()
	var lines []string
	for _, msg := range c.Messages {
		lines = append(lines, c.renderMessage(msg, wrapW)...)
		lines = append(lines, "") // spacing between message blocks
	}

	// Append streaming response if active
	if c.IsStreaming {
		streamMsg := ChatMessage{
			Role:      provider.RoleAssistant,
			Name:      c.ActivePersona,
			Content:   c.Streaming,
			Timestamp: time.Now(),
		}
		lines = append(lines, c.renderStreaming(streamMsg, wrapW)...)
	}
	return lines
}

func (c ChatView) maxScrollOffset() int {
	if len(c.Messages) == 0 && !c.IsStreaming {
		return 0
	}
	totalLines := len(c.renderLines())
	visible := c.visibleHeight()
	if totalLines <= visible {
		return 0
	}
	return totalLines - visible
}

func (c *ChatView) clampScroll() {
	maxOff := c.maxScrollOffset()
	if c.scrollOffset > maxOff {
		c.scrollOffset = maxOff
	}
	if c.scrollOffset < 0 {
		c.scrollOffset = 0
	}
}

// View renders the chat view as a string.
func (c ChatView) View() string {
	// If no user messages yet, show the Welcome Splash Hero
	if len(c.Messages) == 0 && !c.IsStreaming {
		innerWidth := c.Width - 4
		if innerWidth < 20 {
			innerWidth = 20
		}
		return c.renderSplash(innerWidth)
	}

	lines := c.renderLines()
	totalLines := len(lines)
	visible := c.visibleHeight()

	maxOffset := totalLines - visible
	if maxOffset < 0 {
		maxOffset = 0
	}
	offset := c.scrollOffset
	if offset > maxOffset {
		offset = maxOffset
	}
	if offset < 0 {
		offset = 0
	}

	startLine := maxOffset - offset
	endLine := startLine + visible
	if endLine > totalLines {
		endLine = totalLines
	}

	visibleLines := make([]string, 0, visible)
	if startLine < endLine {
		visibleLines = append(visibleLines, lines[startLine:endLine]...)
	}
	// Pad short chats to fill viewport height so the input bar stays anchored at the bottom.
	for len(visibleLines) < visible {
		visibleLines = append(visibleLines, "")
	}

	// Render a subtle 1-column scrollbar on the right edge when content overflows.
	if totalLines > visible && c.Width >= 24 {
		availW := c.Width - 2 // ChatArea has Padding(0, 1)
		thumbH := (visible * visible) / totalLines
		if thumbH < 1 {
			thumbH = 1
		}
		thumbStart := 0
		if maxOffset > 0 && visible > thumbH {
			thumbStart = (startLine * (visible - thumbH)) / maxOffset
		}
		for i := 0; i < visible; i++ {
			line := visibleLines[i]
			w := ansi.StringWidth(line)
			if w < availW-1 {
				line += strings.Repeat(" ", availW-1-w)
			}
			if i >= thumbStart && i < thumbStart+thumbH {
				line += styles.StreamingCursor.Render("┃")
			} else {
				line += styles.Divider.Render("│")
			}
			visibleLines[i] = line
		}
	}

	content := strings.Join(visibleLines, "\n")
	style := styles.ChatArea.Width(c.Width)
	if c.Height > 0 {
		style = style.Height(c.Height).MaxHeight(c.Height)
	}
	return style.Render(content)
}

func (c ChatView) renderSplash(width int) string {
	var b strings.Builder

	// ASCII Art banner
	banner := c.AsciiBanner
	if banner == "" {
		banner = "    ██╗  ██╗██╗██╗  ██╗ █████╗ ██████╗ ██╗\n" +
			"    ██║  ██║██║██║ ██╔╝██╔══██╗██╔══██╗██║\n" +
			"    ███████║██║█████╔╝ ███████║██████╔╝██║\n" +
			"    ██╔══██║██║██╔═██╗ ██╔══██║██╔══██╗██║\n" +
			"    ██║  ██║██║██║  ██╗██║  ██║██║  ██║██║\n" +
			"    ╚═╝  ╚═╝╚═╝╚═╝  ╚═╝╚═╝  ╚═╝╚═╝  ╚═╝╚═╝"
	}

	b.WriteString(styles.SplashTitle.Render(banner))
	b.WriteString("\n")
	b.WriteString(styles.SplashSub.Render("One terminal platform, unlimited AI personalities."))
	b.WriteString("\n\n")

	// Quick start card
	cardWidth := width - 4
	if cardWidth > 60 {
		cardWidth = 60
	}

	cardContent := fmt.Sprintf(
		"%s\n\n"+
			"  %s  Select AI Provider (Ollama, OpenClaw, Hermes)\n"+
			"  %s  Select Persona (Hikari, Developer, SysAdmin)\n"+
			"  %s  Select Color Theme (Default, Minimal, Tokyo Night)\n"+
			"  %s  View all commands & keybindings\n\n"+
			"%s",
		styles.Bold.Render("⚡ GETTING STARTED"),
		styles.SplashKey.Render(" [1] /provider "),
		styles.SplashKey.Render(" [2] /persona  "),
		styles.SplashKey.Render(" [3] /theme    "),
		styles.SplashKey.Render(" [?] /help     "),
		styles.Muted.Render("Type a message below or press Tab to inspect context."),
	)

	b.WriteString(styles.SplashCard.Width(cardWidth).Render(cardContent))
	style := styles.ChatArea.Width(c.Width)
	if c.Height > 0 {
		style = style.Height(c.Height).MaxHeight(c.Height)
	}
	return style.Render(b.String())
}

func (c ChatView) renderMessage(msg ChatMessage, width int) []string {
	var result []string

	ts := ""
	if !msg.Timestamp.IsZero() {
		ts = "  " + styles.Muted.Render(msg.Timestamp.Format("15:04"))
	}

	// 1. Header with icon and role badge
	switch msg.Role {
	case provider.RoleUser:
		header := fmt.Sprintf("  %s %s%s", styles.UserHeader.Render("❯"), styles.Bold.Render("You"), ts)
		result = append(result, header)
		bar := styles.UserHeader.Render("  │ ")
		for _, line := range splitWrap(msg.Content, width) {
			result = append(result, bar+styles.UserMessage.Render(line))
		}

	case provider.RoleAssistant:
		name := msg.Name
		if name == "" {
			name = "Hikari"
		}
		header := fmt.Sprintf("  %s %s%s", styles.AssistantHeader.Render("◈"), styles.AssistantHeader.Render(name), ts)
		result = append(result, header)
		bar := styles.AssistantHeader.Render("  │ ")
		for _, line := range splitWrap(msg.Content, width) {
			result = append(result, bar+styles.AssistantMessage.Render(line))
		}

	case provider.RoleSystem:
		header := fmt.Sprintf("  %s %s%s", styles.SystemHeader.Render("ℹ"), styles.SystemHeader.Render("System"), ts)
		result = append(result, header)
		bar := styles.SystemHeader.Render("  │ ")
		for _, line := range splitWrap(msg.Content, width) {
			result = append(result, bar+styles.Muted.Render(line))
		}
	}

	return result
}

func (c ChatView) renderStreaming(msg ChatMessage, width int) []string {
	var result []string
	name := msg.Name
	if name == "" {
		name = "Hikari"
	}

	header := fmt.Sprintf("  %s %s  %s", styles.AssistantHeader.Render("◈"), styles.AssistantHeader.Render(name), styles.StreamingCursor.Render("thinking…"))
	result = append(result, header)
	bar := styles.AssistantHeader.Render("  │ ")

	wrapW := width - 1
	if wrapW < 4 {
		wrapW = 4
	}
	wrapped := splitWrap(msg.Content, wrapW)
	if len(wrapped) == 0 {
		result = append(result, bar+styles.StreamingCursor.Render("▋"))
	} else {
		for i, line := range wrapped {
			if i == len(wrapped)-1 {
				result = append(result, bar+styles.AssistantMessage.Render(line)+styles.StreamingCursor.Render("▋"))
			} else {
				result = append(result, bar+styles.AssistantMessage.Render(line))
			}
		}
	}

	return result
}

// splitWrap splits text by existing newlines and wraps long paragraphs using
// terminal display width while preserving ANSI styling.
func splitWrap(s string, width int) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if width <= 0 {
		return strings.Split(s, "\n")
	}
	wrapped := ansi.Wrap(s, width, "")
	return strings.Split(wrapped, "\n")
}
