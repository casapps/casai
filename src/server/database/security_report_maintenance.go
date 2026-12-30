package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var securityMaintenanceTrackingID = regexp.MustCompile(`^sec_[a-f0-9]{16}$`)
var securityMaintenanceCVEID = regexp.MustCompile(`^CVE-[0-9]{4}-[0-9]{4,}$`)

// SecurityReportMetadata contains report metadata and never includes plaintext.
type SecurityReportMetadata struct {
	TrackingID        string
	Status            string
	Severity          string
	Component         string
	CreatedAt         string
	UpdatedAt         string
	ResearcherComment string
	DisclosureDate    sql.NullString
	CVEID             sql.NullString
	CreditPref        string
	CreditName        sql.NullString
}

// SecurityReportUpdate contains the fields an operator may change.
type SecurityReportUpdate struct {
	Status            *string
	Severity          *string
	ResearcherComment *string
	DisclosureDate    *string
	CVEID             *string
	ActorType         string
	ActorID           string
}

// SecurityReportUpdateResult describes a persisted state transition.
type SecurityReportUpdateResult struct {
	TrackingID string
	OldStatus  string
	Status     string
	OldCVEID   string
	CVEID      string
	Changed    bool
}

// ListSecurityReports returns metadata only, newest first.
func (store *Store) ListSecurityReports(ctx context.Context, status string) ([]SecurityReportMetadata, error) {
	if store == nil {
		return nil, errors.New("security report store is unavailable")
	}
	if status != "" && !validMaintenanceReportStatus(status) {
		return nil, errors.New("security report status is invalid")
	}
	query := "SELECT tracking_id, status, severity, component, CAST(created_at AS TEXT), CAST(updated_at AS TEXT) FROM " + store.table("security_reports")
	args := []any{}
	if status != "" {
		query += " WHERE status = ?"
		args = append(args, status)
	}
	query += " ORDER BY created_at DESC, tracking_id"
	reports := make([]SecurityReportMetadata, 0)
	err := store.Read(ctx, func(reader ReadQuerier) error {
		rows, err := reader.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var report SecurityReportMetadata
			if err := rows.Scan(&report.TrackingID, &report.Status, &report.Severity, &report.Component, &report.CreatedAt, &report.UpdatedAt); err != nil {
				return err
			}
			reports = append(reports, report)
		}
		return rows.Err()
	})
	return reports, err
}

// GetSecurityReportMetadata returns one report's public-to-operator metadata only.
func (store *Store) GetSecurityReportMetadata(ctx context.Context, trackingID string) (SecurityReportMetadata, error) {
	if store == nil || !securityMaintenanceTrackingID.MatchString(trackingID) {
		return SecurityReportMetadata{}, errors.New("security report tracking id is invalid")
	}
	var report SecurityReportMetadata
	err := store.Read(ctx, func(reader ReadQuerier) error {
		return reader.QueryRowContext(ctx, "SELECT tracking_id, status, severity, component, CAST(created_at AS TEXT), CAST(updated_at AS TEXT), researcher_comment, CAST(disclosure_date AS VARCHAR(10)), cve_id, credit_pref, credit_name FROM "+store.table("security_reports")+" WHERE tracking_id = ?", trackingID).Scan(&report.TrackingID, &report.Status, &report.Severity, &report.Component, &report.CreatedAt, &report.UpdatedAt, &report.ResearcherComment, &report.DisclosureDate, &report.CVEID, &report.CreditPref, &report.CreditName)
	})
	return report, err
}

// ExportSecurityReportCiphertext returns only the at-rest encrypted report body.
func (store *Store) ExportSecurityReportCiphertext(ctx context.Context, trackingID string) ([]byte, string, error) {
	if store == nil || !securityMaintenanceTrackingID.MatchString(trackingID) {
		return nil, "", errors.New("security report tracking id is invalid")
	}
	var ciphertext []byte
	var algorithm string
	err := store.Read(ctx, func(reader ReadQuerier) error {
		return reader.QueryRowContext(ctx, "SELECT body_enc, body_alg FROM "+store.table("security_reports")+" WHERE tracking_id = ?", trackingID).Scan(&ciphertext, &algorithm)
	})
	return ciphertext, algorithm, err
}

