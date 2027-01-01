package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/casapps/casai/src/server/api"
	webstatic "github.com/casapps/casai/src/server/static"
)

var sitemapChildPattern = regexp.MustCompile(`^/sitemap-([1-9][0-9]*)\.xml$`)

type sitemapDocument struct {
	XMLName xml.Name       `xml:"urlset"`
	XMLNS   string         `xml:"xmlns,attr"`
	Entries []sitemapEntry `xml:"url"`
}

type sitemapEntry struct {
	Location string `xml:"loc"`
	LastMod  string `xml:"lastmod,omitempty"`
	Change   string `xml:"changefreq"`
	Priority string `xml:"priority"`
}

type atomFeed struct {
	XMLName  xml.Name `xml:"feed"`
	XMLNS    string   `xml:"xmlns,attr"`
	Title    string   `xml:"title"`
	Subtitle string   `xml:"subtitle,omitempty"`
	ID       string   `xml:"id"`
	Updated  string   `xml:"updated"`
	Link     atomLink `xml:"link"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr,omitempty"`
}

type rssDocument struct {
	XMLName xml.Name   `xml:"rss"`
	Version string     `xml:"version,attr"`
	Channel rssChannel `xml:"channel"`
}

type rssChannel struct {
	Title       string `xml:"title"`
	Link        string `xml:"link"`
	Description string `xml:"description"`
}

type sitemapIndex struct {
	XMLName xml.Name            `xml:"sitemapindex"`
	XMLNS   string              `xml:"xmlns,attr"`
	Entries []sitemapIndexEntry `xml:"sitemap"`
}

type sitemapIndexEntry struct {
	Location string `xml:"loc"`
	LastMod  string `xml:"lastmod,omitempty"`
}

func (handler *Handler) serveSEOFile(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.Header().Set("Allow", "GET, HEAD")
		handler.renderError(writer, request, http.StatusMethodNotAllowed, "errors.method_not_allowed")
		return
	}
	var content []byte
	contentType := "text/plain; charset=utf-8"
	switch request.URL.Path {
	case "/robots.txt":
		content = handler.robotsDocument(request)
	case "/sitemap.xml":
		contentType = "application/xml; charset=utf-8"
		content = handler.sitemapDocument(request, request.URL.Path)
	case "/feed.xml":
		contentType = "application/atom+xml; charset=utf-8"
		content = handler.atomDocument(request)
	case "/rss.xml":
		contentType = "application/rss+xml; charset=utf-8"
		content = handler.rssDocument(request)
	case "/llms.txt", "/.well-known/llms.txt":
		content = handler.llmsDocument(request)
	case "/favicon.ico":
		var err error
		content, err = webstatic.Files.ReadFile("favicon.ico")
		if err != nil {
			http.NotFound(writer, request)
			return
		}
		contentType = "image/x-icon"
	default:
		if sitemapChildPattern.MatchString(request.URL.Path) {
			contentType = "application/xml; charset=utf-8"
			content = handler.sitemapDocument(request, request.URL.Path)
			if len(content) == 0 {
				http.NotFound(writer, request)
				return
			}
			writeSEOFile(writer, request, contentType, content, handler.buildDate())
			return
		}
		http.NotFound(writer, request)
		return
	}
	writeSEOFile(writer, request, contentType, content, handler.buildDate())
}

func (handler *Handler) robotsDocument(request *http.Request) []byte {
	allow, deny := []string{"/", "/api"}, []string(nil)
	if handler.options.RobotsFor != nil {
		allow, deny = handler.options.RobotsFor()
	}
	var output strings.Builder
	output.WriteString("User-agent: *\n")
	for _, path := range allow {
		if safeRobotsPath(path) {
			fmt.Fprintf(&output, "Allow: %s\n", path)
		}
	}
	for _, path := range deny {
		if safeRobotsPath(path) {
			fmt.Fprintf(&output, "Disallow: %s\n", path)
		}
	}
	if location, ok := handler.buildAbsoluteURL(request, "/sitemap.xml"); ok {
		fmt.Fprintf(&output, "Sitemap: %s\n", location)
	}
	return []byte(output.String())
}

