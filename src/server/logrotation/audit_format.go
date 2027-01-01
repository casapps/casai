package logrotation

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type ocsfClass struct {
	id       int
	name     string
	activity int
}

var auditEventClasses = map[string]ocsfClass{}

func init() {
	addAuditEvents(3002, "Authentication", 1, "admin.login user.login oidc.login ldap.login saml.login admin.login_failed user.login_failed oidc.login_failed ldap.login_failed saml.login_failed")
	addAuditEvents(3002, "Authentication", 2, "admin.logout user.logout oidc.logout oidc.backchannel_logout saml.slo_completed admin.session_expired admin.session_revoked oidc.session_revoked ldap.session_revoked saml.session_revoked")
	addAuditEvents(3002, "Authentication", 99, "saml.slo_initiated oidc.token_refreshed admin.profile_token_adopted")
	addAuditEvents(3001, "Account Change", 1, "admin.created user.registered user.created oidc.user_created ldap.user_created saml.user_created")
	addAuditEvents(3001, "Account Change", 2, "admin.enabled user.unsuspended")
	addAuditEvents(3001, "Account Change", 3, "admin.password_changed user.password_changed")
	addAuditEvents(3001, "Account Change", 4, "user.password_reset_requested user.password_reset_completed user.password_reset_sent")
	addAuditEvents(3001, "Account Change", 5, "admin.disabled user.suspended")
	addAuditEvents(3001, "Account Change", 6, "admin.deleted user.deleted compliance.data_deletion_completed")
	addAuditEvents(3001, "Account Change", 9, "ldap.bind_locked")
	addAuditEvents(3001, "Account Change", 10, "admin.mfa_enabled user.mfa_enabled")
	addAuditEvents(3001, "Account Change", 11, "admin.mfa_disabled user.mfa_disabled")
	addAuditEvents(3001, "Account Change", 99, "admin.demoted admin.restore_verified admin.credentials_recovered admin.mfa_recovered admin.passkey_renamed user.email_verified user.external_username_conflict user.external_id_migrated user.recovery_key_used compliance.data_deletion_requested")
	addAuditEvents(3008, "Role Management", 1, "org.role_created")
	addAuditEvents(3008, "Role Management", 2, "org.role_updated")
	addAuditEvents(3008, "Role Management", 3, "org.role_deleted")
	addAuditEvents(3006, "Group Management", 6, "org.created")
	addAuditEvents(3006, "Group Management", 5, "org.deleted")
	addAuditEvents(3006, "Group Management", 3, "org.member_joined")
	addAuditEvents(3006, "Group Management", 4, "org.member_removed org.member_left")
	addAuditEvents(3006, "Group Management", 9, "org.settings_updated org.enabled org.disabled org.ownership_transferred org.email_changed org.email_preferences_changed org.billing_updated")
	addAuditEvents(3006, "Group Management", 99, "org.member_invited org.creation_code_issued org.creation_code_revoked")
	addAuditEvents(3005, "User Access Management", 1, "oidc.admin_granted ldap.admin_granted saml.admin_granted")
	addAuditEvents(3005, "User Access Management", 2, "oidc.admin_revoked ldap.admin_revoked saml.admin_revoked")
	addAuditEvents(3005, "User Access Management", 3, "user.role_changed org.role_changed")
	addAuditEvents(3004, "Entity Management", 1, "token.created org.token_created agent.task_created security.ip_blocked security.ip_allowlisted security.report_received config.oidc_provider_added config.ldap_provider_added config.saml_provider_added cluster.token_generated cluster.api_key_set config.secret_generated")
	addAuditEvents(3004, "Entity Management", 2, "token.used security.report_viewed")
	addAuditEvents(3004, "Entity Management", 3, "config.updated config.secret_migrated config.secret_changed config.secret_replaced config.headers_auto_tightened config.smtp_updated config.ssl_updated config.tor_address_regenerated config.branding_updated config.oidc_provider_updated config.ldap_provider_updated config.saml_provider_updated config.saml_sp_cert_regenerated config.admin_groups_updated token.rotated admin.token_regenerated agent.signing_key_rotated security.installation_secret_rotated security.cookie_signing_key_rotated security.encryption_key_rotated security.operator_token_regenerated security.ip_block_extended security.report_updated cluster.mode_changed compliance.consent_updated compliance.gpc_honored")
	addAuditEvents(3004, "Entity Management", 4, "security.ip_unblocked security.ip_allowlist_removed config.oidc_provider_removed config.ldap_provider_removed config.saml_provider_removed cluster.api_key_removed")
	addAuditEvents(3004, "Entity Management", 6, "cluster.node_joined")
	addAuditEvents(3004, "Entity Management", 7, "cluster.node_removed cluster.node_pruned cluster.removed_self_cleanup")
	addAuditEvents(3004, "Entity Management", 8, "compliance.standard_enabled")
	addAuditEvents(3004, "Entity Management", 9, "compliance.standard_disabled")
	addAuditEvents(3004, "Entity Management", 10, "agent.shell_opened")
	addAuditEvents(3004, "Entity Management", 11, "agent.shell_closed token.revoked token.expired org.token_revoked agent.signing_key_revoked agent.task_cancelled cluster.node_failed")
	addAuditEvents(3004, "Entity Management", 99, "agent.task_finished email.template_test")
	addAuditEvents(6002, "Application Lifecycle", 3, "server.started")
	addAuditEvents(6002, "Application Lifecycle", 4, "server.stopped")
	addAuditEvents(6002, "Application Lifecycle", 5, "server.restart_requested")
	addAuditEvents(6002, "Application Lifecycle", 8, "server.updated update.installed")
	addAuditEvents(6002, "Application Lifecycle", 99, "db.recovered server.ready server.restarted server.maintenance_entered server.maintenance_exited update.staged update.install_skipped update.rollback_started update.rolled_back")
	addAuditEvents(2004, "Detection Finding", 1, "security.rate_limit_exceeded security.country_blocked security.csrf_failure security.audit_chain_broken security.invalid_token security.brute_force_detected security.suspicious_activity security.csp_violation security.browser_report security.security_id_invalid webhook.inbound_rejected config.ssl_expired")
	addAuditEvents(6001, "Web Resources Activity", 1, "compliance.report_generated compliance.breach_report_generated")
	addAuditEvents(6001, "Web Resources Activity", 7, "log.exported security.private_key_exported security.report_exported compliance.data_export_requested compliance.data_export_completed")
	addAuditEvents(1006, "Scheduled Job Activity", 6, "scheduler.task_run scheduler.task_manual_run scheduler.task_failed")
	addAuditEvents(1001, "File System Activity", 1, "backup.created backup.failed backup.daily_updated backup.skipped_disk_full")
	addAuditEvents(1001, "File System Activity", 3, "backup.restored config.file_changed")
	addAuditEvents(1001, "File System Activity", 4, "backup.deleted backup.delete_rejected backup.retention_cleanup")
	addAuditEvents(1001, "File System Activity", 2, "backup.verification_failed")
	addAuditEvents(6008, "Application Error", 1, "db.degraded db.sync_conflict server.self_healing_exhausted update.rollback_failed security.decrypt_failed config.reload_rejected cluster.secret_version_drift audit.mirror_failed")
}