// UpdateSecurityReport atomically changes report metadata and its audit record.
func (store *Store) UpdateSecurityReport(ctx context.Context, trackingID string, update SecurityReportUpdate) (SecurityReportUpdateResult, error) {
	result := SecurityReportUpdateResult{TrackingID: trackingID}
	if store == nil || !securityMaintenanceTrackingID.MatchString(trackingID) {
		return result, errors.New("security report tracking id is invalid")
	}
	if update.ActorType == "" || update.ActorID == "" {
		return result, errors.New("security report audit actor is invalid")
	}
	if update.Status == nil && update.Severity == nil && update.ResearcherComment == nil && update.DisclosureDate == nil && update.CVEID == nil {
		return result, errors.New("security report update has no fields")
	}
	if update.Status != nil && !validMaintenanceReportStatus(*update.Status) {
		return result, errors.New("security report status is invalid")
	}
	if update.Severity != nil && !validMaintenanceReportSeverity(*update.Severity) {
		return result, errors.New("security report severity is invalid")
	}
	if update.ResearcherComment != nil && (len([]rune(*update.ResearcherComment)) > 2000 || strings.ContainsRune(*update.ResearcherComment, 0)) {
		return result, errors.New("security report comment is invalid")
	}
	if update.DisclosureDate != nil && *update.DisclosureDate != "" {
		if _, err := time.Parse("2006-01-02", *update.DisclosureDate); err != nil {
			return result, errors.New("security report disclosure date is invalid")
		}
	}
	if update.CVEID != nil && *update.CVEID != "" && !securityMaintenanceCVEID.MatchString(*update.CVEID) {
		return result, errors.New("security report CVE id is invalid")
	}
	err := store.Write(ctx, func(tx *sql.Tx) error {
		var oldStatus, oldCVE, severity, comment, creditPref string
		var disclosure, creditName sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT status, COALESCE(cve_id,''), severity, researcher_comment, disclosure_date, credit_pref, credit_name FROM "+store.table("security_reports")+" WHERE tracking_id = ?", trackingID).Scan(&oldStatus, &oldCVE, &severity, &comment, &disclosure, &creditPref, &creditName); err != nil {
			return err
		}
		newStatus, newCVE := oldStatus, oldCVE
		if update.Status != nil {
			if !securityMaintenanceStatusCanAdvance(oldStatus, *update.Status) {
				return errors.New("security report status cannot move backward")
			}
			newStatus = *update.Status
		}
		if update.Severity != nil {
			severity = *update.Severity
		}
		if update.ResearcherComment != nil {
			comment = *update.ResearcherComment
		}
		if update.CVEID != nil {
			newCVE = *update.CVEID
		}
		newDisclosure := ""
		if disclosure.Valid {
			newDisclosure = disclosure.String
		}
		if update.DisclosureDate != nil {
			newDisclosure = *update.DisclosureDate
		}
		var closedAt any
		if newStatus == "disclosed" || newStatus == "wont_fix" {
			closedAt = time.Now().UTC().Format(time.RFC3339Nano)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE "+store.table("security_reports")+" SET status=?, severity=?, researcher_comment=?, disclosure_date=NULLIF(?,''), cve_id=NULLIF(?,''), updated_at=CURRENT_TIMESTAMP, closed_at=COALESCE(closed_at, ?) WHERE tracking_id=?", newStatus, severity, comment, newDisclosure, newCVE, closedAt, trackingID); err != nil {
			return err
		}
		if oldStatus != "disclosed" && newStatus == "disclosed" && creditPref != "no" {
			credit := ""
			if creditPref == "anon" {
				var anonymousCount int
				if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+store.table("security_thanks")+" WHERE credit LIKE 'Anonymous Researcher #%'").Scan(&anonymousCount); err != nil {
					return err
				}
				credit = fmt.Sprintf("Anonymous Researcher #%d", anonymousCount+1)
			} else if creditName.Valid && creditName.String != "" {
				credit = creditName.String
			}
			if credit != "" {
				_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("security_thanks")+" (tracking_id, credit, severity, disclosed_on) VALUES (?, ?, ?, ?) ON CONFLICT(tracking_id) DO NOTHING", trackingID, credit, severity, time.Now().UTC().Format("2006-01-02"))
				if err != nil {
					return err
				}
			}
		}
		result = SecurityReportUpdateResult{TrackingID: trackingID, OldStatus: oldStatus, Status: newStatus, OldCVEID: oldCVE, CVEID: newCVE, Changed: oldStatus != newStatus || oldCVE != newCVE}
		details := fmt.Sprintf("actor.type=%s actor.id=%s tracking_id=%s old_status=%s new_status=%s", update.ActorType, update.ActorID, trackingID, oldStatus, newStatus)
		_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("audit_log")+" (timestamp, level, category, action, target_type, target_id, details, success) VALUES (?, 'info', 'security', 'security.report_updated', 'security_report', ?, ?, 1)", time.Now().UTC().Unix(), trackingID, details)
		return err
	})
	return result, err
}

// RecordSecurityReportExported records encrypted-body export without report content.
func (store *Store) RecordSecurityReportExported(ctx context.Context, trackingID, actorType, actorID string) error {
	if store == nil || !securityMaintenanceTrackingID.MatchString(trackingID) || actorType == "" || actorID == "" {
		return errors.New("security report export audit fields are invalid")
	}
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("audit_log")+" (timestamp, level, category, action, target_type, target_id, details, success) VALUES (?, 'info', 'security', 'security.report_exported', 'security_report', ?, ?, 1)", time.Now().UTC().Unix(), trackingID, "actor.type="+actorType+" actor.id="+actorID)
		return err
	})
}

func validMaintenanceReportStatus(status string) bool {
	return status == "received" || status == "triaged" || status == "confirmed" || status == "patching" || status == "disclosed" || status == "wont_fix"
}
func validMaintenanceReportSeverity(severity string) bool {
	return severity == "critical" || severity == "high" || severity == "medium" || severity == "low" || severity == "informational"
}
func securityMaintenanceStatusCanAdvance(oldStatus, newStatus string) bool {
	order := map[string]int{"received": 0, "triaged": 1, "confirmed": 2, "patching": 3, "disclosed": 4}
	if oldStatus == "wont_fix" {
		return newStatus == "wont_fix"
	}
	return validMaintenanceReportStatus(oldStatus) && validMaintenanceReportStatus(newStatus) && (newStatus == "wont_fix" || order[newStatus] >= order[oldStatus])
}
