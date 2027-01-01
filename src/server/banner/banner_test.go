package banner

import (
	"strings"
	"testing"
	"time"
)

func TestBuildServerStartupBannerIncludesResolvedValuesInOrder(t *testing.T) {
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	banner := BuildServerStartupBanner(ServerBannerInfo{
		AppName: "casai", Version: "1.2.3", Mode: "development", Debugging: true,
		User: "casai", Group: "casai", ListeningHost: "192.0.2.10", ListeningPort: 64580,
		URLs: []string{"https://casai.example.invalid/server"}, OperatorToken: "sys_testtoken",
		StartedAt: time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC), Timezone: location, Language: "en",
	})
	plain := make([]string, len(banner.Lines))
	for index, line := range banner.Lines {
		plain[index] = line.Plain
	}
	joined := strings.Join(plain, "\n")
	for _, expected := range []string{
		"casai: 1.2.3", "mode: development [debugging]", "running as: casai casai",
		"listening on: 192.0.2.10:64580", "https://casai.example.invalid/server",
		"token: sys_testtoken (shown once)", "started on December 30, 2026 at 07:00:00 EST",
	} {
		if !strings.Contains(joined, expected) {
			t.Errorf("banner is missing %q: %q", expected, joined)
		}
	}
	if len(banner.Lines) != 7 {
		t.Fatalf("banner line count = %d, want 7", len(banner.Lines))
	}
	if banner.Micro != "casai https://casai.example.invalid/server" || banner.SmallToken != "sys_testtoken" {
		t.Fatalf("compact banner = %#v", banner)
	}
}

func TestBuildServerStartupBannerOmitsOptionalTokenAndListener(t *testing.T) {
	banner := BuildServerStartupBanner(ServerBannerInfo{
		AppName: "casai", Version: "devel", Mode: "production", StartedAt: time.Unix(0, 0), Language: "en",
	})
	for _, line := range banner.Lines {
		if strings.Contains(line.Plain, "token:") || strings.Contains(line.Plain, "listening on:") {
			t.Fatalf("optional banner line was present: %#v", banner.Lines)
		}
	}
}
