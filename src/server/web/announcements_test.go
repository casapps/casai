package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSiteAnnouncementsRenderInConfigOrderAndFilterExpiryAndDismissal(t *testing.T) {
	now := time.Now().UTC()
	announcements := []SiteAnnouncement{
		{ID: "first", Type: "warning", Title: "Maintenance", Message: "First notice <script>alert(1)</script>", Start: now.Add(-time.Minute), End: now.Add(time.Hour), Dismissible: true},
		{ID: "expired", Type: "info", Message: "Expired", End: now.Add(-time.Second)},
		{ID: "future", Type: "success", Message: "Not yet", Start: now.Add(time.Hour)},
		{ID: "second", Type: "success", Message: "Second notice"},
	}
	handler := NewHandler(Options{AnnouncementsFor: func() []SiteAnnouncement { return announcements }})
	request := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	request.AddCookie(&http.Cookie{Name: "dismissed_announcements", Value: "second,invalid/id"})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	body := response.Body.String()
	if !strings.Contains(body, `data-announcement-id="first"`) || strings.Contains(body, `data-announcement-id="expired"`) || strings.Contains(body, `data-announcement-id="future"`) || strings.Contains(body, `data-announcement-id="second"`) {
		t.Fatalf("rendered announcements do not match active undismissed entries: %s", body)
	}
	if strings.Index(body, `class="skip-link"`) > strings.Index(body, `data-announcement-id="first"`) || strings.Index(body, `data-announcement-id="first"`) > strings.Index(body, `<header class="site-header"`) {
		t.Fatal("announcement is not placed after the skip links and before the site header")
	}
	if !strings.Contains(body, `role="alert"`) || !strings.Contains(body, `action="/server/announcements/dismiss"`) || !strings.Contains(body, `name="csrf_token"`) {
		t.Fatal("warning banner omitted its ARIA role or protected dismissal form")
	}
	if strings.Contains(body, `<script>alert(1)</script>`) || !strings.Contains(body, `&lt;script&gt;alert(1)&lt;/script&gt;`) {
		t.Fatal("announcement content was not safely escaped")
	}
}

func TestAnnouncementDismissAppendsUniqueIDAndRedirectsLocally(t *testing.T) {
	secret := csrfTestSecret
	token := mustCSRFTestToken(t)
	handler := NewHandler(Options{
		CSRFSecretFor: func() ([]byte, error) { return secret, nil },
		AnnouncementsFor: func() []SiteAnnouncement {
			return []SiteAnnouncement{{ID: "maintenance-1", Type: "warning", Message: "Maintenance", Dismissible: true}}
		},
	})
	form := url.Values{"csrf_token": {token}, "id": {"maintenance-1"}, "return_to": {"/server/about?view=full"}}
	request := httptest.NewRequest(http.MethodPost, "/server/announcements/dismiss", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: csrfTokenCookieName, Value: token})
	request.AddCookie(&http.Cookie{Name: "dismissed_announcements", Value: "old,maintenance-1,old"})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/server/about?view=full" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("dismiss response = %d %#v", response.Code, response.Header())
	}
	cookies := response.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "dismissed_announcements" || cookies[0].Value != "maintenance-1,old" || cookies[0].Path != "/" || cookies[0].MaxAge != preferenceCookieMaxAge || cookies[0].SameSite != http.SameSiteLaxMode || !cookies[0].HttpOnly {
		t.Fatalf("dismissal cookie = %+v", cookies)
	}
}

func TestAnnouncementDismissRejectsInvalidIDsAndMissingCSRF(t *testing.T) {
	valid := SiteAnnouncement{ID: "current", Type: "info", Message: "Notice", Dismissible: true}
	announcements := []SiteAnnouncement{valid}
	handler := NewHandler(Options{
		CSRFSecretFor:    func() ([]byte, error) { return csrfTestSecret, nil },
		AnnouncementsFor: func() []SiteAnnouncement { return announcements },
	})
	for _, test := range []struct {
		name string
		id   string
		csrf bool
		want int
	}{
		{name: "missing csrf", id: "current", want: http.StatusForbidden},
		{name: "malformed id", id: "../../outside", csrf: true, want: http.StatusNotFound},
		{name: "unknown id", id: "unknown", csrf: true, want: http.StatusNotFound},
		{name: "not dismissible", id: "current", csrf: true, want: http.StatusNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			announcements = []SiteAnnouncement{valid}
			if test.name == "not dismissible" {
				announcements[0].Dismissible = false
			}
			form := url.Values{"id": {test.id}}
			request := httptest.NewRequest(http.MethodPost, "/server/announcements/dismiss", strings.NewReader(form.Encode()))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if test.csrf {
				token := mustCSRFTestToken(t)
				form.Set("csrf_token", token)
				request = httptest.NewRequest(http.MethodPost, "/server/announcements/dismiss", strings.NewReader(form.Encode()))
				request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				request.AddCookie(&http.Cookie{Name: csrfTokenCookieName, Value: token})
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.want {
				t.Fatalf("response = %d, want %d", response.Code, test.want)
			}
			for _, cookie := range response.Result().Cookies() {
				if cookie.Name == "dismissed_announcements" {
					t.Fatalf("rejected dismissal changed the announcement cookie: %+v", cookie)
				}
			}
		})
	}
}

func TestAnnouncementDismissRejectsExpiredAndUnsafeRedirect(t *testing.T) {
	token := mustCSRFTestToken(t)
	handler := NewHandler(Options{
		CSRFSecretFor: func() ([]byte, error) { return csrfTestSecret, nil },
		AnnouncementsFor: func() []SiteAnnouncement {
			return []SiteAnnouncement{{ID: "expired", Type: "info", End: time.Now().UTC().Add(-time.Minute), Dismissible: true}, {ID: "active", Type: "info", Dismissible: true}}
		},
	})
	for _, test := range []struct {
		id, returnTo string
		wantStatus   int
		wantLocation string
	}{
		{id: "expired", returnTo: "/server/about", wantStatus: http.StatusNotFound},
		{id: "active", returnTo: "//evil.example", wantStatus: http.StatusSeeOther, wantLocation: "/"},
	} {
		form := url.Values{"csrf_token": {token}, "id": {test.id}, "return_to": {test.returnTo}}
		request := httptest.NewRequest(http.MethodPost, "/server/announcements/dismiss", strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.AddCookie(&http.Cookie{Name: csrfTokenCookieName, Value: token})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != test.wantStatus || response.Header().Get("Location") != test.wantLocation {
			t.Errorf("dismiss %q response = %d %q", test.id, response.Code, response.Header().Get("Location"))
		}
	}
}
