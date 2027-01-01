package contact

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/security"
)

func TestSMTPMessageHeadersAndUTF8MultipartAlternative(t *testing.T) {
	settings := map[string]any{}
	messageBytes, err := buildSMTPMessage(settings, "recipient@example.test", "", "Résumé prêt", "Plain <script> text", "", nil, "sender@example.test", "Café Reports")
	if err != nil {
		t.Fatal(err)
	}
	message, err := mail.ReadMessage(strings.NewReader(string(messageBytes)))
	if err != nil {
		t.Fatalf("ReadMessage() error = %v", err)
	}
	from, err := mail.ParseAddress(message.Header.Get("From"))
	if err != nil || from.Name != "Café Reports" {
		t.Fatalf("decoded From name = %q, error = %v", from.Name, err)
	}
	decodedSubject, err := new(mime.WordDecoder).DecodeHeader(message.Header.Get("Subject"))
	if err != nil || decodedSubject != "Résumé prêt" {
		t.Fatalf("decoded subject = %q, error = %v", decodedSubject, err)
	}
	if message.Header.Get("Date") == "" || !strings.HasPrefix(message.Header.Get("Message-ID"), "<") || message.Header.Get("Auto-Submitted") != "auto-generated" || message.Header.Get("MIME-Version") != "1.0" {
		t.Fatalf("required headers missing: %#v", message.Header)
	}
	mediaType, parameters, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/alternative" {
		t.Fatalf("Content-Type = %q, error = %v", mediaType, err)
	}
	reader := multipart.NewReader(message.Body, parameters["boundary"])
	for index, wantType := range []string{"text/plain; charset=UTF-8", "text/html; charset=UTF-8"} {
		part, partErr := reader.NextPart()
		if partErr != nil {
			t.Fatalf("multipart part %d: %v", index, partErr)
		}
		if got := part.Header.Get("Content-Type"); !strings.EqualFold(got, wantType) {
			t.Fatalf("multipart part %d Content-Type = %q", index, got)
		}
		encoded, partErr := io.ReadAll(part)
		if partErr != nil {
			t.Fatal(partErr)
		}
		decoded := make([]byte, base64.StdEncoding.DecodedLen(len(encoded)))
		n, partErr := base64.StdEncoding.Decode(decoded, encoded)
		if partErr != nil {
			t.Fatalf("decode multipart part %d: %v", index, partErr)
		}
		content := string(decoded[:n])
		if index == 0 && content != "Plain <script> text" {
			t.Fatalf("plain part = %q", content)
		}
		if index == 1 && strings.Contains(content, "<script>") {
			t.Fatalf("HTML part did not escape user content: %q", content)
		}
	}
}

func TestHostAllowedUsesCurrentValidatedDomainList(t *testing.T) {
	service := &Service{options: Options{AllowedHosts: func() []string {
		return []string{"app.example.com", "alias.example.net"}
	}}}
	if !service.hostAllowed("alias.example.net", "") {
		t.Fatal("configured validated host was rejected")
	}
	if service.hostAllowed("unlisted.example.com", "") {
		t.Fatal("unlisted host was accepted")
	}
	if !service.hostAllowed("request.example.com", "request.example.com") {
		t.Fatal("resolved request host was rejected")
	}
}

