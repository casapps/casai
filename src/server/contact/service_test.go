package contact

import (
	"bufio"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/security"
)

func TestValidFieldsRequiresTypeSpecificData(t *testing.T) {
	base := map[string]string{"type": "abuse", "name": "Reporter", "email": "reporter@example.test", "reported_url": "https://example.test/page", "reason": "terms_violation", "subject": "Report", "message": "A report"}
	if !validFields("abuse", base) {
		t.Fatal("valid abuse report was rejected")
	}
	delete(base, "reason")
	if validFields("abuse", base) {
		t.Fatal("abuse report without a reason was accepted")
	}
	dmca := map[string]string{"type": "dmca", "name": "Reporter", "email": "reporter@example.test", "reported_url": "https://example.test/page", "copyrighted_work": "Work", "good_faith": "true", "accuracy": "true", "signature": "Reporter", "subject": "Notice", "message": "Notice body"}
	if !validFields("dmca", dmca) {
		t.Fatal("complete DMCA notice was rejected")
	}
	dmca["accuracy"] = "false"
	if validFields("dmca", dmca) {
		t.Fatal("DMCA notice without the accuracy statement was accepted")
	}
}

func TestValidFieldsRejectsMultipleEmailAddressesAndUnexpectedFields(t *testing.T) {
	values := map[string]string{"type": "privacy", "name": "Reporter", "email": "one@example.test, two@example.test", "request_kind": "access", "subject": "Request", "message": "Please provide my data"}
	if validFields("privacy", values) {
		t.Fatal("multiple email addresses were accepted")
	}
	values["email"] = "one@example.test"
	values["other"] = "unexpected"
	if validFields("privacy", values) {
		t.Fatal("unexpected form field was accepted")
	}
}

func TestSecurityReportFieldsAndReviewDigestCoverReportData(t *testing.T) {
	values := map[string]string{
		"type": "security", "security_id": "0123456789abcdef", "name": "Reporter", "email": "one@example.test",
		"component": "api", "severity": "high", "vulnerability_summary": "Access control issue",
		"steps_to_reproduce": "Step one", "impact": "Data exposure", "credit_preference": "no", "coordinated_agreement": "true",
	}
	if !validFields("security", values) {
		t.Fatal("complete security report was rejected")
	}
	before := normalizedFields(values)
	values["impact"] = "Changed impact"
	if before == normalizedFields(values) {
		t.Fatal("security report impact is not covered by the review digest")
	}
	values["impact"] = "Data exposure"
	values["component"] = "unknown"
	if validFields("security", values) {
		t.Fatal("unknown security component was accepted")
	}
	values["component"] = "api"
	values["researcher_gpg"] = "https://keys.example.test/" + strings.Repeat("a", 2049)
	if validFields("security", values) {
		t.Fatal("HTTPS key URL above its conditional limit was accepted")
	}
}

func TestValidSecurityIDAcceptsPreviousInstallationSecretDuringGrace(t *testing.T) {
	previous := []byte(strings.Repeat("p", 32))
	current := []byte(strings.Repeat("c", 32))
	securityID := security.GenerateSecurityID(previous, time.Now())
	service := &Service{options: Options{InstallationSecret: current, PreviousInstallationSecret: previous, PreviousInstallationSecretUntil: time.Now().Add(7 * 24 * time.Hour)}}
	if !service.validSecurityID(securityID) {
		t.Fatal("previous installation secret was rejected during grace")
	}
	service.options.PreviousInstallationSecretUntil = time.Now().Add(-time.Second)
	if service.validSecurityID(securityID) {
		t.Fatal("previous installation secret was accepted after grace")
	}
}

func TestIncompleteCaptchaProviderWarnsWithOnlyMissingKeysAndFallsBack(t *testing.T) {
	var warnings []string
	service := &Service{options: Options{
		CaptchaProvider: "recaptcha",
		Values:          map[string]any{"page": map[string]any{"contact": map[string]any{"captcha": "recaptcha"}}},
		LogWarning:      func(key string) { warnings = append(warnings, key) },
	}}
	service.warnMissingCaptchaKeys()
	provider, _, _ := service.captchaConfig()
	if provider != "simple" {
		t.Fatalf("provider = %q, want simple", provider)
	}
	if strings.Join(warnings, ",") != "page.contact.captcha.site_key,page.contact.captcha.secret_key" {
		t.Fatalf("warnings = %q", strings.Join(warnings, ","))
	}
}