func addAuditEvents(classID int, name string, activity int, names string) {
	for _, event := range strings.Fields(names) {
		auditEventClasses[event] = ocsfClass{id: classID, name: name, activity: activity}
	}
}

func marshalAuditLine(event map[string]any, format string) ([]byte, error) {
	if format == "cef" {
		return []byte(formatAuditCEF(event)), nil
	}
	return json.Marshal(formatAuditOCSF(event))
}

func formatAuditOCSF(event map[string]any) map[string]any {
	eventName := stringField(event, "event")
	result := stringField(event, "result")
	class, found := auditEventClasses[eventName]
	if !found {
		if result == "failure" {
			class = ocsfClass{id: 6008, name: "Application Error", activity: 1}
		} else {
			class = ocsfClass{id: 3004, name: "Entity Management", activity: 99}
		}
	}
	timestamp := auditTimestamp(event["time"])
	id := stringField(event, "id")
	category := stringField(event, "category")
	details, _ := event["details"].(map[string]any)
	source := firstString(event, "source")
	if source == "" {
		source = stringField(details, "source")
	}
	actor, _ := event["actor"].(map[string]any)
	actorType := stringField(actor, "type")
	if actorType == "" {
		actorType = "system"
	}
	actorUser := map[string]any{"type": actorType}
	actorID := firstString(actor, "uid", "id")
	if actorID != "" && actorType != "system" && actorType != "anonymous" {
		actorUser["uid"] = actorID
	}
	if name := stringField(actor, "name"); name != "" {
		actorUser["name"] = name
	}
	unmapped := map[string]any{"category": category, "details": event["details"], "prev": event["prev"]}
	if source != "" {
		unmapped["source"] = source
	}
	product := auditProduct(event)
	if reason := firstString(event, "reason"); reason != "" {
		unmapped["reason"] = reason
	} else if reason := stringField(details, "reason"); reason != "" {
		unmapped["reason"] = reason
	}
	if nodeID := stringField(event, "node_id"); nodeID != "" {
		unmapped["node_id"] = nodeID
	} else if nodeID := stringField(details, "node_id"); nodeID != "" {
		unmapped["node_id"] = nodeID
	}
	if target, ok := event["target"]; ok {
		unmapped["target"] = target
	}
	statusID := 2
	if result == "success" {
		statusID = 1
	}
	formatted := map[string]any{
		"class_uid": class.id, "class_name": class.name, "category_uid": class.id / 1000,
		"activity_id": class.activity, "type_uid": class.id*100 + class.activity,
		"time": timestamp.UnixMilli(), "time_dt": timestamp.Format(time.RFC3339Nano),
		"severity_id": ocsfSeverity(stringField(event, "severity")),
		"status_id":   statusID,
		"metadata":    map[string]any{"uid": id, "event_code": eventName, "version": "1.10.0", "product": product},
		"actor":       map[string]any{"user": actorUser}, "service": map[string]any{"name": product["name"]}, "unmapped": unmapped,
	}
	if class.id == 3002 || class.id == 3001 || class.id == 3005 || class.id == 3007 {
		formatted["user"] = actorUser
	}
	if sourceEndpoint, ok := event["src_endpoint"].(map[string]any); ok {
		formatted["src_endpoint"] = sourceEndpoint
	}
	target, _ := event["target"].(map[string]any)
	switch class.id {
	case 3008:
		formatted["iam_role"] = target
	case 3006:
		formatted["group"] = target
	case 3004:
		formatted["entity"] = target
	case 6002:
		formatted["app"] = map[string]any{"name": product["name"]}
	case 2004:
		formatted["finding_info"] = map[string]any{"title": eventName}
	case 6001:
		formatted["web_resources"] = target
	case 1006:
		formatted["device"] = map[string]any{"name": product["name"]}
		formatted["job"] = map[string]any{"name": eventName}
	case 1001:
		formatted["device"] = map[string]any{"name": product["name"]}
		formatted["file"] = target
	}
	if request, ok := event["http_request"].(map[string]any); ok && actorType != "system" {
		if userAgent := stringField(request, "user_agent"); userAgent != "" {
			formatted["http_request"] = map[string]any{"user_agent": sanitizeUserAgent(userAgent)}
		}
	}
	if class.activity == 99 {
		formatted["activity_name"] = eventName
	}
	return formatted
}

