package logrotation

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type File struct {
	Path     string
	Policy   string
	Keep     string
	Compress bool
	Audit    bool
}

var rotatedNamePattern = regexp.MustCompile(`^(?:[0-9]{8}T[0-9]{6}Z(?:-[0-9]+)?|[0-9]{4}-[0-9]{2}-[0-9]{2}(?:\.[0-9]+)?)(?:\.gz)?$`)

// Rotate applies one configured rotation policy to each existing log file.
func Rotate(ctx context.Context, files []File, now time.Time) error {
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := rotateFile(file, now); err != nil {
			return fmt.Errorf("rotate %s: %w", filepath.Base(file.Path), err)
		}
	}
	return nil
}

func rotateFile(file File, now time.Time) error {
	if file.Path == "" || filepath.Base(file.Path) != file.Path && (!filepath.IsAbs(file.Path) || filepath.Clean(file.Path) != file.Path) {
		return errors.New("log path must be a file name or a clean absolute path")
	}
	active := filepath.Clean(file.Path)
	info, err := os.Lstat(active)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("log path is not a regular file")
	}
	policy := strings.TrimSpace(file.Policy)
	if policy == "" {
		policy = "weekly,50MB"
	}
	due, err := rotationDue(policy, info, now)
	if err != nil {
		return err
	}
	if !due {
		return pruneRotated(active, file.Keep, now)
	}
	if file.Audit {
		return rotateAudit(file, now)
	}
	rotated := active + "." + now.UTC().Format("20060102T150405Z")
	for suffix := 1; ; suffix++ {
		if _, err := os.Lstat(rotated); errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil {
			return err
		}
		rotated = fmt.Sprintf("%s.%s-%d", active, now.UTC().Format("20060102T150405Z"), suffix)
	}
	if err := os.Rename(active, rotated); err != nil {
		return err
	}
	if file.Keep == "none" || file.Keep == "" {
		if err := os.Remove(rotated); err != nil {
			return err
		}
		return nil
	}
	if file.Compress {
		if err := compressFile(rotated); err != nil {
			if _, statErr := os.Stat(rotated); statErr == nil {
				_ = os.Rename(rotated, active)
			}
			return err
		}
	}
	return pruneRotated(active, file.Keep, now)
}

func rotationDue(policy string, info os.FileInfo, now time.Time) (bool, error) {
	if policy == "never" {
		return false, nil
	}
	parts := strings.Split(policy, ",")
	if len(parts) > 2 {
		return false, errors.New("rotation policy has too many parts")
	}
	for _, raw := range parts {
		part := strings.TrimSpace(raw)
		if part == "" {
			return false, errors.New("rotation policy contains an empty part")
		}
		if size, ok, err := parseSize(part); ok || err != nil {
			if err != nil {
				return false, err
			}
			if info.Size() >= size {
				return true, nil
			}
			continue
		}
		if timePolicyDue(part, info.ModTime(), now) {
			return true, nil
		}
		if !oneOfRotationPolicies(part) {
			return false, errors.New("rotation policy is invalid")
		}
	}
	return false, nil
}

func oneOfRotationPolicies(value string) bool {
	switch value {
	case "daily", "weekly", "monthly", "yearly":
		return true
	default:
		return false
	}
}

func timePolicyDue(policy string, modified, now time.Time) bool {
	modified, now = modified.UTC(), now.UTC()
	switch policy {
	case "daily":
		return modified.YearDay() != now.YearDay() || modified.Year() != now.Year()
	case "weekly":
		monday := func(value time.Time) time.Time {
			day := (int(value.Weekday()) + 6) % 7
			return time.Date(value.Year(), value.Month(), value.Day()-day, 0, 0, 0, 0, time.UTC)
		}
		return !monday(modified).Equal(monday(now))
	case "monthly":
		return modified.Year() != now.Year() || modified.Month() != now.Month()
	case "yearly":
		return modified.Year() != now.Year()
	default:
		return false
	}
}

func parseSize(value string) (int64, bool, error) {
	units := []struct {
		suffix string
		factor int64
	}{{"KB", 1 << 10}, {"MB", 1 << 20}, {"GB", 1 << 30}}
	upper := strings.ToUpper(strings.TrimSpace(value))
	for _, unit := range units {
		if strings.HasSuffix(upper, unit.suffix) {
			amount, err := strconv.ParseInt(strings.TrimSuffix(upper, unit.suffix), 10, 64)
			if err != nil || amount < 1 || amount > (1<<62)/unit.factor {
				return 0, true, errors.New("rotation size is invalid")
			}
			return amount * unit.factor, true, nil
		}
	}
	return 0, false, nil
}

func compressFile(path string) error {
	source, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	mode := os.FileMode(0o600)
	if info, statErr := source.Stat(); statErr == nil {
		mode = info.Mode().Perm()
	}
	temporary := path + ".gz.tmp"
	destination, err := os.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	writer := gzip.NewWriter(destination)
	_, copyErr := io.Copy(writer, source)
	closeErr := writer.Close()
	syncErr := destination.Sync()
	fileCloseErr := destination.Close()
	if copyErr != nil || closeErr != nil || syncErr != nil || fileCloseErr != nil {
		_ = os.Remove(temporary)
		return errors.Join(copyErr, closeErr, syncErr, fileCloseErr)
	}
	if err := os.Rename(temporary, path+".gz"); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return os.Remove(path)
}

func pruneRotated(active, policy string, now time.Time) error {
	if policy == "forever" || policy == "" {
		return nil
	}
	entries, err := os.ReadDir(filepath.Dir(active))
	if err != nil {
		return err
	}
	base := filepath.Base(active) + "."
	rotated := make([]os.DirEntry, 0)
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), base) && rotatedNamePattern.MatchString(strings.TrimPrefix(entry.Name(), base)) {
			rotated = append(rotated, entry)
		}
	}
	sort.Slice(rotated, func(i, j int) bool { return rotated[i].Name() > rotated[j].Name() })
	if policy == "none" {
		for _, entry := range rotated {
			if err := os.Remove(filepath.Join(filepath.Dir(active), entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if count, err := strconv.Atoi(policy); err == nil && count >= 0 {
		if count > len(rotated) {
			count = len(rotated)
		}
		for _, entry := range rotated[count:] {
			if err := os.Remove(filepath.Join(filepath.Dir(active), entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	value := strings.ToLower(policy)
	if len(value) < 2 {
		return errors.New("log retention policy is invalid")
	}
	amount, err := strconv.Atoi(value[:len(value)-1])
	if err != nil || amount < 0 {
		return errors.New("log retention policy is invalid")
	}
	var cutoff time.Time
	switch value[len(value)-1] {
	case 'd':
		cutoff = now.AddDate(0, 0, -amount)
	case 'w':
		cutoff = now.AddDate(0, 0, -amount*7)
	case 'm':
		cutoff = now.AddDate(0, -amount, 0)
	default:
		return errors.New("log retention policy is invalid")
	}
	for _, entry := range rotated {
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.ModTime().Before(cutoff) {
			if err := os.Remove(filepath.Join(filepath.Dir(active), entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