func TestSecurityReportCreditIsNullUnlessPublicCreditWasChosen(t *testing.T) {
	service := &Service{}
	if got := service.reportCredit(map[string]string{"credit_preference": "no"}); got != nil {
		t.Fatalf("no-credit value = %#v, want SQL NULL", got)
	}
	if got := service.reportCredit(map[string]string{"credit_preference": "anon"}); got != nil {
		t.Fatalf("anonymous value = %#v, want SQL NULL", got)
	}
	if got := service.reportCredit(map[string]string{"credit_preference": "name", "name": "Researcher"}); got != "Researcher" {
		t.Fatalf("name credit = %#v", got)
	}
}

func TestReportedURLRequiresRouterMatch(t *testing.T) {
	request := httptest.NewRequest("POST", "https://example.test/server/contact", nil)
	values := map[string]string{
		"reported_url": "https://example.test/legal/page",
		"name":         "Reporter", "email": "reporter@example.test", "subject": "Report", "message": "Details",
	}
	service := &Service{options: Options{Values: map[string]any{}, RouteExists: func(_ *http.Request, path string) bool { return path == "/legal/page" }}}
	if !service.validContent(request, "abuse", values, "example.test") {
		t.Fatal("router-matched reported URL was rejected")
	}
	service.options.RouteExists = func(_ *http.Request, _ string) bool { return false }
	if service.validContent(request, "abuse", values, "example.test") {
		t.Fatal("unmatched reported URL was accepted")
	}
	values["message"] = "<b>markup</b>"
	if service.contentFailureReason(values) != "markup" {
		t.Fatal("markup rejection was not classified as markup")
	}
}

func TestBrowserErrorStateIsCSRFBoundAndOneUse(t *testing.T) {
	service := &Service{pending: make(map[string]pendingForm)}
	request := httptest.NewRequest(http.MethodGet, "/server/contact", nil)
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: strings.Repeat("a", 64)})
	if !service.storeError("error-token", map[string]string{"type": "privacy"}, "request_kind", request) {
		t.Fatal("error state was not stored")
	}
	wrong := httptest.NewRequest(http.MethodGet, "/server/contact?error_token=error-token", nil)
	wrong.AddCookie(&http.Cookie{Name: "csrf_token", Value: strings.Repeat("b", 64)})
	if _, ok := service.takeError("error-token", wrong); ok {
		t.Fatal("error state was accepted with a different CSRF cookie")
	}
	if _, ok := service.takeError("error-token", request); !ok {
		t.Fatal("error state was rejected for its original CSRF cookie")
	}
	if _, ok := service.takeError("error-token", request); ok {
		t.Fatal("error state was reusable")
	}
}

func TestSecurityFieldsDoNotExposeOrdinaryContactFields(t *testing.T) {
	fields := securityFields("0123456789abcdef")
	for _, field := range fields {
		if field.Name == "subject" || field.Name == "message" || field.Name == "type" {
			t.Fatalf("security form contains ordinary contact field %q", field.Name)
		}
	}
	if fields[len(fields)-1].Name != "security_id" {
		t.Fatal("security ID is not retained as a hidden validation field")
	}
}