func formatAuditCEF(event map[string]any) string {
	eventName := stringField(event, "event")
	product := auditProduct(event)
	actor, _ := event["actor"].(map[string]any)
	actorType := stringField(actor, "type")
	if actorType == "" {
		actorType = "system"
	}
	severity := map[string]int{"info": 3, "warn": 6, "error": 8, "critical": 10}[stringField(event, "severity")]
	if severity == 0 {
		severity = 3
	}
	timeValue := auditTimestamp(event["time"]).UnixMilli()
	result := stringField(event, "result")
	extension := []string{"rt=" + strconv.FormatInt(timeValue, 10), "externalId=" + cefExtension(stringField(event, "id")), "cat=" + cefExtension(stringField(event, "category")), "outcome=" + cefExtension(result)}
	if actorID := firstString(actor, "uid", "id"); actorID != "" && actorType != "system" && actorType != "anonymous" {
		extension = append(extension, "suid="+cefExtension(actorID))
	}
	extension = append(extension, "cs3Label=actorType", "cs3="+cefExtension(actorType))
	if target, ok := event["target"].(map[string]any); ok {
		if targetID := firstString(target, "id", "uid"); targetID != "" {
			extension = append(extension, "duid="+cefExtension(targetID))
		}
	}
	if reason := firstString(event, "reason"); reason != "" {
		extension = append(extension, "msg="+cefExtension(reason))
	} else if details, ok := event["details"].(map[string]any); ok && stringField(details, "reason") != "" {
		extension = append(extension, "msg="+cefExtension(stringField(details, "reason")))
	}
	if ip := nestedString(event, "src_endpoint", "ip"); ip != "" {
		extension = append(extension, "src="+cefExtension(ip))
	}
	extension = append(extension, "cs1Label=prev", "cs1="+cefExtension(stringField(event, "prev")))
	details, _ := json.Marshal(event["details"])
	if len(details) > 0 {
		extension = append(extension, "cs2Label=details", "cs2="+cefExtension(string(details)))
	}
	return "CEF:0|" + cefHeader(product["vendor_name"]) + "|" + cefHeader(product["name"]) + "|" + cefHeader(product["version"]) + "|" + cefHeader(eventName) + "|" + cefHeader(eventName) + "|" + strconv.Itoa(severity) + "|" + strings.Join(extension, " ")
}

