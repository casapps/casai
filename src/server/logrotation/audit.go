package logrotation

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const emptyAuditHash = "0000000000000000000000000000000000000000000000000000000000000000"

var auditIDEncoding = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

type AuditIntegrityError struct {
	File   string
	Line   int
	Reason string
}

func (err *AuditIntegrityError) Error() string {
	return fmt.Sprintf("audit log integrity check failed: file=%s line=%d reason=%s", filepath.Base(err.File), err.Line, err.Reason)
}

var auditPathLocks sync.Map
var reportedAuditFailures sync.Map

func auditPathLock(path string) *sync.Mutex {
	lock, _ := auditPathLocks.LoadOrStore(filepath.Clean(path), &sync.Mutex{})
	return lock.(*sync.Mutex)
}

// VerifyAudit checks the active audit file against its hash chain and anchor.
func VerifyAudit(path string) error {
	lock := auditPathLock(path)
	lock.Lock()
	defer lock.Unlock()
	_, err := auditTail(path)
	return err
}

// AppendAudit appends one JSON event and links it to the preceding exact line.
func AppendAudit(path string, event map[string]any) error {
	_, _, err := AppendAuditRecord(path, event)
	return err
}

// AppendAuditRecord appends an event and returns its exact stored JSON line and ID.
func AppendAuditRecord(path string, event map[string]any) ([]byte, string, error) {
	return AppendAuditRecordFormat(path, event, "ocsf")
}

// AppendAuditRecordFormat appends an event using the selected OCSF or CEF encoding.
func AppendAuditRecordFormat(path string, event map[string]any, format string) ([]byte, string, error) {
	if path == "" || event == nil {
		return nil, "", errors.New("audit path and event are required")
	}
	if format != "ocsf" && format != "cef" {
		return nil, "", fmt.Errorf("unsupported audit format %q", format)
	}
	lock := auditPathLock(path)
	lock.Lock()
	defer lock.Unlock()
	previous, integrityErr := auditTail(path)
	if integrityErr != nil {
		product, _ := event["product"].(map[string]any)
		if err := reportAuditIntegrityLocked(path, integrityErr, previous, format, product); err != nil {
			return nil, "", err
		}
		previous, _ = auditTail(path)
	}
	entry := make(map[string]any, len(event)+1)
	for key, value := range event {
		if key != "prev" {
			entry[key] = value
		}
	}
	if entry["event"] == nil {
		entry["event"] = entry["action"]
	}
	delete(entry, "action")
	delete(entry, "event_id")
	if eventName, ok := entry["event"].(string); !ok || strings.TrimSpace(eventName) == "" {
		return nil, "", errors.New("audit event name is required")
	}
	if entry["severity"] == nil {
		entry["severity"] = entry["level"]
	}
	delete(entry, "level")
	if severity, ok := entry["severity"].(string); !ok || severity == "" {
		entry["severity"] = "info"
	}
	if entry["time"] == nil {
		entry["time"] = entry["timestamp"]
	}
	delete(entry, "timestamp")
	if entry["id"] == nil {
		identifier, err := newAuditID(time.Now().UTC())
		if err != nil {
			return nil, "", fmt.Errorf("generate audit event id: %w", err)
		}
		entry["id"] = identifier
	}
	identifier, ok := entry["id"].(string)
	if !ok || len(identifier) != 26 {
		return nil, "", errors.New("audit event id must be a 26-character ULID")
	}
	if entry["result"] == nil {
		if success, ok := entry["success"].(bool); ok {
			entry["result"] = "failure"
			if success {
				entry["result"] = "success"
			}
		}
	}
	delete(entry, "success")
	if entry["time"] == nil {
		entry["time"] = time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	}
	details, ok := entry["details"].(map[string]any)
	if !ok {
		details = make(map[string]any)
		entry["details"] = details
	} else {
		copied := make(map[string]any, len(details)+1)
		for key, value := range details {
			copied[key] = value
		}
		details = copied
		entry["details"] = details
	}
	details["audit_id"] = identifier
	if entry["actor"] == nil {
		entry["actor"] = map[string]any{"type": "system"}
	}
	if entry["category"] == nil {
		entry["category"] = "system"
	}
	if entry["result"] == nil {
		entry["result"] = "success"
	}
	if details, ok := entry["details"].(string); ok {
		entry["details"] = map[string]any{"message": details}
	}
	entry["prev"] = previous
	line, err := marshalAuditLine(entry, format)
	if err != nil {
		return nil, "", fmt.Errorf("encode audit event: %w", err)
	}
	line = append(line, '\n')
	if err := appendAuditLine(path, line); err != nil {
		return nil, "", err
	}
	return append([]byte(nil), line[:len(line)-1]...), identifier, nil
}

