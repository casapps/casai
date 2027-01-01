package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxBrowserTerminalInput = 48 * 1024

var instanceNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
var instanceStreamIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

var (
	ErrInstanceNotFound          = errors.New("instance not found")
	ErrInstanceBrokerUnavailable = errors.New("instance broker unavailable")
	ErrInstanceLimitReached      = errors.New("instance limit reached")
)

// InstanceActionBackend performs actions through the authenticated user's relay.
// Implementations must scope every operation to user and must never accept a
// user identity from request fields.
type InstanceActionBackend interface {
	ListInstances(context.Context, SystemSessionIdentity) ([]InstanceData, error)
	CreateInstance(context.Context, SystemSessionIdentity) (InstanceData, error)
	AttachInstance(context.Context, SystemSessionIdentity, string) error
	CloseInstance(context.Context, SystemSessionIdentity, string) error
	DetachInstance(context.Context, SystemSessionIdentity, string, string) error
	InputInstance(context.Context, SystemSessionIdentity, string, string, []byte) error
	ResizeInstance(context.Context, SystemSessionIdentity, string, string, int, int) (int, int, error)
	OpenInstanceStream(context.Context, SystemSessionIdentity, string, int, int) (InstanceStream, error)
}

// InstanceStream is one user-scoped attachment to a terminal instance.
type InstanceStream interface {
	ID() string
	Read([]byte) (int, error)
	Close() error
}

type instanceExitCode interface {
	ExitCode() int
}

// InstanceUserResolver derives a system user from the authenticated web session.
type InstanceUserResolver func(*http.Request) (SystemSessionIdentity, bool)

// NewInstanceActionHandler creates the authenticated instance switcher actions.
func NewInstanceActionHandler(backend InstanceActionBackend, currentUser InstanceUserResolver, secretProviders ...func() ([]byte, error)) http.Handler {
	var secretFor func() ([]byte, error)
	var localSecret []byte
	if len(secretProviders) > 0 {
		secretFor = secretProviders[0]
	} else {
		localSecret, _ = randomCSRFSecret()
		secretFor = func() ([]byte, error) { return localSecret, nil }
	}
	return newInstanceActionHandler(backend, currentUser, secretFor, nil)
}

func NewInstanceActionHandlerWithCSRF(backend InstanceActionBackend, currentUser InstanceUserResolver, secretFor func() ([]byte, error), onCSRFFailure func(*http.Request)) http.Handler {
	return newInstanceActionHandler(backend, currentUser, secretFor, onCSRFFailure)
}

func newInstanceActionHandler(backend InstanceActionBackend, currentUser InstanceUserResolver, secretFor func() ([]byte, error), onCSRFFailure func(*http.Request)) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if backend == nil || currentUser == nil {
			http.Error(writer, "instance service unavailable", http.StatusServiceUnavailable)
			return
		}
		identity, authenticated := currentUser(request)
		if !authenticated || strings.TrimSpace(identity.Username) == "" || strings.TrimSpace(identity.RelayID) == "" {
			http.Error(writer, "authentication required", http.StatusUnauthorized)
			return
		}
		switch request.URL.Path {
		case "/server/instances":
			serveInstanceList(writer, request, backend, identity)
		case "/server/instances/create":
			serveInstanceCreate(writer, request, backend, identity, secretFor, onCSRFFailure)
		case "/server/instances/attach":
			serveInstanceAttach(writer, request, backend, identity, secretFor, onCSRFFailure)
		case "/server/instances/close":
			serveInstanceClose(writer, request, backend, identity, secretFor, onCSRFFailure)
		case "/server/instances/detach":
			serveInstanceDetach(writer, request, backend, identity, secretFor, onCSRFFailure)
		case "/server/instances/input":
			serveInstanceInput(writer, request, backend, identity, secretFor, onCSRFFailure)
		case "/server/instances/resize":
			serveInstanceResize(writer, request, backend, identity, secretFor, onCSRFFailure)
		case "/server/instances/stream":
			serveInstanceStream(writer, request, backend, identity)
		default:
			http.NotFound(writer, request)
		}
	})
}

