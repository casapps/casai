package banner

import (
	"fmt"
	"os"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/casapps/casai/src/support"
	"golang.org/x/term"
)

// Line contains the unadorned and decorated forms of one banner line.
type Line struct {
	Plain string
	Fancy string
	Small bool
	Token bool
}

// Banner contains the ordered lines and compact first-line form.
type Banner struct {
	Lines      []Line
	Micro      string
	SmallToken string
}

// Render selects a layout from the current stdout terminal state.
func Render(b Banner, emoji bool) string {
	fd := int(os.Stdout.Fd())
	width, _, sizeErr := term.GetSize(fd)
	stdoutTTY := sizeErr == nil && term.IsTerminal(fd)
	plain := !stdoutTTY || os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" || !emoji
	if sizeErr != nil || width < 1 {
		width = 80
	}
	return RenderForWidth(b, width, plain, support.ColorEnabled && stdoutTTY && os.Getenv("NO_COLOR") == "")
}

// RenderForWidth renders a banner at a fixed width for stable layout tests.
func RenderForWidth(b Banner, width int, plain, color bool) string {
	if width < 1 {
		width = 80
	}
	if plain {
		return renderLines(b.Lines, false, color)
	}
	if width < 40 {
		var output strings.Builder
		if lipgloss.Width(b.Micro) <= width || !strings.Contains(b.Micro, " ") {
			output.WriteString(b.Micro + "\n")
		} else {
			separator := strings.LastIndexByte(b.Micro, ' ')
			output.WriteString(b.Micro[:separator] + "\n" + strings.TrimSpace(b.Micro[separator+1:]) + "\n")
		}
		if b.SmallToken != "" {
			output.WriteString(b.SmallToken + "\n")
		}
		return output.String()
	}
	if width < 60 {
		return renderLines(b.Lines, false, color)
	}
	if width < 80 {
		return renderLines(b.Lines, true, color)
	}
	if boxed, fits := renderBox(b.Lines, width, color); fits {
		return boxed
	}
	return renderLines(b.Lines, true, color)
}

func renderLines(lines []Line, fancy, color bool) string {
	var output strings.Builder
	for _, line := range lines {
		value := line.Plain
		if fancy && line.Fancy != "" {
			value = line.Fancy
		}
		if color && fancy {
			value = lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Render(value)
		}
		output.WriteString(value + "\n")
	}
	return output.String()
}

func renderBox(lines []Line, width int, color bool) (string, bool) {
	inner := 0
	for _, line := range lines {
		value := line.Fancy
		if value == "" {
			value = line.Plain
		}
		if size := lipgloss.Width(value); size > inner {
			inner = size
		}
	}
	if inner+6 > width {
		return "", false
	}
	bar := strings.Repeat("─", inner+4)
	var output strings.Builder
	output.WriteString("╭" + bar + "╮\n")
	for _, line := range lines {
		value := line.Fancy
		if value == "" {
			value = line.Plain
		}
		output.WriteString("│  " + value + strings.Repeat(" ", inner-lipgloss.Width(value)) + "  │\n")
	}
	output.WriteString("╰" + bar + "╯\n")
	result := output.String()
	if color {
		result = lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Render(strings.TrimSuffix(result, "\n")) + "\n"
	}
	return result, true
}

// Print writes the complete banner once while holding the logger's console lock.
func Print(b Banner, emoji bool) error {
	support.ConsoleMu.Lock()
	defer support.ConsoleMu.Unlock()
	_, err := fmt.Fprint(os.Stdout, Render(b, emoji))
	return err
}