func auditProduct(event map[string]any) map[string]string {
	product := map[string]string{"name": "casai", "vendor_name": "casapps", "version": "1.0.0"}
	configured, _ := event["product"].(map[string]any)
	for _, key := range []string{"name", "vendor_name", "version"} {
		if value := stringField(configured, key); value != "" {
			product[key] = value
		}
	}
	return product
}

func auditPrevious(line string) (string, error) {
	if strings.HasPrefix(line, "CEF:0|") {
		parts := splitCEFHeader(line)
		if len(parts) != 8 {
			return "", errors.New("invalid CEF audit line")
		}
		for _, field := range strings.Fields(parts[7]) {
			if value, ok := strings.CutPrefix(field, "cs1="); ok && len(value) == 64 {
				return value, nil
			}
		}
		return "", errors.New("CEF audit line has no previous hash")
	}
	var entry map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &entry); err != nil {
		return "", err
	}
	var previous string
	var fields map[string]json.RawMessage
	if len(entry["unmapped"]) > 0 && json.Unmarshal(entry["unmapped"], &fields) == nil {
		_ = json.Unmarshal(fields["prev"], &previous)
	} else {
		_ = json.Unmarshal(entry["prev"], &previous)
	}
	if len(previous) != 64 {
		return "", errors.New("JSON audit line has no previous hash")
	}
	return previous, nil
}

func auditFileFormat(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return "ocsf"
	}
	defer func() { _ = file.Close() }()
	line, _, err := bufio.NewReader(file).ReadLine()
	if err == nil && strings.HasPrefix(string(line), "CEF:0|") {
		return "cef"
	}
	return "ocsf"
}

func auditEventName(line string) string {
	if strings.HasPrefix(line, "CEF:0|") {
		parts := splitCEFHeader(line)
		if len(parts) >= 5 {
			return parts[4]
		}
		return ""
	}
	var entry struct {
		Metadata struct {
			EventCode string `json:"event_code"`
		} `json:"metadata"`
		Event string `json:"event"`
	}
	if json.Unmarshal([]byte(line), &entry) != nil {
		return ""
	}
	if entry.Metadata.EventCode != "" {
		return entry.Metadata.EventCode
	}
	return entry.Event
}

