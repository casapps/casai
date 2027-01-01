package web

import (
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

var announcementIDPattern = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// ValidAnnouncementID reports whether an ID is safe for the dismissal cookie.
func ValidAnnouncementID(id string) bool { return announcementIDPattern.MatchString(id) }

func (handler *Handler) activeAnnouncements(request *http.Request) []SiteAnnouncement {
	if handler.options.AnnouncementsFor == nil {
		return nil
	}
	dismissed := make(map[string]struct{})
	if cookie, err := request.Cookie("dismissed_announcements"); err == nil {
		for _, id := range strings.Split(cookie.Value, ",") {
			if announcementIDPattern.MatchString(id) {
				dismissed[id] = struct{}{}
			}
		}
	}
	now := time.Now().UTC()
	active := make([]SiteAnnouncement, 0)
	for _, announcement := range handler.options.AnnouncementsFor() {
		if _, hidden := dismissed[announcement.ID]; hidden || !announcementIDPattern.MatchString(announcement.ID) {
			continue
		}
		if !isAnnouncementActive(announcement, now) {
			continue
		}
		active = append(active, announcement)
	}
	return active
}

func (handler *Handler) dismissAnnouncement(writer http.ResponseWriter, request *http.Request) {
	request.Body = http.MaxBytesReader(writer, request.Body, 4096)
	if err := request.ParseForm(); err != nil {
		handler.renderError(writer, request, http.StatusBadRequest, "errors.bad_request")
		return
	}
	if !handler.validCSRF(request) {
		handler.renderError(writer, request, http.StatusForbidden, "errors.csrf")
		return
	}
	id := strings.TrimSpace(request.PostForm.Get("id"))
	if !announcementIDPattern.MatchString(id) || handler.options.AnnouncementsFor == nil {
		handler.renderError(writer, request, http.StatusNotFound, "errors.not_found")
		return
	}
	found := false
	for _, announcement := range handler.options.AnnouncementsFor() {
		if announcement.ID == id && announcement.Dismissible && isAnnouncementActive(announcement, time.Now().UTC()) {
			found = true
			break
		}
	}
	if !found {
		handler.renderError(writer, request, http.StatusNotFound, "errors.not_found")
		return
	}
	ids := map[string]struct{}{id: {}}
	if cookie, err := request.Cookie("dismissed_announcements"); err == nil {
		for _, existing := range strings.Split(cookie.Value, ",") {
			if announcementIDPattern.MatchString(existing) {
				ids[existing] = struct{}{}
			}
		}
	}
	values := make([]string, 0, len(ids))
	for existing := range ids {
		values = append(values, existing)
	}
	sort.Strings(values)
	handler.setPreferenceCookie(writer, request, "dismissed_announcements", strings.Join(values, ","))
	writer.Header().Set("Cache-Control", "no-store")
	http.Redirect(writer, request, safeAnnouncementReturnTo(request.PostForm.Get("return_to")), http.StatusSeeOther)
}

func safeAnnouncementReturnTo(value string) string {
	parsed, err := url.ParseRequestURI(value)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.User != nil || !strings.HasPrefix(parsed.Path, "/") || strings.HasPrefix(parsed.Path, "//") || strings.Contains(value, "\\") || strings.ContainsAny(value, "\r\n") {
		return "/"
	}
	return parsed.RequestURI()
}

func isAnnouncementActive(announcement SiteAnnouncement, now time.Time) bool {
	return (announcement.Start.IsZero() || !now.Before(announcement.Start)) && (announcement.End.IsZero() || now.Before(announcement.End))
}
