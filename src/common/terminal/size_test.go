package terminal

import "testing"

func TestCalculateSizeMode(t *testing.T) {
	tests := []struct {
		cols int
		rows int
		want SizeMode
	}{
		{cols: 39, rows: 24, want: SizeModeMicro},
		{cols: 40, rows: 10, want: SizeModeMinimal},
		{cols: 60, rows: 16, want: SizeModeCompact},
		{cols: 80, rows: 24, want: SizeModeStandard},
		{cols: 120, rows: 40, want: SizeModeWide},
		{cols: 200, rows: 60, want: SizeModeUltrawide},
		{cols: 400, rows: 80, want: SizeModeMassive},
	}
	for _, test := range tests {
		if got := CalculateSizeMode(test.cols, test.rows); got != test.want {
			t.Errorf("CalculateSizeMode(%d, %d) = %v, want %v", test.cols, test.rows, got, test.want)
		}
	}
}

func TestNewTerminalSizeClampsInvalidDimensions(t *testing.T) {
	got := NewTerminalSize(0, -4)
	if got.Cols != 1 || got.Rows != 1 || got.Mode != SizeModeMicro {
		t.Fatalf("NewTerminalSize() = %+v, want 1x1 micro", got)
	}
}

func TestSizeModePresentationProperties(t *testing.T) {
	for _, test := range []struct {
		mode                    SizeMode
		borders, sidebar, icons bool
		columns                 int
	}{
		{SizeModeMicro, false, false, false, 2},
		{SizeModeMinimal, false, false, true, 3},
		{SizeModeCompact, true, false, true, 4},
		{SizeModeStandard, true, false, true, 6},
		{SizeModeWide, true, true, true, 8},
		{SizeModeUltrawide, true, true, true, 12},
		{SizeModeMassive, true, true, true, 20},
	} {
		if test.mode.ShowBorders() != test.borders || test.mode.ShowSidebar() != test.sidebar || test.mode.ShowIcons() != test.icons || test.mode.MaxTableColumns() != test.columns {
			t.Errorf("presentation properties for mode %d differ from expected", test.mode)
		}
	}
	if size := GetTerminalSize(); size.Cols < 1 || size.Rows < 1 || size.Mode != CalculateSizeMode(size.Cols, size.Rows) {
		t.Fatalf("terminal size = %+v", size)
	}
}