func auditFailureMatches(line, filename string, failure *AuditIntegrityError) bool {
	if auditEventName(line) != "security.audit_chain_broken" {
		return false
	}
	var details map[string]any
	if strings.HasPrefix(line, "CEF:0|") {
		parts := splitCEFHeader(line)
		if len(parts) != 8 {
			return false
		}
		for _, field := range strings.Fields(parts[7]) {
			if value, ok := strings.CutPrefix(field, "cs2="); ok {
				value = unescapeCEF(value)
				_ = json.Unmarshal([]byte(value), &details)
				break
			}
		}
	} else {
		var entry map[string]json.RawMessage
		if json.Unmarshal([]byte(line), &entry) != nil {
			return false
		}
		var unmapped map[string]json.RawMessage
		if json.Unmarshal(entry["unmapped"], &unmapped) == nil {
			_ = json.Unmarshal(unmapped["details"], &details)
		}
		if details == nil {
			_ = json.Unmarshal(entry["details"], &details)
		}
	}
	if details == nil || details["file"] != filename || details["reason"] != failure.Reason {
		return false
	}
	lineNumber, _ := details["line"].(float64)
	return int(lineNumber) == failure.Line
}

// DecodeAuditRecord returns a canonical event map for an OCSF JSON or CEF line.
func DecodeAuditRecord(line []byte) (map[string]any, error) {
	if strings.HasPrefix(string(line), "CEF:0|") {
		return decodeCEFRecord(string(line))
	}
	var raw map[string]any
	if err := json.Unmarshal(line, &raw); err != nil {
		return nil, err
	}
	if raw["metadata"] == nil {
		return raw, nil
	}
	metadata, _ := raw["metadata"].(map[string]any)
	unmapped, _ := raw["unmapped"].(map[string]any)
	actor, _ := raw["actor"].(map[string]any)
	user, _ := actor["user"].(map[string]any)
	canonical := map[string]any{
		"event": metadata["event_code"], "id": metadata["uid"], "category": unmapped["category"],
		"time": raw["time_dt"], "severity": severityName(raw["severity_id"]),
		"result": map[int]string{1: "success", 2: "failure"}[int(numberValue(raw["status_id"]))],
		"actor":  user, "details": unmapped["details"], "prev": unmapped["prev"],
	}
	if value, exists := unmapped["source"]; exists {
		canonical["source"] = value
	}
	if value, exists := unmapped["reason"]; exists {
		canonical["reason"] = value
	}
	if value, exists := unmapped["node_id"]; exists {
		canonical["node_id"] = value
	}
	if value, exists := unmapped["target"]; exists {
		canonical["target"] = value
	}
	if value, exists := raw["src_endpoint"]; exists {
		canonical["src_endpoint"] = value
	}
	if value, exists := raw["http_request"]; exists {
		canonical["http_request"] = value
	}
	return canonical, nil
}

func decodeCEFRecord(line string) (map[string]any, error) {
	parts := splitCEFHeader(line)
	if len(parts) != 8 {
		return nil, errors.New("invalid CEF audit record")
	}
	severity, err := strconv.Atoi(parts[6])
	if err != nil {
		return nil, errors.New("invalid CEF audit severity")
	}
	extension := parts[7]
	fields := make(map[string]string)
	for _, field := range strings.Fields(extension) {
		key, value, ok := strings.Cut(field, "=")
		if ok {
			fields[key] = unescapeCEF(value)
		}
	}
	if detailsIndex := strings.Index(extension, "cs2="); detailsIndex >= 0 {
		fields["cs2"] = unescapeCEF(extension[detailsIndex+len("cs2="):])
	}
	result := map[string]any{
		"event": unescapeCEF(parts[4]), "category": fields["cat"], "severity": cefSeverityName(severity),
		"result": fields["outcome"], "prev": fields["cs1"],
		"actor": map[string]any{"type": fields["cs3"]},
	}
	if fields["externalId"] != "" {
		result["id"] = fields["externalId"]
	}
	if fields["suid"] != "" {
		actor := result["actor"].(map[string]any)
		actor["uid"] = fields["suid"]
	}
	if fields["duid"] != "" {
		result["target"] = map[string]any{"id": fields["duid"]}
	}
	if fields["msg"] != "" {
		result["reason"] = fields["msg"]
	}
	if fields["src"] != "" {
		result["src_endpoint"] = map[string]any{"ip": fields["src"]}
	}
	if fields["rt"] != "" {
		if milliseconds, parseErr := strconv.ParseInt(fields["rt"], 10, 64); parseErr == nil {
			result["time"] = time.UnixMilli(milliseconds).UTC().Format(time.RFC3339Nano)
		}
	}
	if fields["cs2"] != "" {
		var details any
		if err := json.Unmarshal([]byte(fields["cs2"]), &details); err == nil {
			result["details"] = details
		}
	}
	return result, nil
}

