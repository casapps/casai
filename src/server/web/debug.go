package web

import (
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/casapps/casai/src/server/api"
)

var debugEndpointPaths = map[string]struct{}{
	"/debug/vars": {}, "/debug/config": {},
	"/debug/routes": {}, "/debug/cache": {}, "/debug/db": {},
	"/debug/scheduler": {}, "/debug/goroutines": {},
	"/debug/error500": {}, "/debug/components": {},
	"/debug/memory": {}, "/debug/tasks": {},
}

type debugComponent struct {
	name   string
	states []string
	sized  bool
}

var debugComponents = []debugComponent{
	{name: "Button", states: []string{"default", "hover", "active", "focus-visible", "disabled", "loading"}, sized: true},
	{name: "Panel", states: []string{"closed", "open", "empty", "error"}},
	{name: "Link", states: []string{"default", "hover", "focus-visible", "current-page"}, sized: true},
	{name: "Input, select, textarea", states: []string{"default", "hover", "focus", "invalid", "disabled", "read-only"}, sized: true},
	{name: "Toggle, checkbox, radio", states: []string{"off", "on", "focus", "off-disabled", "on-disabled", "indeterminate"}, sized: true},
	{name: "Tile or card picker", states: []string{"default", "hover", "selected", "focus", "disabled"}, sized: true},
	{name: "Badge, status", states: []string{"ok", "warning", "error", "info", "neutral"}},
	{name: "Alert, toast", states: []string{"info", "success", "warning", "error"}, sized: true},
	{name: "Table", states: []string{"empty", "one-row", "many-rows", "sorted"}},
	{name: "Modal, popover", states: []string{"open", "closing", "focus-trapped", "backdrop"}},
	{name: "Hub entry", states: []string{"default", "hover", "focus-visible"}, sized: true},
	{name: "Search form, filter bar", states: []string{"default", "submitting", "invalid", "no-results"}, sized: true},
	{name: "Result item", states: []string{"default", "hover", "focus-visible", "long-title", "long-url"}, sized: true},
	{name: "Pagination", states: []string{"first-page", "middle-page", "last-page", "one-page", "focus-visible"}, sized: true},
	{name: "Tag", states: []string{"default", "hover", "focus-visible", "removable"}, sized: true},
	{name: "Stat", states: []string{"short-value", "long-value"}, sized: true},
	{name: "Progress", states: []string{"determinate", "indeterminate"}, sized: true},
}

func isDebugEndpointPath(routePath string) bool {
	_, exists := debugEndpointPaths[routePath]
	return exists
}

type debugHeadWriter struct{ http.ResponseWriter }

func (writer debugHeadWriter) Write(data []byte) (int, error) { return len(data), nil }

