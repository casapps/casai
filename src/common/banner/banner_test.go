package banner

import (
	"strings"
	"testing"
)

func TestRenderForWidthSelectsResponsiveLayouts(t *testing.T) {
	banner := Banner{
		Lines: []Line{{Plain: "casai: 1.0", Fancy: "🚀 casai: 1.0 📦"}, {Plain: "mode: production", Fancy: "🔒 mode: production"}},
		Micro: "casai https://example.invalid",
	}
	tests := []struct {
		name      string
		width     int
		plain     bool
		wantBox   bool
		wantFancy bool
	}{
		{name: "small", width: 30},
		{name: "medium", width: 50, wantFancy: false},
		{name: "large", width: 70, wantFancy: true},
		{name: "boxed", width: 100, wantBox: true, wantFancy: true},
		{name: "plain", width: 100, plain: true, wantFancy: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := RenderForWidth(banner, test.width, test.plain, false)
			if strings.Contains(got, "╭") != test.wantBox {
				t.Fatalf("box presence = %t, want %t: %q", strings.Contains(got, "╭"), test.wantBox, got)
			}
			if strings.Contains(got, "🚀") != test.wantFancy {
				t.Fatalf("fancy icon presence = %t, want %t: %q", strings.Contains(got, "🚀"), test.wantFancy, got)
			}
		})
	}
}

func TestRenderForWidthSmallIncludesOnlyMicroAndToken(t *testing.T) {
	banner := Banner{
		Lines:      []Line{{Plain: "mode: production"}, {Plain: "token: secret (shown once)"}},
		Micro:      "casai https://example.invalid",
		SmallToken: "secret",
	}
	got := RenderForWidth(banner, 30, false, false)
	if strings.Contains(got, "mode:") || strings.Contains(got, "token:") || !strings.Contains(got, "https://example.invalid") || !strings.Contains(got, "secret") {
		t.Fatalf("small layout did not preserve only its required lines: %q", got)
	}
}

func TestRenderForWidthLongBannerFallsBackFromBox(t *testing.T) {
	banner := Banner{Lines: []Line{{Plain: strings.Repeat("x", 90), Fancy: "📡 " + strings.Repeat("x", 90)}}}
	got := RenderForWidth(banner, 80, false, false)
	if strings.Contains(got, "╭") || !strings.Contains(got, "📡") {
		t.Fatalf("wide line did not use the undecorated large layout: %q", got)
	}
}