// ReportAuditIntegrity records a detected chain failure without exposing entry contents.
func ReportAuditIntegrity(path string, integrityErr error) error {
	return ReportAuditIntegrityFormat(path, integrityErr, "ocsf")
}

// ReportAuditIntegrityFormat records a chain failure using the configured format.
func ReportAuditIntegrityFormat(path string, integrityErr error, format string, product ...map[string]any) error {
	if path == "" || integrityErr == nil {
		return errors.New("audit path and integrity error are required")
	}
	if format != "ocsf" && format != "cef" {
		return fmt.Errorf("unsupported audit format %q", format)
	}
	lock := auditPathLock(path)
	lock.Lock()
	defer lock.Unlock()
	previous, _ := auditTail(path)
	var metadata map[string]any
	if len(product) != 0 {
		metadata = product[0]
	}
	return reportAuditIntegrityLocked(path, integrityErr, previous, format, metadata)
}

func reportAuditIntegrityLocked(path string, integrityErr error, previous, format string, product map[string]any) error {
	var chainErr *AuditIntegrityError
	if !errors.As(integrityErr, &chainErr) {
		return integrityErr
	}
	key := fmt.Sprintf("%s|%d|%s", filepath.Clean(path), chainErr.Line, chainErr.Reason)
	if _, loaded := reportedAuditFailures.Load(key); loaded || auditFailureAlreadyRecorded(path, chainErr) {
		return nil
	}
	details := map[string]any{"file": filepath.Base(path), "reason": chainErr.Reason}
	if chainErr.Line > 0 {
		details["line"] = chainErr.Line
	}
	identifier, err := newAuditID(time.Now().UTC())
	if err != nil {
		return err
	}
	entry := map[string]any{
		"id": identifier, "time": time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		"event": "security.audit_chain_broken", "category": "security", "severity": "critical",
		"actor": map[string]any{"type": "system"}, "details": details,
		"result": "failure", "prev": previous,
	}
	if product != nil {
		entry["product"] = product
	}
	line, err := marshalAuditLine(entry, format)
	if err != nil {
		return err
	}
	if err := appendAuditLine(path, append(line, '\n')); err != nil {
		return err
	}
	reportedAuditFailures.Store(key, struct{}{})
	return nil
}

func auditFailureAlreadyRecorded(path string, failure *AuditIntegrityError) bool {
	contents, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(contents), "\n") {
		if auditFailureMatches(line, filepath.Base(path), failure) {
			return true
		}
	}
	return false
}

func newAuditID(now time.Time) (string, error) {
	var identifier [16]byte
	milliseconds := uint64(now.UnixMilli())
	for index := 5; index >= 0; index-- {
		identifier[index] = byte(milliseconds)
		milliseconds >>= 8
	}
	if _, err := rand.Read(identifier[6:]); err != nil {
		return "", err
	}
	return auditIDEncoding.EncodeToString(identifier[:]), nil
}