func (handler *Handler) sitemapDocument(request *http.Request, requestedPath string) []byte {
	paths := []string{"/", "/server/about", "/server/help", "/server/help/mcp", "/server/privacy", "/server/terms", "/server/dpo", "/server/security", "/server/security/policy", "/server/security/thanks", "/server/healthz"}
	allow, deny := []string{"/", "/api"}, []string(nil)
	if handler.options.RobotsFor != nil {
		allow, deny = handler.options.RobotsFor()
	}
	sort.Strings(paths)
	entries := make([]sitemapEntry, 0, len(paths))
	lastMod := handler.buildDate()
	for _, pagePath := range paths {
		if !robotsAllows(pagePath, allow, deny) {
			continue
		}
		location, ok := handler.buildAbsoluteURL(request, pagePath)
		if !ok {
			continue
		}
		entry := sitemapEntry{Location: location, Change: "weekly", Priority: "0.8"}
		if pagePath == "/" {
			entry.Change, entry.Priority = "daily", "1.0"
		}
		if !lastMod.IsZero() && !handler.hasConfiguredPageContent(pagePath) {
			entry.LastMod = lastMod.Format("2006-01-02")
		}
		entries = append(entries, entry)
	}
	maxURLs := 50000
	if handler.options.SitemapMaxURLsFor != nil {
		configured := handler.options.SitemapMaxURLsFor()
		if configured > 0 && configured <= 50000 {
			maxURLs = configured
		}
	}
	if len(entries) <= maxURLs {
		if requestedPath != "/sitemap.xml" {
			return nil
		}
		return marshalXML(sitemapDocument{XMLNS: "http://www.sitemaps.org/schemas/sitemap/0.9", Entries: entries})
	}
	pageCount := (len(entries) + maxURLs - 1) / maxURLs
	if requestedPath == "/sitemap.xml" {
		index := sitemapIndex{XMLNS: "http://www.sitemaps.org/schemas/sitemap/0.9", Entries: make([]sitemapIndexEntry, 0, pageCount)}
		lastModified := handler.buildDate()
		for page := 1; page <= pageCount; page++ {
			location, ok := handler.buildAbsoluteURL(request, fmt.Sprintf("/sitemap-%d.xml", page))
			if !ok {
				return nil
			}
			entry := sitemapIndexEntry{Location: location}
			if !lastModified.IsZero() {
				entry.LastMod = lastModified.Format("2006-01-02")
			}
			index.Entries = append(index.Entries, entry)
		}
		return marshalXML(index)
	}
	match := sitemapChildPattern.FindStringSubmatch(requestedPath)
	if len(match) != 2 {
		return nil
	}
	page, err := strconv.Atoi(match[1])
	if err != nil || page < 1 || page > pageCount {
		return nil
	}
	start := (page - 1) * maxURLs
	end := min(start+maxURLs, len(entries))
	return marshalXML(sitemapDocument{XMLNS: "http://www.sitemaps.org/schemas/sitemap/0.9", Entries: entries[start:end]})
}

func (handler *Handler) hasConfiguredPageContent(pagePath string) bool {
	slug := strings.TrimPrefix(pagePath, "/server/")
	if _, exists := handler.options.PageContent[slug]; exists {
		return true
	}
	return (slug == "about" || slug == "privacy" || slug == "terms") && handler.options.PageContentFor != nil
}

func (handler *Handler) atomDocument(request *http.Request) []byte {
	base, ok := handler.buildAbsoluteURL(request, "/feed.xml")
	if !ok {
		base = "/"
	}
	updated := handler.buildDate().UTC().Format(time.RFC3339)
	title := handler.options.ProjectName
	if handler.options.FeedTitleFor != nil {
		if configured := handler.options.FeedTitleFor(); configured != "" {
			title = configured
		}
	}
	description := handler.options.Description
	if description == "" {
		description = handler.options.Tagline
	}
	return marshalXML(atomFeed{XMLNS: "http://www.w3.org/2005/Atom", Title: cleanXMLText(title), Subtitle: cleanXMLText(description), ID: base, Updated: updated, Link: atomLink{Href: base, Rel: "self"}})
}

func (handler *Handler) rssDocument(request *http.Request) []byte {
	base, ok := handler.buildAbsoluteURL(request, "/")
	if !ok {
		base = "/"
	}
	title := handler.options.ProjectName
	if handler.options.FeedTitleFor != nil {
		if configured := handler.options.FeedTitleFor(); configured != "" {
			title = configured
		}
	}
	description := handler.options.Description
	if description == "" {
		description = handler.options.Tagline
	}
	return marshalXML(rssDocument{Version: "2.0", Channel: rssChannel{Title: cleanXMLText(title), Link: base, Description: cleanXMLText(description)}})
}