func TestSMTPAutoDetectionUsesPriorityAndClearsFailedRuntime(t *testing.T) {
	runtime := NewSMTPRuntime()
	var attempts []string
	runtime.handshake = func(_ context.Context, host, port, _ string, _ bool) bool {
		attempts = append(attempts, host+":"+port)
		return host == "mail.example.test" && port == "465"
	}
	settings := map[string]any{"notify": map[string]any{"email": map[string]any{"smtp": map[string]any{"host": "", "port": 587, "tls": map[string]any{"mode": "auto"}}}}}
	candidates := []string{"127.0.0.1", "172.17.0.1", "192.0.2.1", "example.test", "203.0.113.5", "mail.example.test", "smtp.example.test"}
	host, port, available := runtime.Probe(context.Background(), settings, candidates)
	if !available || host != "mail.example.test" || port != "465" {
		t.Fatalf("Probe() = %q:%q, %t", host, port, available)
	}
	if len(attempts) != 17 || attempts[0] != "127.0.0.1:25" || attempts[1] != "127.0.0.1:465" || attempts[15] != "mail.example.test:25" || attempts[16] != "mail.example.test:465" {
		t.Fatalf("candidate attempts = %v", attempts)
	}
	settings["notify"].(map[string]any)["email"].(map[string]any)["smtp"].(map[string]any)["host"] = "configured.example.test"
	runtime.handshake = func(_ context.Context, host, port, _ string, _ bool) bool {
		return host == "configured.example.test" && port == "2525"
	}
	settings["notify"].(map[string]any)["email"].(map[string]any)["smtp"].(map[string]any)["port"] = "2525"
	if host, port, available = runtime.Probe(context.Background(), settings, candidates); !available || host != "configured.example.test" || port != "2525" {
		t.Fatalf("configured Probe() = %q:%q, %t", host, port, available)
	}
	settings["notify"].(map[string]any)["email"].(map[string]any)["smtp"].(map[string]any)["tls"].(map[string]any)["mode"] = "none"
	if runtime.AvailableFor(settings) {
		t.Fatal("SMTP availability survived a TLS mode change before a new probe")
	}
	runtime.handshake = func(context.Context, string, string, string, bool) bool { return false }
	if _, _, available = runtime.Probe(context.Background(), settings, candidates); available || runtime.Available() {
		t.Fatal("failed configured endpoint left SMTP available")
	}
}

func TestSMTPDetectionCandidateOrder(t *testing.T) {
	candidates := SMTPDetectionCandidates("mailhost.example.test", "203.0.113.7")
	if len(candidates) != 7 || candidates[0] != "127.0.0.1" || candidates[1] != "172.17.0.1" || candidates[3] != "mailhost.example.test" || candidates[4] != "203.0.113.7" || candidates[5] != "mail.mailhost.example.test" || candidates[6] != "smtp.mailhost.example.test" {
		t.Fatalf("SMTP detection candidates = %v", candidates)
	}
}

func TestSMTPPrivateTLSVerificationOnlyConfiguredIP(t *testing.T) {
	for _, test := range []struct {
		host       string
		configured bool
		wantSkip   bool
	}{
		{host: "10.1.2.3", configured: true, wantSkip: true},
		{host: "172.17.0.1", configured: true, wantSkip: true},
		{host: "192.168.1.1", configured: true, wantSkip: true},
		{host: "100.64.0.1", configured: true, wantSkip: true},
		{host: "127.0.0.1", configured: true, wantSkip: true},
		{host: "169.254.1.1", configured: true, wantSkip: true},
		{host: "::1", configured: true, wantSkip: true},
		{host: "fd00::1", configured: true, wantSkip: true},
		{host: "fe80::1", configured: true, wantSkip: true},
		{host: "127.0.0.1", configured: false},
		{host: "203.0.113.7", configured: true},
		{host: "mail.example.test", configured: true},
	} {
		if got := smtpTLSConfig(test.host, test.configured).InsecureSkipVerify; got != test.wantSkip {
			t.Errorf("smtpTLSConfig(%q, %t).InsecureSkipVerify = %t, want %t", test.host, test.configured, got, test.wantSkip)
		}
	}
}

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
		{method: http.MethodPost, body: `{"website":""}`, want: http.StatusUnprocessableEntity},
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

func TestContactAPIHeadDoesNotIssueFormOrCaptchaState(t *testing.T) {
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "contact-head.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	service := newRuntimeTestService(t, store)
	response := httptest.NewRecorder()
	service.API(response, httptest.NewRequest(http.MethodHead, "https://example.test/api/contact?type=abuse", nil))
	if response.Code != http.StatusOK || response.Body.Len() != 0 || response.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("HEAD contact API = %d %#v %q", response.Code, response.Header(), response.Body.String())
	}
	var challenges int
	if err := store.Read(context.Background(), func(query database.ReadQuerier) error {
		return query.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM captcha_challenges").Scan(&challenges)
	}); err != nil {
		t.Fatal(err)
	}
	if challenges != 0 {
		t.Fatalf("HEAD contact API created %d CAPTCHA challenges", challenges)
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
