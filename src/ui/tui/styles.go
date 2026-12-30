package tui

import (
	"charm.land/lipgloss/v2"

	"github.com/casapps/casai/src/common/theme"
)

type TUIStyles struct {
	Base      lipgloss.Style
	Title     lipgloss.Style
	Selected  lipgloss.Style
	User      lipgloss.Style
	Assistant lipgloss.Style
	Success   lipgloss.Style
	Warning   lipgloss.Style
	Error     lipgloss.Style
	Muted     lipgloss.Style
	Border    lipgloss.Style
}

func StylesFromTerminalPalette(palette theme.TerminalPalette) TUIStyles {
	return TUIStyles{
		Base:      lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Foreground)),
		Title:     lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Primary)).Bold(true),
		Selected:  lipgloss.NewStyle().Reverse(true),
		User:      lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Info)).Bold(true),
		Assistant: lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Success)).Bold(true),
		Success:   lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Success)),
		Warning:   lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Warning)),
		Error:     lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Error)),
		Muted:     lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Muted)),
		Border:    lipgloss.NewStyle().BorderForeground(lipgloss.Color(palette.Border)),
	}
}
