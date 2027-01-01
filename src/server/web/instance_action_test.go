package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type instanceActionBackendStub struct {
	listedUser     string
	createdUser    string
	attachedUser   string
	attachedID     string
	closedUser     string
	closedID       string
	detachedUser   string
	detachedID     string
	detachedStream string
	inputUser      string
	inputStream    string
	inputData      []byte
	resizeUser     string
	resizeStream   string
	resizeRows     int
	resizeCols     int
	stream         InstanceStream
	err            error
}

func (backend *instanceActionBackendStub) ListInstances(_ context.Context, identity SystemSessionIdentity) ([]InstanceData, error) {
	backend.listedUser = identity.Username
	return []InstanceData{{ID: "Build", Title: "Build", Surface: "tui", StartedAt: time.Unix(100, 0).UTC()}}, backend.err
}

func (backend *instanceActionBackendStub) CreateInstance(_ context.Context, identity SystemSessionIdentity) (InstanceData, error) {
	backend.createdUser = identity.Username
	return InstanceData{ID: "NewBuild"}, backend.err
}

func (backend *instanceActionBackendStub) AttachInstance(_ context.Context, identity SystemSessionIdentity, id string) error {
	backend.attachedUser, backend.attachedID = identity.Username, id
	return backend.err
}

func (backend *instanceActionBackendStub) CloseInstance(_ context.Context, identity SystemSessionIdentity, id string) error {
	backend.closedUser, backend.closedID = identity.Username, id
	return backend.err
}

func (backend *instanceActionBackendStub) DetachInstance(_ context.Context, identity SystemSessionIdentity, instance, stream string) error {
	backend.detachedUser, backend.detachedID, backend.detachedStream = identity.Username, instance, stream
	return backend.err
}

func (backend *instanceActionBackendStub) InputInstance(_ context.Context, identity SystemSessionIdentity, instance, stream string, data []byte) error {
	backend.inputUser, backend.inputStream, backend.inputData = identity.Username, instance+":"+stream, append([]byte(nil), data...)
	return backend.err
}

func (backend *instanceActionBackendStub) ResizeInstance(_ context.Context, identity SystemSessionIdentity, instance, stream string, rows, cols int) (int, int, error) {
	backend.resizeUser, backend.resizeStream, backend.resizeRows, backend.resizeCols = identity.Username, instance+":"+stream, rows, cols
	return rows, cols, backend.err
}

func (backend *instanceActionBackendStub) OpenInstanceStream(_ context.Context, identity SystemSessionIdentity, id string, rows, cols int) (InstanceStream, error) {
	if identity.Username != "alice" || identity.RelayID != "relay-alice" || id != "Build" || rows != 24 || cols != 80 {
		return nil, errors.New("unexpected stream scope")
	}
	return backend.stream, backend.err
}

type instanceStreamStub struct {
	id     string
	reader *bytes.Reader
	closed bool
}

func (stream *instanceStreamStub) ID() string                      { return stream.id }
func (stream *instanceStreamStub) Read(buffer []byte) (int, error) { return stream.reader.Read(buffer) }
func (stream *instanceStreamStub) Close() error {
	stream.closed = true
	return nil
}

func TestInstanceActionRequiresResolvedSessionIdentity(t *testing.T) {
	backend := &instanceActionBackendStub{}
	handler := NewInstanceActionHandler(backend, func(*http.Request) (SystemSessionIdentity, bool) { return SystemSessionIdentity{}, false })
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/instances", nil))
	if response.Code != http.StatusUnauthorized || backend.listedUser != "" {
		t.Fatalf("status=%d listedUser=%q", response.Code, backend.listedUser)
	}
}