func (handler *Handler) llmsDocument(request *http.Request) []byte {
	var output strings.Builder
	fmt.Fprintf(&output, "# %s\n", cleanText(handler.options.ProjectName))
	description := cleanText(handler.options.Description)
	if description == "" {
		description = cleanText(handler.options.Tagline)
	}
	if description != "" {
		fmt.Fprintf(&output, "> %s\n", description)
	}
	base, ok := handler.buildAbsoluteURL(request, "/api/v1")
	if !ok {
		base = "/api/v1"
	}
	mcpURL, mcpOK := handler.buildAbsoluteURL(request, "/mcp")
	if !mcpOK {
		mcpURL = "/mcp"
	}
	fmt.Fprintf(&output, "\n## API\nBase URL: %s\nAuthentication: Bearer token required for MCP; public API routes require no credential\nMCP: %s (Streamable HTTP; Bearer token required)\n", base, mcpURL)
	output.WriteString("\n## Endpoints\n")
	routes := append([]api.Route(nil), handler.options.LLMSRoutes...)
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].Path == routes[j].Path {
			return routes[i].Method < routes[j].Method
		}
		return routes[i].Path < routes[j].Path
	})
	for _, route := range routes {
		if route.Internal || strings.Contains(route.Path, "{admin_path}") {
			continue
		}
		description := route.Contract.Summary
		if description == "" {
			description = route.Description
		}
		if description == "" {
			description = "API operation"
		}
		if route.Auth == api.AuthBearer {
			description += " (Bearer token required)"
		}
		fmt.Fprintf(&output, "- %s %s - %s\n", route.Method, route.Path, cleanText(description))
	}
	output.WriteString("\n## Capabilities\n- Server-rendered coding assistant workspace\n")
	if handler.options.LLMSContactEmail != "" || handler.options.LLMSSecurityEmail != "" {
		output.WriteString("\n## Contact\n")
		if handler.options.LLMSContactEmail != "" {
			fmt.Fprintf(&output, "API issues: %s\n", cleanText(handler.options.LLMSContactEmail))
		}
		if handler.options.LLMSSecurityEmail != "" {
			fmt.Fprintf(&output, "Security: %s\n", cleanText(handler.options.LLMSSecurityEmail))
		}
	}
	return []byte(output.String())
}

func (handler *Handler) buildAbsoluteURL(request *http.Request, routePath string) (string, bool) {
	if handler.options.BuildURL != nil {
		return handler.options.BuildURL(request, routePath)
	}
	if handler.options.PublicURLs != nil {
		origins := handler.options.PublicURLs(request)
		if len(origins) > 0 && strings.HasPrefix(origins[0], "https://") {
			return strings.TrimRight(origins[0], "/") + routePath, true
		}
		if len(origins) > 0 && strings.HasPrefix(origins[0], "http://") {
			return strings.TrimRight(origins[0], "/") + routePath, true
		}
	}
	return "", false
}

func (handler *Handler) buildDate() time.Time {
	if value, err := time.Parse(time.RFC3339, handler.options.BuildTime); err == nil {
		return value
	}
	return time.Unix(0, 0).UTC()
}

func safeRobotsPath(path string) bool {
	return strings.HasPrefix(path, "/") && !strings.ContainsAny(path, "\r\n") && !strings.Contains(path, "..")
}

func robotsAllows(path string, allow, deny []string) bool {
	allowed := false
	for _, prefix := range allow {
		if safeRobotsPath(prefix) && strings.HasPrefix(path, prefix) {
			allowed = true
		}
	}
	for _, prefix := range deny {
		if safeRobotsPath(prefix) && strings.HasPrefix(path, prefix) {
			return false
		}
	}
	return allowed
}

func cleanText(value string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(value, "\x00", "")), " ")
}

func marshalXML(value any) []byte {
	encoded, err := xml.MarshalIndent(value, "", "  ")
	if err != nil {
		return []byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	}
	return append([]byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n"), append(encoded, '\n')...)
}

func cleanXMLText(value string) string {
	var cleaned strings.Builder
	for _, character := range value {
		if character == '\t' || character == '\n' || character == '\r' || character >= 0x20 && character <= 0xD7FF || character >= 0xE000 && character <= 0xFFFD || character >= 0x10000 && character <= 0x10FFFF {
			cleaned.WriteRune(character)
		}
	}
	return cleaned.String()
}

func writeSEOFile(writer http.ResponseWriter, request *http.Request, contentType string, content []byte, modified time.Time) {
	digest := sha256.Sum256(content)
	etag := `"` + hex.EncodeToString(digest[:]) + `"`
	writer.Header().Set("Content-Type", contentType)
	writer.Header().Set("ETag", etag)
	writer.Header().Set("Cache-Control", "public, max-age=300")
	writer.Header().Set("Last-Modified", modifiedTime(modified).Format(http.TimeFormat))
	writer.Header().Set("Content-Length", strconv.Itoa(len(content)))
	if request.Header.Get("If-None-Match") != "" {
		if matchesETag(request.Header.Get("If-None-Match"), etag) {
			writer.WriteHeader(http.StatusNotModified)
			return
		}
	} else if since, err := http.ParseTime(request.Header.Get("If-Modified-Since")); err == nil && !modifiedTime(modified).After(since) {
		writer.WriteHeader(http.StatusNotModified)
		return
	}
	writer.WriteHeader(http.StatusOK)
	if request.Method != http.MethodHead {
		_, _ = writer.Write(content)
	}
}

func modifiedTime(value time.Time) time.Time {
	if value.IsZero() {
		return time.Unix(0, 0).UTC()
	}
	return value.UTC().Truncate(time.Second)
}

func matchesETag(header, expected string) bool {
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(candidate), "W/"))
		if candidate == "*" || candidate == expected {
			return true
		}
	}
	return false
}
