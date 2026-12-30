package database

import (
	"context"
	"errors"
	"time"
)

// SecurityThanksEntry is the public portion of one disclosed security report.
type SecurityThanksEntry struct {
	Credit   string
	Date     string
	Severity string
}

// ListSecurityThanks returns only visible entries, newest first.
func (store *Store) ListSecurityThanks(ctx context.Context) ([]SecurityThanksEntry, error) {
	if store == nil {
		return nil, errors.New("database unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	entries := make([]SecurityThanksEntry, 0)
	err := store.Read(ctx, func(query ReadQuerier) error {
		rows, err := query.QueryContext(ctx, "SELECT credit, disclosed_on, severity FROM "+store.table("security_thanks")+" WHERE visible = ? ORDER BY disclosed_on DESC, tracking_id ASC", true)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var entry SecurityThanksEntry
			if err := rows.Scan(&entry.Credit, &entry.Date, &entry.Severity); err != nil {
				return err
			}
			date, err := parseSecurityDisclosureDate(entry.Date)
			if err != nil {
				return errors.New("invalid security disclosure date")
			}
			entry.Date = date
			switch entry.Severity {
			case "critical", "high", "medium", "low", "informational":
			default:
				return errors.New("invalid security disclosure severity")
			}
			entries = append(entries, entry)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

func parseSecurityDisclosureDate(value string) (string, error) {
	for _, layout := range []string{"2006-01-02", time.RFC3339Nano, "2006-01-02 15:04:05 -0700 MST"} {
		parsed, err := time.Parse(layout, value)
		if err == nil {
			return parsed.UTC().Format("2006-01-02"), nil
		}
	}
	return "", errors.New("invalid security disclosure date")
}