func isInstanceActionPath(path string) bool {
	switch path {
	case "/server/instances", "/server/instances/create", "/server/instances/attach", "/server/instances/close", "/server/instances/detach", "/server/instances/input", "/server/instances/resize", "/server/instances/stream":
		return true
	default:
		return false
	}
}

func serveInstanceList(writer http.ResponseWriter, request *http.Request, backend InstanceActionBackend, identity SystemSessionIdentity) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.Header().Set("Allow", "GET, HEAD")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	instances, err := backend.ListInstances(request.Context(), identity)
	if err != nil {
		writeInstanceActionError(writer, err)
		return
	}
	if len(instances) > 64 {
		http.Error(writer, "instance service unavailable", http.StatusBadGateway)
		return
	}
	sort.Slice(instances, func(left, right int) bool {
		leftName, rightName := strings.ToLower(instances[left].ID), strings.ToLower(instances[right].ID)
		if leftName == rightName {
			return instances[left].ID < instances[right].ID
		}
		return leftName < rightName
	})
	for _, instance := range instances {
		if !instanceNamePattern.MatchString(instance.ID) || len(instance.Title) > 256 || len(instance.Surface) > 32 {
			http.Error(writer, "instance service unavailable", http.StatusBadGateway)
			return
		}
	}
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	if request.Method == http.MethodHead {
		writer.WriteHeader(http.StatusOK)
		return
	}
	if err := json.NewEncoder(writer).Encode(map[string]any{"instances": instances}); err != nil {
		return
	}
}

func serveInstanceCreate(writer http.ResponseWriter, request *http.Request, backend InstanceActionBackend, identity SystemSessionIdentity, secretFor func() ([]byte, error), onCSRFFailure func(*http.Request)) {
	if !validInstancePost(writer, request, secretFor, onCSRFFailure) {
		return
	}
	instance, err := backend.CreateInstance(request.Context(), identity)
	if err != nil {
		writeInstanceActionError(writer, err)
		return
	}
	if !instanceNamePattern.MatchString(instance.ID) {
		http.Error(writer, "instance service unavailable", http.StatusBadGateway)
		return
	}
	redirectInstanceAction(writer, request, "/?instance="+url.QueryEscape(instance.ID))
}

func serveInstanceAttach(writer http.ResponseWriter, request *http.Request, backend InstanceActionBackend, identity SystemSessionIdentity, secretFor func() ([]byte, error), onCSRFFailure func(*http.Request)) {
	if !validInstancePost(writer, request, secretFor, onCSRFFailure) {
		return
	}
	id := request.Form.Get("instance")
	if !instanceNamePattern.MatchString(id) {
		http.Error(writer, "invalid instance", http.StatusBadRequest)
		return
	}
	if err := backend.AttachInstance(request.Context(), identity, id); err != nil {
		writeInstanceActionError(writer, err)
		return
	}
	redirectInstanceAction(writer, request, "/?instance="+url.QueryEscape(id))
}

func serveInstanceClose(writer http.ResponseWriter, request *http.Request, backend InstanceActionBackend, identity SystemSessionIdentity, secretFor func() ([]byte, error), onCSRFFailure func(*http.Request)) {
	if !validInstancePost(writer, request, secretFor, onCSRFFailure) {
		return
	}
	id := request.Form.Get("instance")
	if !instanceNamePattern.MatchString(id) {
		http.Error(writer, "invalid instance", http.StatusBadRequest)
		return
	}
	if err := backend.CloseInstance(request.Context(), identity, id); err != nil {
		writeInstanceActionError(writer, err)
		return
	}
	redirectInstanceAction(writer, request, "/")
}