func TestInstanceListUsesOnlyResolvedUserAndIsNotCached(t *testing.T) {
	backend := &instanceActionBackendStub{}
	handler := NewInstanceActionHandler(backend, fixedInstanceUser("alice"), csrfTestSecretFor)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/instances", nil))
	if response.Code != http.StatusOK || backend.listedUser != "alice" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status=%d user=%q cache=%q", response.Code, backend.listedUser, response.Header().Get("Cache-Control"))
	}
	var body struct {
		Instances []InstanceData `json:"instances"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || len(body.Instances) != 1 || body.Instances[0].ID != "Build" {
		t.Fatalf("list body=%q error=%v", response.Body.String(), err)
	}
}

func TestInstanceListPageIsMountedThroughPublicHandler(t *testing.T) {
	inner := NewInstanceActionHandler(&instanceActionBackendStub{}, fixedInstanceUser("alice"), csrfTestSecretFor)
	handler := NewHandler(Options{
		IsAuthenticated: func(*http.Request) bool { return true },
		AuthFor: func(*http.Request, string) AuthPageData {
			return AuthPageData{Authenticated: true, Instances: []InstanceData{{ID: "Build", Title: "Build workspace", Surface: "TUI"}}, CreateURL: "/server/instances/create"}
		},
		InstanceAction: inner,
	})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/instances", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Build workspace") || !strings.Contains(response.Body.String(), "/server/instances/create") {
		t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
	}
}

func TestInstanceActionsRequireCSRFAndUseResolvedOwner(t *testing.T) {
	backend := &instanceActionBackendStub{}
	handler := NewInstanceActionHandler(backend, fixedInstanceUser("alice"), csrfTestSecretFor)
	withoutCSRF := httptest.NewRecorder()
	handler.ServeHTTP(withoutCSRF, httptest.NewRequest(http.MethodPost, "/server/instances/close", strings.NewReader("instance=Build&user=bob")))
	if withoutCSRF.Code != http.StatusForbidden || backend.closedUser != "" {
		t.Fatalf("missing CSRF status=%d closedUser=%q", withoutCSRF.Code, backend.closedUser)
	}
	response := postInstanceAction(handler, "/server/instances/close", "csrf_token="+csrfTestToken+"&instance=Build&user=bob")
	if response.Code != http.StatusSeeOther || backend.closedUser != "alice" || backend.closedID != "Build" {
		t.Fatalf("status=%d closed=%q/%q", response.Code, backend.closedUser, backend.closedID)
	}
}

func TestInstanceActionLogsCSRFFailure(t *testing.T) {
	var loggedPath string
	handler := NewInstanceActionHandlerWithCSRF(&instanceActionBackendStub{}, fixedInstanceUser("alice"), csrfTestSecretFor, func(request *http.Request) {
		loggedPath = request.URL.Path
	})
	response := postInstanceAction(handler, "/server/instances/close", "instance=Build")
	if response.Code != http.StatusForbidden || loggedPath != "/server/instances/close" {
		t.Fatalf("status=%d loggedPath=%q", response.Code, loggedPath)
	}
}

func TestInstanceCreateAndAttachRedirectToSelectedInstance(t *testing.T) {
	backend := &instanceActionBackendStub{}
	handler := NewInstanceActionHandler(backend, fixedInstanceUser("alice"), csrfTestSecretFor)
	create := postInstanceAction(handler, "/server/instances/create", "csrf_token="+csrfTestToken)
	if create.Code != http.StatusSeeOther || create.Header().Get("Location") != "/?instance=NewBuild" || backend.createdUser != "alice" {
		t.Fatalf("create status=%d location=%q user=%q", create.Code, create.Header().Get("Location"), backend.createdUser)
	}
	attach := postInstanceAction(handler, "/server/instances/attach", "csrf_token="+csrfTestToken+"&instance=Build")
	if attach.Code != http.StatusSeeOther || attach.Header().Get("Location") != "/?instance=Build" || backend.attachedUser != "alice" || backend.attachedID != "Build" {
		t.Fatalf("attach status=%d location=%q owner=%q id=%q", attach.Code, attach.Header().Get("Location"), backend.attachedUser, backend.attachedID)
	}
}

func TestInstanceActionRejectsCrossSiteRedirectAndInvalidNames(t *testing.T) {
	backend := &instanceActionBackendStub{}
	handler := NewInstanceActionHandler(backend, fixedInstanceUser("alice"), csrfTestSecretFor)
	response := postInstanceAction(handler, "/server/instances/attach", "csrf_token="+csrfTestToken+"&instance=../secret&return_to=https%3A%2F%2Fevil.example")
	if response.Code != http.StatusBadRequest || backend.attachedUser != "" {
		t.Fatalf("status=%d attachedUser=%q", response.Code, backend.attachedUser)
	}
	response = postInstanceAction(handler, "/server/instances/create", "csrf_token="+csrfTestToken+"&return_to=%2F%2Fevil.example")
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/?instance=NewBuild" {
		t.Fatalf("status=%d location=%q", response.Code, response.Header().Get("Location"))
	}
}

func TestInstanceDetachRequiresCSRFAndUsesResolvedOwner(t *testing.T) {
	backend := &instanceActionBackendStub{}
	handler := NewInstanceActionHandler(backend, fixedInstanceUser("alice"), csrfTestSecretFor)
	withoutCSRF := httptest.NewRecorder()
	handler.ServeHTTP(withoutCSRF, httptest.NewRequest(http.MethodPost, "/server/instances/detach", strings.NewReader("instance=Build&stream_id=s-1")))
	if withoutCSRF.Code != http.StatusForbidden || backend.detachedUser != "" {
		t.Fatalf("missing CSRF status=%d detachedUser=%q", withoutCSRF.Code, backend.detachedUser)
	}
	response := postInstanceAction(handler, "/server/instances/detach", "csrf_token="+csrfTestToken+"&instance=Build&stream_id=s-1&user=bob")
	if response.Code != http.StatusNoContent || backend.detachedUser != "alice" || backend.detachedID != "Build" || backend.detachedStream != "s-1" {
		t.Fatalf("status=%d detached=%q/%q/%q", response.Code, backend.detachedUser, backend.detachedID, backend.detachedStream)
	}
	invalid := postInstanceAction(handler, "/server/instances/detach", "csrf_token="+csrfTestToken+"&instance=../bad&stream_id=s-1")
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("invalid detach status=%d", invalid.Code)
	}
}

func TestInstanceInputAndResizeAreOwnerScopedAndValidated(t *testing.T) {
	backend := &instanceActionBackendStub{}
	handler := NewInstanceActionHandler(backend, fixedInstanceUser("alice"), csrfTestSecretFor)
	data := base64.StdEncoding.EncodeToString([]byte("hello\r\n"))
	input := postInstanceAction(handler, "/server/instances/input", "csrf_token="+csrfTestToken+"&instance=Build&stream_id=s-1&data="+url.QueryEscape(data)+"&user=bob")
	if input.Code != http.StatusNoContent || backend.inputUser != "alice" || backend.inputStream != "Build:s-1" || string(backend.inputData) != "hello\r\n" {
		t.Fatalf("input status=%d owner=%q stream=%q data=%q", input.Code, backend.inputUser, backend.inputStream, backend.inputData)
	}
	resize := postInstanceAction(handler, "/server/instances/resize", "csrf_token="+csrfTestToken+"&instance=Build&stream_id=s-1&rows=40&cols=120")
	if resize.Code != http.StatusOK || backend.resizeUser != "alice" || backend.resizeStream != "Build:s-1" || backend.resizeRows != 40 || backend.resizeCols != 120 {
		t.Fatalf("resize status=%d owner=%q size=%dx%d", resize.Code, backend.resizeUser, backend.resizeRows, backend.resizeCols)
	}
	noJavaScriptInput := postInstanceAction(handler, "/server/instances/input", "csrf_token="+csrfTestToken+"&instance=Build&data="+url.QueryEscape(data))
	if noJavaScriptInput.Code != http.StatusNoContent || backend.inputUser != "alice" || backend.inputStream != "Build:" {
		t.Fatalf("no-JavaScript input status=%d owner=%q stream=%q", noJavaScriptInput.Code, backend.inputUser, backend.inputStream)
	}
}

func TestInstanceStreamSendsReadyOutputAndEOFEvents(t *testing.T) {
	backend := &instanceActionBackendStub{stream: &instanceStreamStub{id: "s-1", reader: bytes.NewReader([]byte("terminal output"))}}
	handler := NewInstanceActionHandler(backend, fixedInstanceUser("alice"), csrfTestSecretFor)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/instances/stream?instance=Build", nil))
	body := response.Body.String()
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "text/event-stream; charset=utf-8" || !strings.Contains(body, "event: ready") || !strings.Contains(body, `"stream_id":"s-1"`) || !strings.Contains(body, `"eof":true`) {
		t.Fatalf("status=%d content-type=%q body=%q", response.Code, response.Header().Get("Content-Type"), body)
	}
	if !backend.stream.(*instanceStreamStub).closed {
		t.Fatal("stream was not closed after EOF")
	}
}

func TestInstanceStreamHEADDoesNotCreateAnAttachment(t *testing.T) {
	backend := &instanceActionBackendStub{}
	handler := NewInstanceActionHandler(backend, fixedInstanceUser("alice"), csrfTestSecretFor)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodHead, "/server/instances/stream?instance=Build", nil))
	if response.Code != http.StatusOK || response.Body.Len() != 0 || response.Header().Get("Content-Type") != "text/event-stream; charset=utf-8" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("HEAD status=%d body=%q headers=%v", response.Code, response.Body.String(), response.Header())
	}
	if backend.listedUser != "alice" || backend.stream != nil {
		t.Fatalf("HEAD did not stay read-only: listedUser=%q stream=%v", backend.listedUser, backend.stream)
	}
}

func TestInstanceActionPropagatesBrokerErrorsWithoutDetails(t *testing.T) {
	backend := &instanceActionBackendStub{err: ErrInstanceBrokerUnavailable}
	handler := NewInstanceActionHandler(backend, fixedInstanceUser("alice"), csrfTestSecretFor)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/instances", nil))
	if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "alice") {
		t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
	}
}

func fixedInstanceUser(user string) InstanceUserResolver {
	return func(*http.Request) (SystemSessionIdentity, bool) {
		return SystemSessionIdentity{Username: user, RelayID: "relay-" + user, TokenGeneration: 1}, user != ""
	}
}

func postInstanceAction(handler http.Handler, path, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: csrfTestToken})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

var _ io.Reader = (*bytes.Reader)(nil)
