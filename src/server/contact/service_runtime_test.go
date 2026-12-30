package contact

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/security"
)

func TestNewValidatesDependenciesAndBuildsContactRuntime(t *testing.T) {
	if _, err := New(context.Background(), Options{}); err == nil {
		t.Fatal("New accepted a missing database")
	}
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "contact.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if _, err := New(context.Background(), Options{Store: store}); err == nil {
		t.Fatal("New accepted a missing installation secret")
	}
	service := newRuntimeTestService(t, store)
	if !service.enabled() || service.tokens == nil {
		t.Fatal("New did not initialize the enabled service and contact tokens")
	}
}

func TestSubmitCompletesReviewBeforeSendingContactReport(t *testing.T) {
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "contact.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	service := newRuntimeTestService(t, store)
	service.options.Values = map[string]any{"contact": map[string]any{"abuse": map[string]any{"email": "abuse@example.test"}}}
	service.options.ResolveHost = func(*http.Request) string { return "example.test" }
	service.options.RouteExists = func(_ *http.Request, path string) bool { return path == "/legal/page" }
	sent := false
	service.options.Send = func(_ context.Context, recipient, replyTo, subject, body, kind string) error {
		sent = recipient == "abuse@example.test" && replyTo == "reporter@example.test" && strings.Contains(subject, "Report") && strings.Contains(body, "Details") && kind == "abuse"
		return nil
	}
	challenge := service.issueChallenge(context.Background())
	parts := strings.Fields(challenge.Question)
	if len(parts) != 5 {
		t.Fatalf("invalid challenge %q", challenge.Question)
	}
	left, leftErr := strconv.Atoi(parts[2])
	right, rightErr := strconv.Atoi(parts[4][:len(parts[4])-1])
	if leftErr != nil || rightErr != nil {
		t.Fatalf("parse challenge %q: %v %v", challenge.Question, leftErr, rightErr)
	}
	answer := left + right
	if parts[3] == "-" {
		answer = left - right
	}
	formToken, err := service.tokens.IssueForm()
	if err != nil {
		t.Fatal(err)
	}
	values := url.Values{
		"type": {"abuse"}, "name": {"Reporter"}, "email": {"reporter@example.test"},
		"reported_url": {"https://example.test/legal/page"}, "reason": {"other"},
		"subject": {"Report"}, "message": {"Details"}, "form_token": {formToken},
		"captcha_id": {challenge.ID}, "captcha_answer": {strconv.Itoa(answer)}, "step": {"submit"},
	}
	time.Sleep(formMinimumAge + 20*time.Millisecond)
	response := submitForm(service, values)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("form review status = %d, body=%s", response.Code, response.Body.String())
	}
	location, err := url.Parse(response.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	reviewToken := location.Query().Get("review")
	if reviewToken == "" {
		t.Fatalf("review redirect omitted token: %q", response.Header().Get("Location"))
	}
	time.Sleep(reviewMinimumAge + 20*time.Millisecond)
	values.Set("step", "confirm")
	values.Set("confirmed", "true")
	values.Set("review_token", reviewToken)
	response = submitForm(service, values)
	if response.Code != http.StatusSeeOther || !strings.Contains(response.Header().Get("Location"), "sent=1") || !sent {
		t.Fatalf("confirmed report response=%d location=%q sent=%t", response.Code, response.Header().Get("Location"), sent)
	}
}

