package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/blocklist"
	servercache "github.com/casapps/casai/src/server/cache"
	"github.com/casapps/casai/src/server/geoip"
)

func TestWarmSecurityDatasetCacheStoresMetadataOnly(t *testing.T) {
	cacheStore := servercache.NewMemory("casai:", 16, time.Hour)
	blocklists, err := blocklist.NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocklists.Close() }()
	if err := blocklists.Configure([]blocklist.Source{{
		ID:      "operator_feed",
		Type:    "ip",
		URL:     "https://example.invalid/feed?token=marker-secret",
		Format:  "cidr",
		Enabled: false,
	}}); err != nil {
		t.Fatal(err)
	}
	geoIP, err := geoip.NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = geoIP.Close() }()

	if err := warmSecurityDatasetCache(context.Background(), cacheStore, blocklists, geoIP); err != nil {
		t.Fatal(err)
	}

	blocklistData, err := cacheStore.Get(context.Background(), blocklistCacheKey)
	if err != nil {
		t.Fatal(err)
	}
	var blocklistSummary struct {
		Sources []map[string]any `json:"sources"`
		Total   int              `json:"total_rules"`
	}
	if err := json.Unmarshal(blocklistData, &blocklistSummary); err != nil {
		t.Fatal(err)
	}
	if blocklistSummary.Total != 0 || len(blocklistSummary.Sources) != 2 {
		t.Fatalf("blocklist summary = %#v", blocklistSummary)
	}
	for _, source := range blocklistSummary.Sources {
		if len(source) != 3 {
			t.Fatalf("blocklist source contains fields outside its public summary: %#v", source)
		}
	}
	if strings.Contains(string(blocklistData), "marker-secret") || strings.Contains(string(blocklistData), "example.invalid") {
		t.Fatal("blocklist cache exposed a source URL")
	}

	geoIPData, err := cacheStore.Get(context.Background(), geoIPCacheKey)
	if err != nil {
		t.Fatal(err)
	}
	var geoIPInfo struct {
		Databases []map[string]any `json:"databases"`
	}
	if err := json.Unmarshal(geoIPData, &geoIPInfo); err != nil {
		t.Fatal(err)
	}
	if len(geoIPInfo.Databases) != 4 {
		t.Fatalf("cached GeoIP database count = %d, want 4", len(geoIPInfo.Databases))
	}
	for _, database := range geoIPInfo.Databases {
		if len(database) != 4 {
			t.Fatalf("GeoIP cache contains fields outside its metadata shape: %#v", database)
		}
		if file, ok := database["file"].(string); !ok || file == "" {
			t.Fatalf("GeoIP metadata has no filename: %#v", database)
		}
		if databaseType, ok := database["database_type"].(string); !ok || databaseType == "" {
			t.Fatalf("GeoIP metadata has no database type: %#v", database)
		}
	}
}
