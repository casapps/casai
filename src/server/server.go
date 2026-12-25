package server

import (
	"encoding/json"
	"net/http"
)

// NewHandler builds the server's baseline health routes behind path security.
func NewHandler() http.Handler {
	mux := http.NewServeMux()
	for _, route := range []string{"/healthz", "/server/healthz", "/api/v1/server/healthz"} {
		mux.HandleFunc(route, healthHandler)
	}
	return PathSecurityMiddleware(mux)
}

func healthHandler(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.Header().Set("Allow", "GET, HEAD")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(http.StatusOK)
	if request.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(writer).Encode(map[string]string{"status": "ok"})
}
