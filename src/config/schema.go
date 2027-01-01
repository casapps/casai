package config

import (
	"fmt"
	"strings"

	"github.com/casapps/casai/src/common/i18n"
	"gopkg.in/yaml.v3"
)

type configDefault struct {
	key   string
	value string
}

var configurationDefaults = [...]configDefault{
	{key: "server.port", value: "{random}"},
	{key: "server.address", value: "\"private\""},
	{key: "web.enabled", value: "true"},
	{key: "server.mode", value: "production"},
	{key: "server.api_version", value: "v1"},
	{key: "server.pid_file", value: "true"},
	{key: "server.daemonize", value: "false"},
	{key: "server.base_path", value: "/"},
	{key: "server.spec_version", value: "\"202701010244\""},
	{key: "server.operator_token", value: "(generated)"},
	{key: "provider.type", value: "openai-compatible"},
	{key: "provider.base_url", value: "\"\""},
	{key: "provider.model", value: "\"\""},
	{key: "provider.api_key", value: "\"\""},
	{key: "provider.timeout", value: "2m"},
	{key: "data.dir", value: "{data_dir}"},
	{key: "data.nvd.url", value: "\"https://nvd.nist.gov/feeds/json/cve/2.0\""},
	{key: "data.trivy.enabled", value: "false"},
	{key: "data.trivy.url", value: "\"ghcr.io/aquasecurity/trivy-db:2\""},
	{key: "cache.dir", value: "{cache_dir}"},
	{key: "db.cache.type", value: "memory"},
	{key: "db.cache.url", value: "\"\""},
	{key: "db.cache.host", value: "localhost"},
	{key: "db.cache.port", value: "6379"},
	{key: "db.cache.user", value: "\"\""},
	{key: "db.cache.password", value: "\"\""},
	{key: "db.cache.db", value: "0"},
	{key: "db.cache.tls.mode", value: "\"\""},
	{key: "db.cache.tls.ca", value: "\"\""},
	{key: "db.cache.tls.cert", value: "\"\""},
	{key: "db.cache.tls.key", value: "\"\""},
	{key: "db.cache.pool_size", value: "10"},
	{key: "db.cache.timeout", value: "5s"},
	{key: "db.cache.key_prefix", value: "\"{project_name}:\""},
	{key: "db.driver", value: "sqlite"},
	{key: "db.url", value: "\"\""},
	{key: "db.token", value: "\"\""},
	{key: "db.pool.max_open", value: "25"},
	{key: "db.pool.max_idle", value: "5"},
	{key: "db.pool.max_lifetime", value: "5m"},
	{key: "db.pool.max_idle_time", value: "1m"},
	{key: "logging.dir", value: "{log_dir}"},
	{key: "logging.level", value: "\"\""},
	{key: "logging.rotate", value: "weekly,50MB"},
	{key: "logging.retention", value: "0"},
	{key: "logging.compress", value: "true"},
	{key: "logging.access_log.file", value: "access.log"},
	{key: "logging.access_log.format", value: "apache"},
	{key: "logging.access_log.pattern", value: "\"\""},
	{key: "logging.access_log.rotate", value: "monthly"},
	{key: "logging.server_log.file", value: "server.log"},
	{key: "logging.error_log.file", value: "error.log"},
	{key: "logging.debug_log.file", value: "debug.log"},
	{key: "logging.security_log.file", value: "security.log"},
	{key: "logging.security_log.format", value: "fail2ban"},
	{key: "logging.audit_log.file", value: "audit.log"},
	{key: "logging.audit_log.format", value: "ocsf"},
	{key: "logging.audit_log.rotate", value: "daily"},
	{key: "logging.audit_log.retention", value: "0"},
	{key: "logging.audit_log.group", value: "\"\""},
	{key: "logging.audit_log.include_user_agent", value: "true"},
	{key: "logging.syslog.address", value: "\"\""},
	{key: "logging.syslog.transport", value: "udp"},
	{key: "logging.syslog.facility", value: "user"},
	{key: "logging.syslog.debug", value: "false"},
	{key: "logging.syslog.tls.verify", value: "true"},
	{key: "logging.syslog.tls.ca", value: "\"\""},
	{key: "logging.syslog.tls.cert", value: "\"\""},
	{key: "logging.syslog.tls.key", value: "\"\""},
	{key: "terminal.color", value: "auto"},
	{key: "terminal.emoji", value: "unset"},
	{key: "metric.loki.url", value: "\"\""},
	{key: "metric.loki.push_token", value: "\"\""},
	{key: "metric.loki.status_token", value: "\"\""},
	{key: "metric.loki.debug", value: "false"},
	{key: "metric.loki.tenant", value: "\"\""},
	{key: "metric.loki.user", value: "\"\""},
	{key: "metric.loki.password", value: "\"\""},
	{key: "metric.loki.environment", value: "\"\""},
	{key: "metric.enabled", value: "true"},
	{key: "metric.root_alias", value: "true"},
	{key: "metric.allow_unauthenticated", value: "false"},
	{key: "metric.prometheus.token", value: "\"\""},
	{key: "metric.grafana.token", value: "\"\""},
	{key: "metric.include_system", value: "true"},
	{key: "metric.include_runtime", value: "true"},
	{key: "ssl.enabled", value: "false"},
	{key: "ssl.letsencrypt.enabled", value: "false"},
	{key: "ssl.cert", value: "\"\""},
	{key: "ssl.key", value: "\"\""},
	{key: "ssl.min_version", value: "\"TLS1.2\""},
	{key: "ssl.letsencrypt.email", value: "\"\""},
	{key: "ssl.letsencrypt.challenge", value: "http-01"},
	{key: "ssl.letsencrypt.staging", value: "false"},
	{key: "ssl.letsencrypt.domains", value: "[]"},
	{key: "ssl.letsencrypt.dns.provider", value: "\"\""},
	{key: "ssl.letsencrypt.dns.credentials", value: "{}"},
	{key: "limit.rate.read.requests", value: "120"},
	{key: "limit.rate.write.requests", value: "10"},
	{key: "limit.rate.health.requests", value: "120"},
	{key: "limit.rate.token_ops.requests", value: "10"},
	{key: "limit.rate.auth_failures.per_ip", value: "5"},
	{key: "limit.rate.upload.requests", value: "10"},
	{key: "limit.rate.per_client_max", value: "240"},
	{key: "limit.timeout.read", value: "30s"},
	{key: "limit.timeout.write", value: "30s"},
	{key: "web.hsts.max_age", value: "2y"},
	{key: "web.security_txt.report_url", value: "\"https://github.com/{project_org}/{project_name}/security/advisories/new\""},
	{key: "web.security_txt.policy", value: "\"\""},
	{key: "web.security_txt.keyservers", value: "[keys.openpgp.org]"},
	{key: "branding.theme", value: "dark"},
	{key: "branding.accent", value: "\"\""},
	{key: "announcements.messages", value: "[]"},
	{key: "notify.email.events", value: "[backup_failed, ssl_expiring, ssl_renewal_failed, security_alert, scheduler_error, update_installed, update_failed, update_staged, maintenance_entered, maintenance_recovered]"},
	{key: "backup.retention.daily", value: "1"},
	{key: "privacy.consent.message_sold", value: "\"In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data may be shared with or sold to third parties as described in our Privacy Policy.\""},
	{key: "compliance.standards", value: "[]"},
	{key: "page.contact.captcha.provider", value: "simple"},
	{key: "page.contact.captcha.site_key", value: "\"\""},
	{key: "page.contact.captcha.secret_key", value: "\"\""},
	{key: "domains.enabled", value: "true"},
	{key: "domains.max", value: "50"},
	{key: "limit.max_body_size", value: "10MB"},
	{key: "limit.max_active_requests", value: "CPU-scaled"},
	{key: "compression.level", value: "5"},
	{key: "web.cors", value: "\"*\""},
	{key: "web.hsts.include_subdomains", value: "true"},
	{key: "web.hsts.preload", value: "true"},
	{key: "web.reports.rate_limit_per_minute", value: "60"},
	{key: "web.reports.rate_limit_per_ip_burst", value: "10"},
	{key: "web.headers.coop", value: "\"unsafe-none\""},
	{key: "web.headers.coep", value: "\"unsafe-none\""},
	{key: "web.headers.corp", value: "\"cross-origin\""},
	{key: "web.headers.origin_agent_cluster", value: "true"},
	{key: "web.headers.cross_domain_policies", value: "\"none\""},
	{key: "web.headers.dns_prefetch_control", value: "\"\""},
	{key: "web.headers.honor_gpc", value: "true"},
	{key: "web.headers.honor_dnt", value: "false"},
	{key: "web.headers.clear_site_data_on_consent_withdrawal", value: "true"},
	{key: "web.headers.clear_site_data_execution_contexts", value: "false"},
	{key: "web.headers.nel_enabled", value: "true"},
	{key: "web.headers.nel_max_age_seconds", value: "2592000"},
	{key: "web.headers.nel_include_subdomains", value: "true"},
	{key: "web.headers.nel_sample_rate", value: "1.0"},
	{key: "web.csp.mode", value: "enforce"},
	{key: "web.csp.reports_enabled", value: "true"},
	{key: "web.csp.reports_sample_rate", value: "1.0"},
	{key: "web.robots.allow", value: "- / - /api"},
	{key: "web.robots.deny", value: "[]"},
	{key: "web.csrf.secure", value: "auto"},
	{key: "web.headers.clear_site_data_on_token_revocation", value: "true"},
	{key: "security.encryption_key", value: "\"\""},
	{key: "security.encryption_key_version", value: "1"},
	{key: "security.blocklists.enabled", value: "true"},
	{key: "security.blocklists.sources", value: "[]"},
	{key: "security.blocklists.message", value: "\"\""},
	{key: "security.allowlist", value: "[]"},
	{key: "security.blocklists.auto_update", value: "true"},
	{key: "security.blocklists.action", value: "reject"},
	{key: "security.blocklists.log_blocked", value: "true"},
	{key: "security.ip_block.enabled", value: "true"},
	{key: "security.ip_block.escalation", value: "true"},
	{key: "security.ip_block.first_duration", value: "1h"},
	{key: "security.ip_block.max_duration", value: "7d"},
	{key: "security.reports.retention", value: "365d"},
	{key: "security.ip_block.addresses", value: "[]"},
	{key: "restore.max_archive_size", value: "20GB"},
	{key: "restore.max_expanded_size", value: "50GB"},
	{key: "proxy.trusted", value: "[]"},
	{key: "proxy.ip_header", value: "auto"},
	{key: "url_detection.learning", value: "true"},
	{key: "url_detection.min_samples", value: "3"},
	{key: "url_detection.sample_window", value: "5m"},
	{key: "url_detection.log_changes", value: "true"},
	{key: "url_detection.live_reload", value: "true"},
	{key: "notify.email.smtp.host", value: "\"\""},
	{key: "notify.email.smtp.port", value: "587"},
	{key: "notify.email.smtp.user", value: "\"\""},
	{key: "notify.email.smtp.password", value: "\"\""},
	{key: "notify.email.smtp.tls.mode", value: "auto"},
	{key: "notify.email.from.name", value: "\"\""},
	{key: "notify.email.from.address", value: "\"\""},
	{key: "notify.email.reply_to", value: "\"\""},
	{key: "notify.disk_low.threshold", value: "85"},
	{key: "contact.admin.email", value: "\"webmaster@{fqdn}\""},
	{key: "contact.admin.webhooks.telegram", value: "\"\""},
	{key: "contact.admin.webhooks.discord", value: "\"\""},
	{key: "contact.admin.webhooks.slack", value: "\"\""},
	{key: "contact.admin.webhooks.generic", value: "\"\""},
	{key: "contact.admin.webhooks.telegram_secret", value: "\"\""},
	{key: "contact.admin.webhooks.discord_secret", value: "\"\""},
	{key: "contact.admin.webhooks.slack_secret", value: "\"\""},
	{key: "contact.admin.webhooks.generic_secret", value: "\"\""},
	{key: "contact.security.email", value: "\"security@{fqdn}\""},
	{key: "contact.security.webhooks.telegram", value: "\"\""},
	{key: "contact.security.webhooks.discord", value: "\"\""},
	{key: "contact.security.webhooks.slack", value: "\"\""},
	{key: "contact.security.webhooks.generic", value: "\"\""},
	{key: "contact.security.webhooks.telegram_secret", value: "\"\""},
	{key: "contact.security.webhooks.discord_secret", value: "\"\""},
	{key: "contact.security.webhooks.slack_secret", value: "\"\""},
	{key: "contact.security.webhooks.generic_secret", value: "\"\""},
	{key: "contact.abuse.email", value: "\"\""},
	{key: "contact.abuse.webhooks.telegram", value: "\"\""},
	{key: "contact.abuse.webhooks.discord", value: "\"\""},
	{key: "contact.abuse.webhooks.slack", value: "\"\""},
	{key: "contact.abuse.webhooks.generic", value: "\"\""},
	{key: "contact.abuse.webhooks.telegram_secret", value: "\"\""},
	{key: "contact.abuse.webhooks.discord_secret", value: "\"\""},
	{key: "contact.abuse.webhooks.slack_secret", value: "\"\""},
	{key: "contact.abuse.webhooks.generic_secret", value: "\"\""},
	{key: "contact.dpo.name", value: "\"\""},
	{key: "contact.dpo.email", value: "\"\""},
	{key: "contact.general.email", value: "\"\""},
	{key: "contact.general.webhooks.telegram", value: "\"\""},
	{key: "contact.general.webhooks.discord", value: "\"\""},
	{key: "contact.general.webhooks.slack", value: "\"\""},
	{key: "contact.general.webhooks.generic", value: "\"\""},
	{key: "contact.general.webhooks.telegram_secret", value: "\"\""},
	{key: "contact.general.webhooks.discord_secret", value: "\"\""},
	{key: "contact.general.webhooks.slack_secret", value: "\"\""},
	{key: "contact.general.webhooks.generic_secret", value: "\"\""},
	{key: "scheduler.geoip_update.enabled", value: "true"},
	{key: "scheduler.geoip_update.schedule", value: "{random}"},
	{key: "scheduler.blocklist_update.enabled", value: "true"},
	{key: "scheduler.blocklist_update.schedule", value: "{random}"},
	{key: "scheduler.cve_update.enabled", value: "true"},
	{key: "scheduler.cve_update.schedule", value: "{random}"},
	{key: "scheduler.backup_daily.enabled", value: "true"},
	{key: "scheduler.backup_daily.schedule", value: "\"0 2 * * *\""},
	{key: "scheduler.timezone", value: "America/New_York"},
	{key: "scheduler.update_check.schedule", value: "{random}"},
	{key: "scheduler.update_check.enabled", value: "true"},
	{key: "scheduler.public_ip_refresh.enabled", value: "true"},
	{key: "scheduler.backup_hourly.schedule", value: "\"@hourly\""},
	{key: "scheduler.backup_hourly.enabled", value: "false"},
	{key: "maintenance.self_healing.retry_interval", value: "30s"},
	{key: "maintenance.self_healing.max_attempts", value: "0"},
	{key: "maintenance.cleanup.disk_threshold", value: "90"},
	{key: "maintenance.cleanup.log_retention_days", value: "7"},
	{key: "backup.dir", value: "{backup_dir}"},
	{key: "backup.retention.weekly", value: "0"},
	{key: "backup.retention.monthly", value: "0"},
	{key: "backup.retention.yearly", value: "0"},
	{key: "backup.retention.max_size", value: "\"10%\""},
	{key: "backup.encryption.password", value: "\"\""},
	{key: "cli.binary_download.require_auth", value: "false"},
	{key: "update.branch", value: "stable"},
	{key: "update.auto_install", value: "false"},
	{key: "update.defer", value: "0"},
	{key: "geoip.deny_countries", value: "[]"},
	{key: "geoip.allow_countries", value: "[]"},
	{key: "geoip.unknown", value: "allow"},
	{key: "geoip.content_restrictions", value: "{}"},
	{key: "geoip.presets", value: "{}"},
	{key: "privacy.data.sold", value: "false"},
	{key: "privacy.data.stored_on_server", value: "true"},
	{key: "privacy.data.sharing", value: "[{condition: analytics, when: \"Tracking configured (analytics.provider set) AND user consents\", data: \"Page views, browser type, country; the provider also receives the visitor's IP address, because the visitor's browser contacts it\"}, {condition: email, when: \"SMTP configured for sending emails\", data: \"Email address, message content\"}, {condition: user_initiated, when: \"User explicitly shares content (social buttons, exports)\", data: \"Whatever user chooses to share\"}]"},
	{key: "privacy.retention.period", value: "\"Account data is retained while your account is active. Upon account deletion, all personal data is permanently deleted within 30 days. Anonymized analytics data may be retained for up to 12 months.\""},
	{key: "privacy.retention.export_available", value: "true"},
	{key: "privacy.retention.deletion_available", value: "true"},
	{key: "privacy.consent.show_until_acknowledged", value: "true"},
	{key: "privacy.consent.message", value: "\"In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data is stored on our servers and is never sold.\""},
	{key: "privacy.consent.policy_text", value: "\"Privacy Policy\""},
	{key: "privacy.consent.policy_url", value: "\"/server/privacy\""},
	{key: "privacy.consent.policy_version", value: "\"1\""},
	{key: "privacy.consent.buttons_decline", value: "\"Decline\""},
	{key: "privacy.consent.buttons_accept", value: "\"I Agree\""},
	{key: "privacy.consent.show_preferences", value: "true"},
	{key: "privacy.consent.preferences_text", value: "\"Manage Preferences\""},
	{key: "privacy.cookies.preferences_enabled", value: "true"},
	{key: "privacy.cookies.analytics_enabled", value: "true"},
	{key: "privacy.third_party.services", value: "[]"},
	{key: "analytics.provider", value: "\"\""},
	{key: "analytics.id", value: "\"\""},
	{key: "analytics.url", value: "\"\""},
	{key: "branding.title", value: "{app_name}"},
	{key: "branding.tagline", value: "\"\""},
	{key: "branding.description", value: "\"\""},
	{key: "branding.favicon", value: "\"\""},
	{key: "branding.logo", value: "\"\""},
	{key: "branding.content.{name}.format", value: "md"},
	{key: "branding.content.{name}.body", value: "(empty)"},
	{key: "seo.keywords", value: "[]"},
	{key: "seo.author", value: "\"\""},
	{key: "seo.opengraph.image", value: "\"\""},
	{key: "seo.twitter.site", value: "\"\""},
	{key: "seo.title_separator", value: "\" - \""},
	{key: "seo.meta_tags", value: "{}"},
	{key: "seo.canonical_url", value: "\"\""},
	{key: "seo.noindex", value: "false"},
	{key: "seo.opengraph.enabled", value: "true"},
	{key: "seo.opengraph.type", value: "website"},
	{key: "seo.opengraph.site_name", value: "\"\""},
	{key: "seo.twitter.enabled", value: "true"},
	{key: "seo.twitter.card", value: "summary_large_image"},
	{key: "seo.twitter.creator", value: "\"\""},
	{key: "seo.verification.google", value: "\"\""},
	{key: "seo.verification.bing", value: "\"\""},
	{key: "seo.verification.yandex", value: "\"\""},
	{key: "seo.verification.baidu", value: "\"\""},
	{key: "seo.verification.pinterest", value: "\"\""},
	{key: "seo.verification.facebook", value: "\"\""},
	{key: "seo.verification.custom", value: "[]"},
	{key: "seo.sitemap.max_urls", value: "50000"},
	{key: "seo.sitemap.include_images", value: "false"},
	{key: "seo.feed.max_items", value: "50"},
	{key: "seo.feed.title", value: "\"\""},
	{key: "page.contact.enabled", value: "true"},
	{key: "page.contact.success_message", value: "\"Thank you for your message. We'll respond soon.\""},
	{key: "page.help.content", value: "\"\""},
	{key: "i18n.default_language", value: "en"},
	{key: "i18n.available_languages", value: "[en, es, fr, de, it, ar]"},
	{key: "debug.log_bodies", value: "false"},
	{key: "debug.max_body_log_size", value: "10KB"},
	{key: "healthz.root_alias", value: "false"},
}

