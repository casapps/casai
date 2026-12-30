package terminal

import (
	"os"

	"golang.org/x/term"
)

type SizeMode int

const (
	SizeModeMicro SizeMode = iota
	SizeModeMinimal
	SizeModeCompact
	SizeModeStandard
	SizeModeWide
	SizeModeUltrawide
	SizeModeMassive
)

type TerminalSize struct {
	Cols int
	Rows int
	Mode SizeMode
}

func GetTerminalSize() TerminalSize {
	cols, rows, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || cols < 1 || rows < 1 {
		cols, rows = 80, 24
	}
	return NewTerminalSize(cols, rows)
}

func NewTerminalSize(cols, rows int) TerminalSize {
	if cols < 1 {
		cols = 1
	}
	if rows < 1 {
		rows = 1
	}
	return TerminalSize{Cols: cols, Rows: rows, Mode: CalculateSizeMode(cols, rows)}
}

func CalculateSizeMode(cols, rows int) SizeMode {
	switch {
	case cols < 40 || rows < 10:
		return SizeModeMicro
	case cols < 60 || rows < 16:
		return SizeModeMinimal
	case cols < 80 || rows < 24:
		return SizeModeCompact
	case cols < 120 || rows < 40:
		return SizeModeStandard
	case cols < 200 || rows < 60:
		return SizeModeWide
	case cols < 400 || rows < 80:
		return SizeModeUltrawide
	default:
		return SizeModeMassive
	}
}

func (m SizeMode) ShowBorders() bool { return m >= SizeModeCompact }
func (m SizeMode) ShowSidebar() bool { return m >= SizeModeWide }
func (m SizeMode) ShowIcons() bool   { return m >= SizeModeMinimal }

func (m SizeMode) MaxTableColumns() int {
	switch m {
	case SizeModeMicro:
		return 2
	case SizeModeMinimal:
		return 3
	case SizeModeCompact:
		return 4
	case SizeModeStandard:
		return 6
	case SizeModeWide:
		return 8
	case SizeModeUltrawide:
		return 12
	default:
		return 20
	}
}
