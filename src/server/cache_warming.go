package server

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/casapps/casai/src/server/blocklist"
	servercache "github.com/casapps/casai/src/server/cache"
	"github.com/casapps/casai/src/server/geoip"
)

const (
	blocklistCacheKey = "security:blocklist"
	geoIPCacheKey     = "geoip:info"
	blocklistCacheTTL = time.Hour
	geoIPCacheTTL     = 7 * 24 * time.Hour
)

type cachedBlocklistSource struct {
	ID        string `json:"id"`
	RuleCount int    `json:"rule_count"`
	UpdatedAt string `json:"updated_at"`
}

type cachedBlocklistSummary struct {
	Sources    []cachedBlocklistSource `json:"sources"`
	TotalRules int                     `json:"total_rules"`
}

type cachedGeoIPDatabase struct {
	File         string `json:"file"`
	DatabaseType string `json:"database_type"`
	BuildEpoch   uint   `json:"build_epoch"`
	Size         int64  `json:"size"`
}

type cachedGeoIPInfo struct {
	Databases []cachedGeoIPDatabase `json:"databases"`
}

func warmSecurityDatasetCache(ctx context.Context, cacheStore servercache.Store, blocklists *blocklist.Manager, geoIP *geoip.Manager) error {
	if cacheStore == nil {
		return errors.New("cache store is unavailable")
	}
	blocklistSummary := cachedBlocklistSummary{Sources: make([]cachedBlocklistSource, 0)}
	for _, source := range blocklists.Statuses() {
		updatedAt := ""
		if !source.LastUpdated.IsZero() {
			updatedAt = source.LastUpdated.UTC().Format(time.RFC3339)
		}
		blocklistSummary.Sources = append(blocklistSummary.Sources, cachedBlocklistSource{ID: source.ID, RuleCount: source.RuleCount, UpdatedAt: updatedAt})
		if source.RuleCount > 0 {
			blocklistSummary.TotalRules += source.RuleCount
		}
	}
	blocklistData, err := json.Marshal(blocklistSummary)
	if err != nil {
		return err
	}

	geoIPInfo := cachedGeoIPInfo{Databases: make([]cachedGeoIPDatabase, 0)}
	for _, database := range geoIP.Statuses() {
		geoIPInfo.Databases = append(geoIPInfo.Databases, cachedGeoIPDatabase{
			File:         database.File,
			DatabaseType: database.DatabaseType,
			BuildEpoch:   database.BuildEpoch,
			Size:         database.Size,
		})
	}
	geoIPData, err := json.Marshal(geoIPInfo)
	if err != nil {
		return err
	}

	blocklistErr := cacheStore.Set(ctx, blocklistCacheKey, blocklistData, blocklistCacheTTL)
	geoIPErr := cacheStore.Set(ctx, geoIPCacheKey, geoIPData, geoIPCacheTTL)
	return errors.Join(blocklistErr, geoIPErr)
}
