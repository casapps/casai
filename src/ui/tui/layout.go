package tui

import "github.com/casapps/casai/src/common/terminal"

type LayoutConfig struct {
	ShowBorders    bool
	ShowHeader     bool
	ShowFooter     bool
	ShowSidebar    bool
	SidebarWidth   int
	MaxColumns     int
	TruncateAt     int
	UseAbbrev      bool
	VerticalScroll bool
	MultiPane      bool
	TileLayout     bool
}

func GetLayoutConfig(mode terminal.SizeMode) LayoutConfig {
	configs := map[terminal.SizeMode]LayoutConfig{
		terminal.SizeModeMicro: {
			MaxColumns:     2,
			TruncateAt:     30,
			UseAbbrev:      true,
			VerticalScroll: true,
		},
		terminal.SizeModeMinimal: {
			ShowHeader:     true,
			ShowFooter:     true,
			MaxColumns:     3,
			TruncateAt:     40,
			UseAbbrev:      true,
			VerticalScroll: true,
		},
		terminal.SizeModeCompact: {
			ShowBorders:    true,
			ShowHeader:     true,
			ShowFooter:     true,
			MaxColumns:     4,
			TruncateAt:     60,
			VerticalScroll: true,
		},
		terminal.SizeModeStandard: {
			ShowBorders:    true,
			ShowHeader:     true,
			ShowFooter:     true,
			MaxColumns:     6,
			TruncateAt:     80,
			VerticalScroll: true,
		},
		terminal.SizeModeWide: {
			ShowBorders:    true,
			ShowHeader:     true,
			ShowFooter:     true,
			ShowSidebar:    true,
			SidebarWidth:   30,
			MaxColumns:     8,
			TruncateAt:     120,
			VerticalScroll: true,
		},
		terminal.SizeModeUltrawide: {
			ShowBorders:    true,
			ShowHeader:     true,
			ShowFooter:     true,
			ShowSidebar:    true,
			SidebarWidth:   40,
			MaxColumns:     12,
			VerticalScroll: false,
			MultiPane:      true,
		},
		terminal.SizeModeMassive: {
			ShowBorders:  true,
			ShowHeader:   true,
			ShowFooter:   true,
			ShowSidebar:  true,
			SidebarWidth: 50,
			MaxColumns:   20,
			TileLayout:   true,
		},
	}
	if config, ok := configs[mode]; ok {
		return config
	}
	return configs[terminal.SizeModeStandard]
}