func unescapeCEF(value string) string {
	return strings.NewReplacer("\\\\", "\\", "\\=", "=", "\\n", "\n", "\\r", "\r", "\\|", "|").Replace(value)
}

func splitCEFHeader(line string) []string {
	parts := make([]string, 0, 8)
	start := 0
	for index := 0; index < len(line); index++ {
		if line[index] != '|' {
			continue
		}
		backslashes := 0
		for previous := index - 1; previous >= start && line[previous] == '\\'; previous-- {
			backslashes++
		}
		if backslashes%2 != 0 {
			continue
		}
		parts = append(parts, line[start:index])
		start = index + 1
		if len(parts) == 7 {
			break
		}
	}
	parts = append(parts, line[start:])
	return parts
}

func severityName(value any) string {
	return map[int]string{1: "info", 3: "warn", 4: "error", 5: "critical"}[int(numberValue(value))]
}

func cefSeverityName(value int) string {
	return map[int]string{3: "info", 6: "warn", 8: "error", 10: "critical"}[value]
}

func numberValue(value any) float64 {
	switch number := value.(type) {
	case float64:
		return number
	case int:
		return float64(number)
	case int64:
		return float64(number)
	default:
		return 0
	}
}

func auditTimestamp(value any) time.Time {
	switch timestamp := value.(type) {
	case time.Time:
		return timestamp.UTC()
	case int64:
		return time.UnixMilli(timestamp).UTC()
	case float64:
		return time.UnixMilli(int64(timestamp)).UTC()
	case string:
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.000Z"} {
			if parsed, err := time.Parse(layout, timestamp); err == nil {
				return parsed.UTC()
			}
		}
	}
	return time.Now().UTC()
}

func ocsfSeverity(level string) int {
	return map[string]int{"info": 1, "warn": 3, "error": 4, "critical": 5}[level]
}

func sanitizeUserAgent(value string) string {
	value = strings.ToValidUTF8(value, "\uFFFD")
	clean := strings.Map(func(character rune) rune {
		if unicode.IsControl(character) {
			return -1
		}
		return character
	}, value)
	for len(clean) > 256 {
		clean = clean[:256]
		for !utf8.ValidString(clean) {
			clean = clean[:len(clean)-1]
		}
	}
	return clean
}

func stringField(values map[string]any, key string) string {
	value, _ := values[key].(string)
	return value
}

func firstString(values map[string]any, keys ...string) string {
	for _, key := range keys {
		if value := stringField(values, key); value != "" {
			return value
		}
	}
	return ""
}

func nestedString(values map[string]any, parent, key string) string {
	child, _ := values[parent].(map[string]any)
	return stringField(child, key)
}

func cefHeader(value string) string {
	value = strings.ReplaceAll(value, "\\", "\\\\")
	value = strings.ReplaceAll(value, "|", "\\|")
	return sanitizeCEF(value)
}

func cefExtension(value string) string {
	value = strings.ReplaceAll(value, "\\", "\\\\")
	value = strings.ReplaceAll(value, "=", "\\=")
	value = strings.ReplaceAll(value, "\r", "\\r")
	value = strings.ReplaceAll(value, "\n", "\\n")
	return value
}

func sanitizeCEF(value string) string {
	return strings.Map(func(character rune) rune {
		if character < 0x20 || character == 0x7f {
			return ' '
		}
		return character
	}, value)
}
