package server

import (
	"context"
	"net/http"
	"strings"
	"time"

	servercache "github.com/casapps/casai/src/server/cache"
	"github.com/casapps/casai/src/server/database"
	serverscheduler "github.com/casapps/casai/src/server/scheduler"
)

func runtimeDebugEndpointData(request *http.Request, name string, values map[string]any, cacheStore servercache.Store, cacheType string, store, userStore *database.Store, taskScheduler *serverscheduler.Scheduler) (any, bool) {
	switch name {
	case "config":
		return redactDebugConfig(values), true
	case "cache":
		if memory, ok := cacheStore.(*servercache.Memory); ok {
			items, bytes := memory.Stats()
			return map[string]any{"type": "memory", "items": items, "bytes": bytes}, true
		}
		if cacheStore == nil {
			return map[string]any{"type": cacheType, "reachable": false}, true
		}
		ctx, cancel := debugRequestContext(request)
		defer cancel()
		return map[string]any{"type": cacheType, "reachable": cacheStore.Ping(ctx) == nil}, true
	case "db":
		data := map[string]any{"stores": map[string]any{}}
		stores := data["stores"].(map[string]any)
		for name, current := range map[string]*database.Store{"server": store, "users": userStore} {
			if current == nil {
				stores[name] = map[string]any{"configured": false}
				continue
			}
			open, inUse := current.ConnectionStats()
			stores[name] = map[string]any{
				"configured": true, "open_connections": open,
				"in_use_connections": inUse, "mirror_state": current.MirrorState(),
			}
		}
		return data, true
	case "scheduler", "tasks":
		registered := []serverscheduler.Task(nil)
		if taskScheduler != nil {
			registered = taskScheduler.Tasks()
		}
		enabled, definitions := 0, make([]map[string]any, 0, len(registered))
		for _, task := range registered {
			if task.Enabled {
				enabled++
			}
			definitions = append(definitions, map[string]any{
				"id": task.ID, "name": task.Name, "enabled": task.Enabled,
				"schedule": task.Expression, "timeout_seconds": int64(task.Timeout / time.Second),
			})
		}
		states := []database.SchedulerTask(nil)
		if store != nil {
			ctx, cancel := debugRequestContext(request)
			loaded, err := store.ListSchedulerTasks(ctx)
			cancel()
			if err == nil {
				states = loaded
			}
		}
		if name == "scheduler" {
			return map[string]any{"registered": len(registered), "enabled": enabled, "definitions": definitions, "state_count": len(states)}, true
		}
		running := 0
		for _, state := range states {
			if state.LockedBy != "" {
				running++
			}
		}
		return map[string]any{"registered": len(registered), "enabled": enabled, "running": running}, true
	default:
		return nil, false
	}
}

func debugRequestContext(request *http.Request) (context.Context, context.CancelFunc) {
	if request == nil {
		return context.WithTimeout(context.Background(), 2*time.Second)
	}
	return context.WithTimeout(request.Context(), 2*time.Second)
}

func redactDebugConfig(values map[string]any) map[string]any {
	redacted, _ := redactDebugValue("", values).(map[string]any)
	if redacted == nil {
		return map[string]any{}
	}
	return redacted
}

func redactDebugValue(key string, value any) any {
	if debugSecretKey(key) {
		return "xxxxx"
	}
	switch typed := value.(type) {
	case map[string]any:
		copy := make(map[string]any, len(typed))
		for childKey, child := range typed {
			copy[childKey] = redactDebugValue(childKey, child)
		}
		return copy
	case []any:
		copy := make([]any, len(typed))
		for index, child := range typed {
			copy[index] = redactDebugValue(key, child)
		}
		return copy
	default:
		return value
	}
}

func debugSecretKey(key string) bool {
	key = strings.ToLower(key)
	for _, marker := range []string{"password", "token", "secret", "credential", "api_key", "private_key"} {
		if strings.Contains(key, marker) {
			return true
		}
	}
	return false
}