func appendAuditLine(path string, line []byte) error {
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && !info.Mode().IsRegular() {
		return errors.New("audit log is not a regular file")
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	written, writeErr := file.Write(line)
	if writeErr == nil && written != len(line) {
		writeErr = io.ErrShortWrite
	}
	syncErr := file.Sync()
	closeErr := file.Close()
	return errors.Join(writeErr, syncErr, closeErr)
}

func auditAnchorPath(path string) string {
	extension := filepath.Ext(path)
	return strings.TrimSuffix(path, extension) + ".anchor"
}

func readAuditAnchor(path string) (string, bool, error) {
	anchorPath := auditAnchorPath(path)
	contents, err := os.ReadFile(anchorPath)
	if errors.Is(err, os.ErrNotExist) {
		return emptyAuditHash, false, nil
	}
	if err != nil {
		return "", false, err
	}
	anchor := strings.TrimSpace(string(contents))
	if len(anchor) != sha256.Size*2 {
		return "", true, errors.New("audit anchor is invalid")
	}
	if _, err := hex.DecodeString(anchor); err != nil || strings.ToLower(anchor) != anchor {
		return "", true, errors.New("audit anchor is invalid")
	}
	return anchor, true, nil
}

func auditTail(path string) (string, error) {
	anchor, hasAnchor, err := readAuditAnchor(path)
	if err != nil {
		return emptyAuditHash, &AuditIntegrityError{File: path, Line: 0, Reason: "anchor_mismatch"}
	}
	contents, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return anchor, nil
	}
	if err != nil {
		return emptyAuditHash, err
	}
	if len(contents) == 0 {
		return anchor, nil
	}
	lines := strings.Split(strings.TrimSuffix(string(contents), "\n"), "\n")
	previous := anchor
	var integrityErr error
	for index, line := range lines {
		lineNumber := index + 1
		recordedPrevious, parseErr := auditPrevious(line)
		if parseErr != nil || len(line) == 0 {
			if integrityErr == nil {
				integrityErr = &AuditIntegrityError{File: path, Line: lineNumber, Reason: "anchor_mismatch"}
			}
		} else {
			if lineNumber == 1 && !hasAnchor && recordedPrevious != emptyAuditHash {
				if integrityErr == nil {
					integrityErr = &AuditIntegrityError{File: path, Line: lineNumber, Reason: "anchor_missing"}
				}
			} else if recordedPrevious != previous && integrityErr == nil {
				integrityErr = &AuditIntegrityError{File: path, Line: lineNumber, Reason: "anchor_mismatch"}
			}
		}
		digest := sha256.Sum256([]byte(line))
		previous = hex.EncodeToString(digest[:])
	}
	if !strings.HasSuffix(string(contents), "\n") && integrityErr == nil {
		integrityErr = &AuditIntegrityError{File: path, Line: len(lines), Reason: "anchor_mismatch"}
	}
	return previous, integrityErr
}

func rotateAudit(file File, now time.Time) error {
	active := filepath.Clean(file.Path)
	lock := auditPathLock(active)
	lock.Lock()
	defer lock.Unlock()
	info, err := os.Lstat(active)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("audit log is not a regular file")
	}
	format := auditFileFormat(active)
	tail, integrityErr := auditTail(active)
	anchorPath := auditAnchorPath(active)
	oldAnchor, oldAnchorErr := os.ReadFile(anchorPath)
	anchorExisted := oldAnchorErr == nil
	if oldAnchorErr != nil && !errors.Is(oldAnchorErr, os.ErrNotExist) {
		return oldAnchorErr
	}
	date := now.UTC().Format("2006-01-02")
	rotated := active + "." + date
	for suffix := 1; ; suffix++ {
		if _, err := os.Lstat(rotated); errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil {
			return err
		}
		rotated = fmt.Sprintf("%s.%s.%d", active, date, suffix)
	}
	if err := writeAuditAnchor(active, tail); err != nil {
		return err
	}
	if err := os.Rename(active, rotated); err != nil {
		_ = restoreAuditAnchor(anchorPath, oldAnchor, anchorExisted)
		return err
	}
	current, err := os.OpenFile(active, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		_ = os.Rename(rotated, active)
		_ = restoreAuditAnchor(anchorPath, oldAnchor, anchorExisted)
		return err
	}
	if err := current.Close(); err != nil {
		return err
	}
	var retentionErr error
	if file.Keep == "none" || file.Keep == "" {
		retentionErr = os.Remove(rotated)
	} else {
		if file.Compress {
			if err := compressFile(rotated); err != nil {
				return err
			}
		}
		retentionErr = pruneRotated(active, file.Keep, now)
	}
	if retentionErr != nil {
		return retentionErr
	}
	if integrityErr != nil {
		if err := reportAuditIntegrityLocked(active, integrityErr, tail, format, nil); err != nil {
			return err
		}
	}
	return nil
}

func writeAuditAnchor(active, hash string) error {
	return writeAnchor(auditAnchorPath(active), hash)
}

func writeAnchor(anchorPath, hash string) error {
	file, err := os.CreateTemp(filepath.Dir(anchorPath), ".audit-anchor-*.tmp")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer func() { _ = os.Remove(temporary) }()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.WriteString(hash + "\n"); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporary, anchorPath); err != nil {
		return err
	}
	directory, err := os.Open(filepath.Dir(anchorPath))
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}

func restoreAuditAnchor(path string, contents []byte, existed bool) error {
	if !existed {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return writeAnchor(path, strings.TrimSpace(string(contents)))
}