func init() {
	languages := i18n.Languages()
	available := make([]string, 0, len(languages))
	for _, language := range languages {
		available = append(available, language.Code)
	}
	for index := range configurationDefaults {
		if configurationDefaults[index].key == "i18n.available_languages" {
			configurationDefaults[index].value = "[" + strings.Join(available, ", ") + "]"
			return
		}
	}
}

var explicitEmptyConfigKeys = [...]string{
	"server.port",
	"server.base_path",
	"server.operator_token",
	"provider.base_url",
	"provider.model",
	"provider.api_key",
	"db.driver",
	"db.url",
	"db.cache.url",
	"db.cache.user",
	"db.cache.password",
	"db.cache.tls.mode",
	"db.cache.tls.ca",
	"db.cache.tls.cert",
	"db.cache.tls.key",
	"logging.level",
	"logging.access_log.pattern",
	"logging.syslog.address",
	"logging.syslog.tls.ca",
	"logging.syslog.tls.cert",
	"logging.syslog.tls.key",
	"logging.audit_log.group",
	"terminal.color",
	"terminal.emoji",
	"metric.loki.url",
	"ssl.key",
	"ssl.letsencrypt.email",
	"compliance.standards",
	"web.cors",
	"branding.accent",
	"web.security_txt.policy",
	"security.encryption_key",
	"security.blocklists.message",
	"security.blocklists.sources",
	"notify.email.smtp.host",
	"notify.email.from.name",
	"notify.email.from.address",
	"notify.email.reply_to",
	"contact.admin.email",
	"contact.general.email",
	"branding.content.{name}.body",
	"branding.content.*.body",
}