func TestContactAPIDescriptorsPublishConditionalShapeAndNullLimits(t *testing.T) {
	encoded, err := json.Marshal(apiFields())
	if err != nil {
		t.Fatal(err)
	}
	body := string(encoded)
	if !strings.Contains(body, `"required_when":{"field":"type","in":["abuse","dmca"]}`) {
		t.Fatalf("reported_url condition has wrong shape: %s", body)
	}
	if !strings.Contains(body, `"max_length":null`) || !strings.Contains(body, `"max_length_when":null`) {
		t.Fatalf("unbounded fields do not publish null limits: %s", body)
	}
	securityFields, err := json.Marshal(securityAPIFields("0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(securityFields), `"max_length_when":[{"prefix":"https://","max_length":2048}]`) {
		t.Fatalf("researcher key conditional limit is missing: %s", securityFields)
	}
}

func TestEncryptUsesAuthenticatedAESGCM(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	plaintext := []byte("report details")
	ciphertext, err := encrypt(key, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := gcm.Open(nil, ciphertext[:gcm.NonceSize()], ciphertext[gcm.NonceSize():], nil)
	if err != nil || string(opened) != string(plaintext) {
		t.Fatalf("encrypted payload did not authenticate and decrypt: %v", err)
	}
}

func TestResearcherKeyURLRejectsPrivateAddressBeforeFetching(t *testing.T) {
	service := &Service{}
	if _, err := service.loadResearcherKey(context.Background(), "https://127.0.0.1/pgp-key.asc"); err == nil {
		t.Fatal("private-address researcher key URL was accepted")
	}
}

func TestResearcherKeyAddressRejectsReservedNetworks(t *testing.T) {
	for _, value := range []string{"100.64.0.1", "192.0.2.1", "198.18.0.1", "2001:db8::1", "::1"} {
		address, err := netip.ParseAddr(value)
		if err != nil {
			t.Fatal(err)
		}
		if isPublicResearcherKeyAddress(address) {
			t.Errorf("researcher key address %s was accepted", value)
		}
	}
	address, err := netip.ParseAddr("8.8.8.8")
	if err != nil || !isPublicResearcherKeyAddress(address) {
		t.Fatalf("public address classification = %t, error = %v", isPublicResearcherKeyAddress(address), err)
	}
}

func TestRenderContactEmailTemplateUsesOverrideAndRejectsUnknownVariables(t *testing.T) {
	directory := t.TempDir()
	templateDirectory := filepath.Join(directory, "template", "email")
	if err := os.MkdirAll(templateDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(templateDirectory, "security_report_status")
	if err := os.WriteFile(path, []byte("Subject: Update {tracking_id}\n---\nStatus: {status}; CVE: {cve_id}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	variables := map[string]string{"tracking_id": "sec_0123456789abcdef", "status": "Triaged", "cve_id": "CVE-2026-1234"}
	subject, body, err := renderContactEmailTemplate(directory, "security_report_status", "Fallback", "Fallback body", variables)
	if err != nil || subject != "Update sec_0123456789abcdef" || body != "Status: Triaged; CVE: CVE-2026-1234\n" {
		t.Fatalf("rendered contact template = (%q, %q, %v)", subject, body, err)
	}
	if _, _, err := substituteContactTemplate("Subject", "{report_body}", variables); err == nil {
		t.Fatal("unknown security report template variable was accepted")
	}
}

func TestSendSecurityReportStatusNoticeUsesStoredResearcherContact(t *testing.T) {
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "contact-status.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	service := newRuntimeTestService(t, store)
	trackingID := "sec_0123456789abcdef"
	contactData, err := json.Marshal(map[string]string{"email": "researcher@example.test", "researcher_gpg": ""})
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := encrypt(service.options.EncryptionKey, contactData)
	if err != nil {
		t.Fatal(err)
	}
	table, err := store.TableName("security_reports")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO "+table+" (tracking_id, id_window, severity, component, body_enc, body_alg, contact_enc, researcher_language, token_hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)", trackingID, 1, "high", "api", []byte("encrypted report"), "aes-256-gcm", encrypted, "en", strings.Repeat("a", 64))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var recipient, subject, body, kind string
	service.options.Send = func(_ context.Context, to, _, messageSubject, messageBody, messageKind string) error {
		recipient, subject, body, kind = to, messageSubject, messageBody, messageKind
		return nil
	}
	sent, err := service.SendSecurityReportStatusNotice(context.Background(), trackingID, "triaged", "CVE-2026-1234")
	if err != nil || !sent {
		t.Fatalf("status notice sent=%t error=%v", sent, err)
	}
	if recipient != "researcher@example.test" || !strings.Contains(subject, trackingID) || !strings.Contains(body, trackingID) || !strings.Contains(body, "Triaged") || !strings.Contains(body, "CVE-2026-1234") || strings.Contains(body, "encrypted report") || kind != "security_report_status" {
		t.Fatalf("status notice contains unexpected data: recipient=%q subject=%q body=%q kind=%q", recipient, subject, body, kind)
	}
}

func TestContactTypeValidationAndFirstInvalidField(t *testing.T) {
	reports := []struct {
		typeName string
		values   map[string]string
	}{
		{"abuse", map[string]string{"name": "Reporter", "email": "reporter@example.test", "subject": "Report", "message": "Details", "reported_url": "https://example.test/page", "reason": "terms_violation"}},
		{"dmca", map[string]string{"name": "Reporter", "email": "reporter@example.test", "subject": "Notice", "message": "Details", "reported_url": "https://example.test/page", "copyrighted_work": "Work", "good_faith": "true", "accuracy": "true", "signature": "Reporter"}},
		{"privacy", map[string]string{"name": "Reporter", "email": "reporter@example.test", "subject": "Request", "message": "Details", "request_kind": "access"}},
	}
	for _, report := range reports {
		if !validFields(report.typeName, report.values) || invalidField(report.typeName, report.values) != "form" {
			t.Errorf("valid %s report failed validation: %v", report.typeName, report.values)
		}
		unexpected := make(map[string]string, len(report.values)+1)
		for key, value := range report.values {
			unexpected[key] = value
		}
		unexpected["unexpected"] = "value"
		if validFields(report.typeName, unexpected) {
			t.Errorf("%s report accepted an unknown field", report.typeName)
		}
	}
	if invalidField("unknown", map[string]string{}) != "type" || validFields("unknown", map[string]string{}) {
		t.Fatal("unknown report type was not rejected")
	}
	if invalidField("privacy", map[string]string{"name": "Reporter"}) != "email" {
		t.Fatal("missing privacy email was not identified first")
	}
	privacy := reports[2].values
	privacy["email"] = "Reporter <reporter@example.test>"
	if validFields("privacy", privacy) || invalidField("privacy", privacy) != "email" {
		t.Fatal("display-name email was accepted")
	}
	privacy["email"] = "reporter@example.test"
	privacy["request_kind"] = "unknown"
	if validFields("privacy", privacy) || invalidField("privacy", privacy) != "request_kind" {
		t.Fatal("unknown privacy request was accepted")
	}
	privacy["request_kind"] = "access"
	privacy["subject"] = strings.Repeat("x", 201)
	if invalidField("privacy", privacy) != "subject" {
		t.Fatal("oversized subject was accepted")
	}
	if validFields("abuse", map[string]string{"name": "Reporter", "email": "reporter@example.test", "subject": "Report", "message": "Details", "reported_url": "https://example.test/page", "reason": "unknown"}) {
		t.Fatal("unknown abuse reason was accepted")
	}
	dmca := reports[1].values
	dmca["good_faith"] = "false"
	if invalidField("dmca", dmca) != "good_faith" {
		t.Fatal("missing DMCA good-faith statement was accepted")
	}
}

func TestSecurityReportValidationRejectsUnsafeAndInvalidValues(t *testing.T) {
	values := map[string]string{
		"name": "Researcher", "email": "researcher@example.test", "component": "api", "severity": "high",
		"vulnerability_summary": "Access issue", "steps_to_reproduce": "Step one", "impact": "Data exposure",
		"credit_preference": "no", "coordinated_agreement": "true", "security_id": "valid-id",
	}
	if !validFields("security", values) || invalidField("security", values) != "form" {
		t.Fatal("valid security report failed validation")
	}
	for _, test := range []struct {
		field string
		value string
		want  string
	}{
		{"severity", "urgent", "severity"},
		{"component", "database", "component"},
		{"credit_preference", "public", "credit_preference"},
		{"disclosure_days", "0", "disclosure_days"},
		{"cve_requested", "yes", "cve_requested"},
		{"coordinated_agreement", "false", "coordinated_agreement"},
	} {
		copyValues := make(map[string]string, len(values)+1)
		for key, value := range values {
			copyValues[key] = value
		}
		copyValues[test.field] = test.value
		if invalidField("security", copyValues) != test.want || validFields("security", copyValues) {
			t.Errorf("invalid security %s value was accepted", test.field)
		}
	}
	for _, test := range []struct {
		field string
		value string
	}{
		{"component", "other"},
		{"credit_preference", "handle"},
	} {
		copyValues := make(map[string]string, len(values)+1)
		for key, value := range values {
			copyValues[key] = value
		}
		copyValues[test.field] = test.value
		if validFields("security", copyValues) {
			t.Errorf("security report accepted %s without its conditional value", test.field)
		}
	}
	for _, unsafe := range []string{"bad\x00value", "bad\u200bvalue", "bad\x01value", string([]byte{0xff})} {
		copyValues := make(map[string]string, len(values))
		for key, value := range values {
			copyValues[key] = value
		}
		copyValues["impact"] = unsafe
		if validFields("security", copyValues) {
			t.Errorf("security report accepted unsafe text %q", unsafe)
		}
	}
}

func TestSecurityReportStatusTransitionsOnlyMoveForward(t *testing.T) {
	for _, test := range []struct {
		current string
		next    string
		want    bool
	}{
		{current: "received", next: "triaged", want: true},
		{current: "received", next: "wont_fix", want: true},
		{current: "triaged", next: "received", want: false},
		{current: "patching", next: "disclosed", want: true},
		{current: "disclosed", next: "patching", want: false},
		{current: "wont_fix", next: "wont_fix", want: true},
		{current: "unknown", next: "received", want: false},
	} {
		if got := validSecurityStatusTransition(test.current, test.next); got != test.want {
			t.Errorf("validSecurityStatusTransition(%q, %q) = %t, want %t", test.current, test.next, got, test.want)
		}
	}
}

func TestContactPendingStateAndStrikeBan(t *testing.T) {
	service := &Service{pending: make(map[string]pendingForm), strikes: make(map[string][]time.Time), banned: make(map[string]time.Time), blocked: map[string]uint64{"captcha": 3}}
	if service.BlockedTotal("captcha") != 3 || service.BlockedTotal("unknown") != 0 {
		t.Fatal("blocked reason counters returned incorrect totals")
	}
	values := map[string]string{"review_token": "review-one", "message": "submitted"}
	service.storePending(values, "d", "message")
	pending, ok := service.getPending("review-one")
	if !ok || pending.flag != "d" || pending.errorField != "message" || pending.values["message"] != "submitted" {
		t.Fatalf("pending review = %+v, found %t", pending, ok)
	}
	values["message"] = "changed after storing"
	if pending.values["message"] != "submitted" {
		t.Fatal("pending review retained mutable caller values")
	}
	request := httptest.NewRequest(http.MethodPost, "https://example.test/server/contact", nil)
	for range 3 {
		service.strike(request)
	}
	_, reason := service.rateCheck(request, "researcher@example.test", false)
	if reason != "banned" {
		t.Fatalf("third strike returned rate-limit reason %q", reason)
	}
}

func TestSMTPTextAndAttachmentDelivery(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	received := make(chan string, 2)
	go func() {
		for {
			connection, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer func() { _ = connection.Close() }()
				reader := bufio.NewScanner(connection)
				writer := bufio.NewWriter(connection)
				if _, writeErr := writer.WriteString("220 local test server\r\n"); writeErr != nil || writer.Flush() != nil {
					return
				}
				var message strings.Builder
				dataMode := false
				for reader.Scan() {
					line := reader.Text()
					if dataMode {
						if line == "." {
							received <- message.String()
							dataMode = false
							if _, writeErr := writer.WriteString("250 message accepted\r\n"); writeErr != nil || writer.Flush() != nil {
								return
							}
							continue
						}
						message.WriteString(line + "\n")
						continue
					}
					response := "250 OK\r\n"
					switch {
					case strings.HasPrefix(line, "EHLO "):
						response = "250-localhost\r\n250 OK\r\n"
					case line == "DATA":
						dataMode = true
						response = "354 end with dot\r\n"
					case line == "QUIT":
						response = "221 bye\r\n"
					}
					if _, writeErr := writer.WriteString(response); writeErr != nil || writer.Flush() != nil {
						return
					}
					if line == "QUIT" {
						return
					}
				}
			}()
		}
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	settings := map[string]any{"notify": map[string]any{"email": map[string]any{
		"smtp": map[string]any{"host": "", "port": port, "tls": map[string]any{"mode": "none"}},
		"from": map[string]any{"address": "noreply@example.test", "name": "CasAI Reports"},
	}}}
	runtime := NewSMTPRuntime()
	runtime.set("127.0.0.1", strconv.Itoa(port), "none")
	ctx := context.Background()
	if err := sendSMTPTextWithRuntime(settings, ctx, "moderator@example.test", "reporter@example.test", "Report Injected: no", "Report body", runtime); err != nil {
		t.Fatalf("sendSMTPText() error = %v", err)
	}
	if err := sendSMTPAttachmentWithRuntime(settings, ctx, "moderator@example.test", "Encrypted report", "Encrypted notice", "security-report.asc", []byte("ciphertext"), runtime); err != nil {
		t.Fatalf("sendSMTPAttachment() error = %v", err)
	}
	if err := sendSMTPTextWithRuntime(settings, ctx, "moderator@example.test", "reporter@example.test", "Report\nBcc: attacker@example.test", "Report body", runtime); err == nil {
		t.Fatal("SMTP message with a line break in its subject was accepted")
	}
	textMessage, attachmentMessage := <-received, <-received
	if !strings.Contains(textMessage, "Subject: Report Injected: no") || !strings.Contains(textMessage, "Date: ") || !strings.Contains(textMessage, "Message-ID: <") || !strings.Contains(textMessage, "Auto-Submitted: auto-generated") || !strings.Contains(textMessage, "multipart/alternative") || !strings.Contains(textMessage, "Reply-To: <reporter@example.test>") {
		t.Fatalf("text mail was not formatted safely: %s", textMessage)
	}
	if !strings.Contains(attachmentMessage, "multipart/mixed") || !strings.Contains(attachmentMessage, "multipart/alternative") || !strings.Contains(attachmentMessage, "security-report.asc") || !strings.Contains(attachmentMessage, "Y2lwaGVydGV4dA==") || !strings.Contains(attachmentMessage, "Auto-Submitted: auto-generated") {
		t.Fatalf("attachment mail is incomplete: %s", attachmentMessage)
	}
	if err := sendSMTPText(map[string]any{}, ctx, "bad recipient", "", "subject", "body"); err == nil {
		t.Fatal("unconfigured SMTP sender was accepted")
	}
	if err := sendSMTPTextWithRuntime(settings, ctx, "moderator@example.test", "", "subject", "body", NewSMTPRuntime()); err == nil {
		t.Fatal("unavailable runtime SMTP endpoint was accepted")
	}
}

func TestImplicitTLSSMTPDialHonorsCallerCancellation(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	accepted := make(chan struct{})
	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr == nil {
			close(accepted)
			defer func() { _ = connection.Close() }()
			buffer := make([]byte, 1)
			_, _ = connection.Read(buffer)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	settings := map[string]any{"notify": map[string]any{"email": map[string]any{"smtp": map[string]any{"host": "127.0.0.1", "port": fmt.Sprint(listener.Addr().(*net.TCPAddr).Port), "tls": map[string]any{"mode": "tls"}}}}}
	err = sendSMTPMessage(settings, ctx, "to@example.test", "from@example.test", "127.0.0.1", fmt.Sprint(listener.Addr().(*net.TCPAddr).Port), "", "", []byte("Subject: test\r\n\r\nbody\r\n"))
	if err == nil {
		t.Fatal("sendSMTPMessage() succeeded without a TLS server")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("implicit TLS send took %s after caller cancellation", elapsed)
	}
	select {
	case <-accepted:
	case <-time.After(time.Second):
		t.Fatal("SMTP connection was not accepted")
	}
}

func TestSMTPAutoModeNeverSendsCredentialsWithoutTLS(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	commands := make(chan string, 4)
	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer func() { _ = connection.Close() }()
		reader := bufio.NewScanner(connection)
		writer := bufio.NewWriter(connection)
		_, _ = writer.WriteString("220 local relay\r\n")
		_ = writer.Flush()
		for reader.Scan() {
			line := reader.Text()
			commands <- line
			if strings.HasPrefix(line, "EHLO ") {
				_, _ = writer.WriteString("250-localhost\r\n250 OK\r\n")
			} else {
				_, _ = writer.WriteString("221 bye\r\n")
			}
			_ = writer.Flush()
			if line == "QUIT" {
				return
			}
		}
	}()
	settings := map[string]any{"notify": map[string]any{"email": map[string]any{
		"smtp": map[string]any{"host": "127.0.0.1", "port": listener.Addr().(*net.TCPAddr).Port, "tls": map[string]any{"mode": "auto"}, "user": "mailer", "password": "secret"},
		"from": map[string]any{"address": "noreply@example.test"},
	}}}
	err = sendSMTPText(settings, context.Background(), "recipient@example.test", "", "Subject", "Body")
	if err == nil || !strings.Contains(err.Error(), "requires TLS") {
		t.Fatalf("sendSMTPText() error = %v, want TLS-required failure", err)
	}
	for {
		select {
		case command := <-commands:
			if strings.HasPrefix(command, "AUTH ") {
				t.Fatal("SMTP credentials were sent without TLS")
			}
		default:
			return
		}
	}
}

func TestContactReviewRedirectAndSecurityStatusPages(t *testing.T) {
	secret := []byte(strings.Repeat("s", 32))
	tokens, err := security.NewContactTokens(secret, nil)
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{
		options:    Options{Enabled: true, InstallationSecret: secret, SuccessMessage: "Report received."},
		tokens:     tokens,
		pending:    make(map[string]pendingForm),
		blocked:    make(map[string]uint64),
		strikes:    make(map[string][]time.Time),
		banned:     make(map[string]time.Time),
		duplicates: make(map[string]time.Time),
	}
	securityID := security.GenerateSecurityID(secret, time.Now())
	if !service.validSecurityID(securityID) || service.validSecurityID("invalid") {
		t.Fatal("security identifier validation returned an incorrect result")
	}
	service.options.Values = map[string]any{"i18n": map[string]any{"default_language": "fr"}}
	request := httptest.NewRequest(http.MethodGet, "https://example.test/server/contact", nil)
	if got := service.researcherLanguage(request); got != "fr" {
		t.Fatalf("configured researcher language = %q", got)
	}
	request.Header.Set("Accept-Language", "es-MX, en;q=0.8")
	if got := service.researcherLanguage(request); got != "es" {
		t.Fatalf("Accept-Language researcher language = %q", got)
	}
	request.AddCookie(&http.Cookie{Name: "lang", Value: "de"})
	if got := service.researcherLanguage(request); got != "de" {
		t.Fatalf("language cookie preference = %q", got)
	}
	if got := service.reportComponent(map[string]string{"component": "other", "component_other": "  storage  "}); got != "storage" {
		t.Fatalf("other component = %q", got)
	}
	if got := sanitizeComponent("  database\nservice  "); got != "databaseservice" {
		t.Fatalf("sanitized component = %q", got)
	}

	values := url.Values{
		"type": {"abuse"}, "name": {"Reporter"}, "email": {"reporter@example.test"},
		"subject": {"Report"}, "message": {"Please review this report"},
		"reported_url": {"https://example.test/page"}, "reason": {"terms_violation"},
	}
	reviewRequest := httptest.NewRequest(http.MethodPost, "https://example.test/server/contact", nil)
	reviewRequest.PostForm = values
	reviewResponse := httptest.NewRecorder()
	service.htmlError(reviewResponse, reviewRequest, http.StatusBadRequest, "review")
	if reviewResponse.Code != http.StatusSeeOther {
		t.Fatalf("review validation response = %d", reviewResponse.Code)
	}
	reviewURL, err := url.Parse(reviewResponse.Header().Get("Location"))
	if err != nil || reviewURL.Query().Get("review") == "" {
		t.Fatalf("review redirect = %q, %v", reviewResponse.Header().Get("Location"), err)
	}
	page := service.PageFor(httptest.NewRequest(http.MethodGet, "https://example.test"+reviewResponse.Header().Get("Location"), nil), "en", "")
	if !page.Review || page.Type != "abuse" || page.Values["name"] != "Reporter" {
		t.Fatalf("review page = %+v", page)
	}

	for _, test := range []struct {
		query string
		want  string
	}{
		{"?sent=1", "Report received."},
		{"?sent=security&tracking_id=sec_0123456789abcdef&ack=1", "sec_0123456789abcdef"},
	} {
		page := service.PageFor(httptest.NewRequest(http.MethodGet, "https://example.test/server/contact"+test.query, nil), "en", "")
		if !page.Success || !strings.Contains(page.SuccessMessage, test.want) {
			t.Errorf("success page for %s = %+v", test.query, page)
		}
	}

	securityID = security.GenerateSecurityID(secret, time.Now())
	securityRequest := httptest.NewRequest(http.MethodPost, "https://example.test/server/contact", nil)
	securityRequest.AddCookie(&http.Cookie{Name: "csrf_token", Value: strings.Repeat("c", 64)})
	securityRequest.PostForm = url.Values{
		"type": {"security"}, "security_id": {securityID}, "name": {"Researcher"},
		"email": {"researcher@example.test"}, "component": {"api"}, "severity": {"high"},
		"vulnerability_summary": {"Access control issue"}, "steps_to_reproduce": {"Step one"},
		"impact": {"Data exposure"}, "credit_preference": {"no"}, "coordinated_agreement": {"true"},
	}
	securityResponse := httptest.NewRecorder()
	service.htmlError(securityResponse, securityRequest, http.StatusBadRequest, "severity")
	securityLocation, err := url.Parse(securityResponse.Header().Get("Location"))
	if securityResponse.Code != http.StatusSeeOther || err != nil || securityLocation.Query().Get("security_id") != securityID {
		t.Fatalf("security validation redirect = %d %q, %v", securityResponse.Code, securityResponse.Header().Get("Location"), err)
	}
}