func serveInstanceDetach(writer http.ResponseWriter, request *http.Request, backend InstanceActionBackend, identity SystemSessionIdentity, secretFor func() ([]byte, error), onCSRFFailure func(*http.Request)) {
	if !validInstancePost(writer, request, secretFor, onCSRFFailure) {
		return
	}
	id := request.Form.Get("instance")
	streamID := request.Form.Get("stream_id")
	if !instanceNamePattern.MatchString(id) || !instanceStreamIDPattern.MatchString(streamID) {
		http.Error(writer, "invalid instance attachment", http.StatusBadRequest)
		return
	}
	if err := backend.DetachInstance(request.Context(), identity, id, streamID); err != nil {
		writeInstanceActionError(writer, err)
		return
	}
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(http.StatusNoContent)
}

func serveInstanceStream(writer http.ResponseWriter, request *http.Request, backend InstanceActionBackend, identity SystemSessionIdentity) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.Header().Set("Allow", "GET, HEAD")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	instance := request.URL.Query().Get("instance")
	if !instanceNamePattern.MatchString(instance) {
		http.Error(writer, "invalid instance", http.StatusBadRequest)
		return
	}
	if request.Method == http.MethodHead {
		instances, err := backend.ListInstances(request.Context(), identity)
		if err != nil {
			writeInstanceActionError(writer, err)
			return
		}
		found := false
		for _, current := range instances {
			if current.ID == instance {
				found = true
				break
			}
		}
		if !found {
			writeInstanceActionError(writer, ErrInstanceNotFound)
			return
		}
		setInstanceStreamHeaders(writer)
		writer.WriteHeader(http.StatusOK)
		return
	}
	stream, err := backend.OpenInstanceStream(request.Context(), identity, instance, 24, 80)
	if err != nil {
		writeInstanceActionError(writer, err)
		return
	}
	if stream == nil {
		http.Error(writer, "instance service unavailable", http.StatusBadGateway)
		return
	}
	defer func() { _ = stream.Close() }()
	if !instanceStreamIDPattern.MatchString(stream.ID()) {
		http.Error(writer, "instance service unavailable", http.StatusBadGateway)
		return
	}
	setInstanceStreamHeaders(writer)
	flusher, ok := writer.(http.Flusher)
	if !ok {
		http.Error(writer, "streaming unavailable", http.StatusInternalServerError)
		return
	}
	ready, err := json.Marshal(map[string]any{"stream_id": stream.ID()})
	if err != nil {
		return
	}
	if _, err := fmt.Fprintf(writer, "event: ready\ndata: %s\n\n", ready); err != nil {
		return
	}
	flusher.Flush()

	type outputResult struct {
		count int
		data  []byte
		err   error
	}
	results := make(chan outputResult, 1)
	go func() {
		buffer := make([]byte, 48*1024)
		for {
			count, readErr := stream.Read(buffer)
			result := outputResult{count: count, data: append([]byte(nil), buffer[:count]...), err: readErr}
			select {
			case results <- result:
			case <-request.Context().Done():
				return
			}
			if readErr != nil {
				return
			}
		}
	}()
	sequence := uint64(0)
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	output := make([]byte, 48*1024)
	for {
		select {
		case result := <-results:
			if result.count > 0 {
				copy(output, result.data)
				sequence++
				if !writeInstanceEvent(writer, flusher, "output", map[string]any{"stream_id": stream.ID(), "sequence": sequence, "data": base64.StdEncoding.EncodeToString(output[:result.count]), "eof": false}) {
					return
				}
			}
			if result.err != nil {
				sequence++
				final := map[string]any{"stream_id": stream.ID(), "sequence": sequence, "data": "", "eof": true}
				if process, ok := stream.(instanceExitCode); ok {
					final["exit_code"] = process.ExitCode()
				}
				writeInstanceEvent(writer, flusher, "output", final)
				return
			}
		case <-request.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := io.WriteString(writer, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func setInstanceStreamHeaders(writer http.ResponseWriter) {
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	writer.Header().Set("X-Accel-Buffering", "no")
	writer.Header().Set("X-Content-Type-Options", "nosniff")
}

func writeInstanceEvent(writer io.Writer, flusher http.Flusher, name string, value any) bool {
	data, err := json.Marshal(value)
	if err != nil {
		return false
	}
	if _, err := fmt.Fprintf(writer, "event: %s\ndata: %s\n\n", name, data); err != nil {
		return false
	}
	flusher.Flush()
	return true
}

func serveInstanceInput(writer http.ResponseWriter, request *http.Request, backend InstanceActionBackend, identity SystemSessionIdentity, secretFor func() ([]byte, error), onCSRFFailure func(*http.Request)) {
	if !validInstancePost(writer, request, secretFor, onCSRFFailure) {
		return
	}
	streamID := request.Form.Get("stream_id")
	instance := request.Form.Get("instance")
	data, err := base64.StdEncoding.DecodeString(request.Form.Get("data"))
	if !instanceNamePattern.MatchString(instance) || streamID != "" && !instanceStreamIDPattern.MatchString(streamID) || err != nil || len(data) > maxBrowserTerminalInput {
		http.Error(writer, "invalid terminal input", http.StatusBadRequest)
		return
	}
	if err := backend.InputInstance(request.Context(), identity, instance, streamID, data); err != nil {
		writeInstanceActionError(writer, err)
		return
	}
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(http.StatusNoContent)
}

func serveInstanceResize(writer http.ResponseWriter, request *http.Request, backend InstanceActionBackend, identity SystemSessionIdentity, secretFor func() ([]byte, error), onCSRFFailure func(*http.Request)) {
	if !validInstancePost(writer, request, secretFor, onCSRFFailure) {
		return
	}
	streamID := request.Form.Get("stream_id")
	instance := request.Form.Get("instance")
	rows, rowErr := strconv.Atoi(request.Form.Get("rows"))
	cols, colErr := strconv.Atoi(request.Form.Get("cols"))
	if !instanceNamePattern.MatchString(instance) || !instanceStreamIDPattern.MatchString(streamID) || rowErr != nil || colErr != nil || rows < 1 || rows > 1000 || cols < 1 || cols > 1000 {
		http.Error(writer, "invalid terminal size", http.StatusBadRequest)
		return
	}
	actualRows, actualCols, err := backend.ResizeInstance(request.Context(), identity, instance, streamID, rows, cols)
	if err != nil {
		writeInstanceActionError(writer, err)
		return
	}
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(writer).Encode(map[string]int{"rows": actualRows, "cols": actualCols}); err != nil {
		return
	}
}

func validInstancePost(writer http.ResponseWriter, request *http.Request, secretFor func() ([]byte, error), onCSRFFailure func(*http.Request)) bool {
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", "POST")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	request.Body = http.MaxBytesReader(writer, request.Body, 66*1024)
	if err := request.ParseForm(); err != nil {
		http.Error(writer, "invalid request", http.StatusBadRequest)
		return false
	}
	secret, err := secretFor()
	if err != nil || !validCSRF(request, secret) {
		if onCSRFFailure != nil {
			onCSRFFailure(request)
		}
		http.Error(writer, "invalid request", http.StatusForbidden)
		return false
	}
	return true
}

func redirectInstanceAction(writer http.ResponseWriter, request *http.Request, fallback string) {
	returnTo := strings.TrimSpace(request.Form.Get("return_to"))
	if returnTo == "" || !strings.HasPrefix(returnTo, "/") || strings.HasPrefix(returnTo, "//") || strings.ContainsAny(returnTo, "\\\r\n") {
		returnTo = fallback
	}
	http.Redirect(writer, request, returnTo, http.StatusSeeOther)
}

func writeInstanceActionError(writer http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInstanceNotFound):
		http.Error(writer, "instance not found", http.StatusNotFound)
	case errors.Is(err, ErrInstanceLimitReached):
		http.Error(writer, "instance limit reached", http.StatusConflict)
	case errors.Is(err, ErrInstanceBrokerUnavailable):
		http.Error(writer, "instance service unavailable", http.StatusServiceUnavailable)
	default:
		http.Error(writer, "instance action failed", http.StatusBadGateway)
	}
}