// DefaultValues returns the complete PART 5 built-in configuration tree.
func DefaultValues() map[string]any {
	defaults := make(map[string]any)
	for _, entry := range configurationDefaults {
		parts := strings.Split(entry.key, ".")
		dynamic := false
		for _, part := range parts {
			if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
				dynamic = true
				break
			}
		}
		if dynamic {
			if entry.key == "branding.content.{name}.format" {
				setDefaultValue(defaults, []string{"branding", "content"}, defaultBrandingContent())
			} else if valueAtDefaultPath(defaults, parts[:len(parts)-2]) == nil {
				setDefaultValue(defaults, parts[:len(parts)-2], map[string]any{})
			}
			continue
		}
		value, err := parseDefaultValue(entry.value)
		if err != nil {
			panic(fmt.Sprintf("invalid built-in default for %s: %v", entry.key, err))
		}
		setDefaultValue(defaults, parts, value)
	}
	return defaults
}

func defaultBrandingContent() map[string]any {
	content := make(map[string]any, 5)
	for _, name := range []string{"about", "privacy", "terms"} {
		content[name] = map[string]any{"format": "md", "body": ""}
	}
	for _, name := range []string{"header", "footer"} {
		content[name] = map[string]any{"format": "html", "body": ""}
	}
	return content
}

func valueAtDefaultPath(values map[string]any, path []string) any {
	var current any = values
	for _, part := range path {
		mapping, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = mapping[part]
	}
	return current
}

// ExplicitEmptyKeys returns settings for which empty is a meaningful value.
func ExplicitEmptyKeys() map[string]struct{} {
	keys := make(map[string]struct{}, len(explicitEmptyConfigKeys))
	for _, key := range explicitEmptyConfigKeys {
		keys[key] = struct{}{}
	}
	return keys
}

func setDefaultValue(target map[string]any, path []string, value any) {
	for _, part := range path[:len(path)-1] {
		nested, ok := target[part].(map[string]any)
		if !ok {
			nested = make(map[string]any)
			target[part] = nested
		}
		target = nested
	}
	target[path[len(path)-1]] = value
}

func parseDefaultValue(raw string) (any, error) {
	if raw == "unset" || raw == "(empty)" || raw == "(generated)" {
		return "", nil
	}
	if strings.HasPrefix(raw, "{") && raw != "{}" {
		return raw, nil
	}
	var value any
	if err := yaml.Unmarshal([]byte(raw), &value); err != nil {
		return raw, nil
	}
	if value == nil {
		return raw, nil
	}
	return value, nil
}