func TestAPICompletesReviewBeforeSendingContactReport(t *testing.T) {
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "contact.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	service := newRuntimeTestService(t, store)
	service.options.Values = map[string]any{"contact": map[string]any{"abuse": map[string]any{"email": "abuse@example.test"}}}
	service.options.ResolveHost = func(*http.Request) string { return "example.test" }
	service.options.RouteExists = func(_ *http.Request, path string) bool { return path == "/legal/page" }
	sent := false
	service.options.Send = func(_ context.Context, recipient, replyTo, subject, body, kind string) error {
		sent = recipient == "abuse@example.test" && replyTo == "reporter@example.test" && strings.Contains(body, "Details") && kind == "abuse"
		return nil
	}
	challenge := service.issueChallenge(context.Background())
	parts := strings.Fields(challenge.Question)
	left, leftErr := strconv.Atoi(parts[2])
	right, rightErr := strconv.Atoi(parts[4][:len(parts[4])-1])
	if leftErr != nil || rightErr != nil {
		t.Fatalf("parse challenge %q: %v %v", challenge.Question, leftErr, rightErr)
	}
	answer := left + right
	if parts[3] == "-" {
		answer = left - right
	}
	formToken, err := service.tokens.IssueForm()
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{
		"type": "abuse", "name": "Reporter", "email": "reporter@example.test",
		"reported_url": "https://example.test/legal/page", "reason": "other", "subject": "Report",
		"message": "Details", "form_token": formToken, "captcha_id": challenge.ID,
		"captcha_answer": strconv.Itoa(answer),
	}
	time.Sleep(formMinimumAge + 20*time.Millisecond)
	first := callContactAPI(service, values)
	if first.Code != http.StatusOK {
		t.Fatalf("API review status = %d, body=%s", first.Code, first.Body.String())
	}
	var review struct {
		Data struct {
			ReviewToken string `json:"review_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &review); err != nil || review.Data.ReviewToken == "" {
		t.Fatalf("API review response has no token: %v %s", err, first.Body.String())
	}
	time.Sleep(reviewMinimumAge + 20*time.Millisecond)
	values["step"], values["confirmed"], values["review_token"] = "confirm", "true", review.Data.ReviewToken
	confirmed := callContactAPI(service, values)
	if confirmed.Code != http.StatusOK || !sent {
		t.Fatalf("API confirm status=%d sent=%t body=%s", confirmed.Code, sent, confirmed.Body.String())
	}
}

func TestPageForAndContactAPIExposeEnabledDisabledAndInvalidStates(t *testing.T) {
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "contact.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	service := newRuntimeTestService(t, store)
	request := httptest.NewRequest(http.MethodGet, "https://example.test/server/contact?type=abuse", nil)
	page := service.PageFor(request, "en", "abuse")
	if !page.Enabled || page.Type != "abuse" || page.FormToken == "" || page.Captcha.ID == "" || len(page.Fields) == 0 {
		t.Fatalf("contact page is incomplete: %#v", page)
	}
	service.options.EnabledFor = func() bool { return false }
	if page := service.PageFor(request, "en", "abuse"); page.Enabled {
		t.Fatal("disabled service returned an enabled page")
	}
	response := httptest.NewRecorder()
	service.API(response, httptest.NewRequest(http.MethodGet, "https://example.test/api/contact", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("disabled API GET status = %d", response.Code)
	}
	service.options.EnabledFor = nil
	service.options.Enabled = true
	for _, test := range []struct {
		method string
		body   string
		want   int
	}{
		{method: http.MethodGet, want: http.StatusOK},
		{method: http.MethodHead, want: http.StatusOK},
		{method: http.MethodPut, want: http.StatusMethodNotAllowed},
		{method: http.MethodPost, body: "{", want: http.StatusBadRequest},
		{method: http.MethodPost, body: `{} {}`, want: http.StatusBadRequest},
		{method: http.MethodPost, body: `{"type":"unknown"}`, want: http.StatusUnprocessableEntity},
	} {
		response := httptest.NewRecorder()
		service.API(response, httptest.NewRequest(test.method, "https://example.test/api/contact", strings.NewReader(test.body)))
		if response.Code != test.want {
			t.Errorf("API %s %q status = %d, want %d", test.method, test.body, response.Code, test.want)
		}
	}
	securityID := security.GenerateSecurityID(service.options.InstallationSecret, time.Now())
	page = service.PageFor(httptest.NewRequest(http.MethodGet, "https://example.test/server/contact?security_id="+securityID, nil), "en", "")
	if !page.SecurityMode || page.Type != "security" || page.FormToken == "" || page.Values["security_id"] != securityID {
		t.Fatalf("security contact context is incomplete: %#v", page)
	}
}

func newRuntimeTestService(t *testing.T, store *database.Store) *Service {
	t.Helper()
	service, err := New(context.Background(), Options{
		Enabled: true, Store: store, InstallationSecret: []byte(strings.Repeat("s", 32)),
		EncryptionKey: []byte(strings.Repeat("e", 32)), SuccessMessage: "Sent.",
	})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func submitForm(service *Service, values url.Values) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "https://example.test/server/contact", strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", "https://example.test")
	response := httptest.NewRecorder()
	service.Submit(response, request)
	return response
}

func callContactAPI(service *Service, values map[string]string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(values)
	request := httptest.NewRequest(http.MethodPost, "https://example.test/api/contact", strings.NewReader(string(body)))
	response := httptest.NewRecorder()
	service.API(response, request)
	return response
}