func (handler *Handler) serveDebugEndpoint(w http.ResponseWriter, r *http.Request) {
	if !handler.options.DebugEndpointsEnabled {
		handler.renderError(w, r, http.StatusNotFound, "errors.not_found")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		handler.renderError(w, r, http.StatusMethodNotAllowed, "errors.method_not_allowed")
		return
	}
	if handler.options.OperatorAuthenticated == nil || !handler.options.OperatorAuthenticated(r) {
		handler.renderError(w, r, http.StatusUnauthorized, "errors.unauthorized")
		return
	}
	if r.Method == http.MethodHead {
		w = debugHeadWriter{ResponseWriter: w}
	}
	if r.URL.Path == "/debug/error500" {
		handler.renderError(w, r, http.StatusInternalServerError, "errors.internal")
		return
	}
	if r.URL.Path == "/debug/components" {
		handler.writeDebugComponents(w)
		return
	}
	data, ok := handler.debugEndpointData(r, strings.TrimPrefix(r.URL.Path, "/debug/"))
	if !ok {
		_ = api.WriteError(w, http.StatusServiceUnavailable, "DEBUG_DATA_UNAVAILABLE", "Debug data is not available", nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if err := api.WriteJSON(w, http.StatusOK, data); err != nil {
		return
	}
}

func (handler *Handler) debugEndpointData(r *http.Request, name string) (any, bool) {
	if handler.options.DebugEndpointFor != nil {
		if data, ok := handler.options.DebugEndpointFor(r, name); ok {
			return data, true
		}
	}
	switch name {
	case "vars":
		executable, _ := os.Executable()
		return map[string]any{
			"binary": filepath.Base(executable), "go_version": runtime.Version(),
			"goroutines": runtime.NumGoroutine(), "goos": runtime.GOOS, "goarch": runtime.GOARCH,
		}, true
	case "routes":
		routes := make([]map[string]string, 0, len(handler.options.LLMSRoutes))
		for _, route := range handler.options.LLMSRoutes {
			routes = append(routes, map[string]string{"method": route.Method, "path": route.Path})
		}
		sort.Slice(routes, func(i, j int) bool {
			if routes[i]["path"] == routes[j]["path"] {
				return routes[i]["method"] < routes[j]["method"]
			}
			return routes[i]["path"] < routes[j]["path"]
		})
		return map[string]any{"routes": routes}, true
	case "goroutines":
		return map[string]any{"count": runtime.NumGoroutine(), "top_frames": goroutineFrameSummary()}, true
	case "memory":
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		return map[string]any{
			"alloc_bytes": memory.Alloc, "total_alloc_bytes": memory.TotalAlloc,
			"system_bytes": memory.Sys, "heap_alloc_bytes": memory.HeapAlloc,
			"heap_system_bytes": memory.HeapSys, "heap_objects": memory.HeapObjects,
			"gc_cycles": memory.NumGC,
		}, true
	case "config", "cache", "db", "scheduler", "tasks":
		return nil, false
	default:
		return nil, false
	}
}

func goroutineFrameSummary() []map[string]any {
	buffer := make([]byte, 1<<20)
	length := runtime.Stack(buffer, true)
	counts := make(map[string]int)
	for _, line := range strings.Split(string(buffer[:length]), "\n") {
		if strings.HasPrefix(line, "goroutine ") || !strings.HasPrefix(line, "\t") {
			continue
		}
		frame := strings.TrimSpace(line)
		if opening := strings.IndexByte(frame, '('); opening > 0 {
			counts[frame[:opening]]++
		}
	}
	names := make([]string, 0, len(counts))
	for name := range counts {
		names = append(names, name)
	}
	sort.Strings(names)
	frames := make([]map[string]any, 0, len(names))
	for _, name := range names {
		frames = append(frames, map[string]any{"function": name, "count": counts[name]})
	}
	return frames
}

func (handler *Handler) writeDebugComponents(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var output strings.Builder
	stamp := html.EscapeString(handler.options.AssetStamp)
	fmt.Fprintf(&output, "<!doctype html><html lang=\"en\" class=\"theme-dark\" data-theme=\"dark\" dir=\"ltr\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"><title>Component gallery</title><link rel=\"stylesheet\" href=\"/static/common.css?v=%s\"><link rel=\"stylesheet\" href=\"/static/components.css?v=%s\"><link rel=\"stylesheet\" href=\"/static/public.css?v=%s\"></head><body><main><h1>Component gallery</h1>", stamp, stamp, stamp)
	for _, theme := range []string{"light", "dark"} {
		for _, direction := range []string{"ltr", "rtl"} {
			fmt.Fprintf(&output, "<section class=\"theme-%s\" data-theme=\"%s\" dir=\"%s\"><h2>%s, %s</h2>", theme, theme, direction, theme, direction)
			for _, component := range debugComponents {
				fmt.Fprintf(&output, "<section><h3>%s</h3><ul>", html.EscapeString(component.name))
				for _, state := range component.states {
					sizes := []string{"md"}
					if component.sized {
						sizes = []string{"sm", "md", "lg", "xl"}
					}
					for _, size := range sizes {
						fmt.Fprintf(&output, "<li data-state=\"%s\" data-size=\"%s\"><span class=\"badge\">%s · %s</span> %s</li>", html.EscapeString(state), size, html.EscapeString(state), size, debugComponentSample(component.name, state, size))
					}
				}
				output.WriteString("</ul></section>")
			}
			output.WriteString("</section>")
		}
	}
	output.WriteString("</main></body></html>")
	_, _ = w.Write([]byte(output.String()))
}

func debugComponentSample(name, state, size string) string {
	label := html.EscapeString(state)
	switch name {
	case "Button":
		class := "btn"
		if size != "md" {
			class += " btn-" + size
		}
		attributes := ""
		if state == "disabled" {
			attributes = " disabled"
		}
		if state == "loading" {
			attributes += " aria-busy=\"true\""
		}
		return fmt.Sprintf("<button class=\"%s\" type=\"button\"%s>Button</button>", class, attributes)
	case "Input, select, textarea":
		attributes := ""
		if state == "invalid" {
			attributes = " aria-invalid=\"true\""
		}
		if state == "disabled" {
			attributes = " disabled"
		}
		if state == "read-only" {
			attributes = " readonly"
		}
		return fmt.Sprintf("<input class=\"input\" type=\"text\" value=\"%s\"%s>", label, attributes)
	case "Badge, status":
		return fmt.Sprintf("<span class=\"badge badge-%s\">%s</span>", label, label)
	case "Alert, toast":
		return fmt.Sprintf("<p class=\"alert alert-%s\" role=\"status\">%s</p>", label, label)
	case "Progress":
		if state == "indeterminate" {
			return "<progress aria-label=\"Progress\"></progress>"
		}
		return "<progress value=\"50\" max=\"100\" aria-label=\"Progress\"></progress>"
	default:
		return fmt.Sprintf("<span class=\"component-state\" data-state=\"%s\">%s</span>", label, label)
	}
}
