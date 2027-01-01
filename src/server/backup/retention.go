package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/casapps/casai/src/config"
)

type RetentionPolicy struct {
	MaxBackups   int
	KeepWeekly   int
	KeepMonthly  int
	KeepYearly   int
	MaxTotalSize int64
	Warn         func(string)
}

func ParseMaxTotalSize(value string, volumeBytes int64) (int64, error) {
	value = strings.TrimSpace(strings.ToUpper(value))
	if value == "" {
		return 0, errors.New("backup size limit is empty")
	}
	if disabled, err := config.ParseBool(value); err == nil && !disabled {
		return 0, nil
	}
	if strings.HasSuffix(value, "%") {
		percentage, err := strconv.ParseFloat(strings.TrimSuffix(value, "%"), 64)
		if err != nil || percentage <= 0 || percentage > 100 || volumeBytes <= 0 {
			return 0, errors.New("invalid backup size percentage or volume size")
		}
		return int64(float64(volumeBytes) * percentage / 100), nil
	}
	multiplier := int64(1)
	for _, item := range []struct {
		suffix string
		factor int64
	}{{"KB", 1 << 10}, {"MB", 1 << 20}, {"GB", 1 << 30}, {"TB", 1 << 40}, {"K", 1 << 10}, {"M", 1 << 20}, {"G", 1 << 30}, {"T", 1 << 40}, {"B", 1}} {
		suffix, factor := item.suffix, item.factor
		if strings.HasSuffix(value, suffix) {
			multiplier = factor
			value = strings.TrimSpace(strings.TrimSuffix(value, suffix))
			break
		}
	}
	amount, err := strconv.ParseInt(value, 10, 64)
	if err != nil || amount < 0 || amount > int64(^uint64(0)>>1)/multiplier {
		return 0, errors.New("invalid backup size limit")
	}
	return amount * multiplier, nil
}

type archiveFile struct {
	name string
	date time.Time
	info os.FileInfo
	keep bool
}

func ApplyRetention(directory *Directory, project string, policy RetentionPolicy) ([]string, error) {
	if directory == nil || project == "" {
		return nil, ErrDirectoryUnavailable
	}
	if policy.MaxBackups < 1 || policy.KeepWeekly < 0 || policy.KeepMonthly < 0 || policy.KeepYearly < 0 {
		return nil, errors.New("invalid backup retention policy")
	}
	if _, err := OpenDirectory(directory.path); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(directory.path)
	if err != nil {
		return nil, fmt.Errorf("read backup directory: %w", err)
	}
	dailyName := project + "-daily.tar.gz"
	hourlyName := project + "-hourly.tar.gz"
	fullPrefix := project + "_backup_"
	fullNames := regexp.MustCompile(`^` + regexp.QuoteMeta(fullPrefix) + `.*\.tar\.gz(?:\.enc)?$`)
	files := make([]archiveFile, 0)
	protectedBases := make(map[string]bool)
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		name := entry.Name()
		if name == dailyName || name == dailyName+".enc" || name == hourlyName || name == hourlyName+".enc" {
			archive, err := os.ReadFile(filepath.Join(directory.path, name))
			if err == nil {
				base, err := ArchiveBaseName(archive)
				if err == nil && base != "" {
					protectedBases[base] = true
				}
			}
			continue
		}
		if !matchesFullOrUnclassifiedBackup(name, project, fullNames) {
			continue
		}
		date := backupNameDate(name, fullPrefix)
		files = append(files, archiveFile{name: name, date: date, info: info})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].date.Equal(files[j].date) {
			return files[i].info.ModTime().Before(files[j].info.ModTime())
		}
		return files[i].date.Before(files[j].date)
	})
	keepCategory := func(category func(time.Time) bool, count int) {
		if count <= 0 {
			return
		}
		seen := 0
		for index := len(files) - 1; index >= 0 && seen < count; index-- {
			if category(files[index].date) {
				files[index].keep = true
				seen++
			}
		}
	}
	keepCategory(func(date time.Time) bool { return date.Month() == time.January && date.Day() == 1 }, policy.KeepYearly)
	keepCategory(func(date time.Time) bool {
		return date.Day() == 1 && (policy.KeepYearly == 0 || date.Month() != time.January)
	}, policy.KeepMonthly)
	keepCategory(func(date time.Time) bool {
		if date.Weekday() != time.Sunday || policy.KeepYearly > 0 && date.Month() == time.January && date.Day() == 1 {
			return false
		}
		return policy.KeepMonthly == 0 || date.Day() != 1
	}, policy.KeepWeekly)
	dailyCount := 0
	for index := len(files) - 1; index >= 0; index-- {
		file := &files[index]
		if file.keep || policy.KeepYearly > 0 && file.date.Month() == time.January && file.date.Day() == 1 || policy.KeepMonthly > 0 && file.date.Day() == 1 || policy.KeepWeekly > 0 && file.date.Weekday() == time.Sunday {
			continue
		}
		if dailyCount < policy.MaxBackups {
			file.keep = true
			dailyCount++
		}
	}
	deleted := make([]string, 0)
	deletedSet := make(map[string]bool)
	for _, file := range files {
		if file.keep || protectedBases[file.name] {
			continue
		}
		if err := os.Remove(filepath.Join(directory.path, file.name)); err != nil {
			return deleted, fmt.Errorf("delete expired backup %s: %w", file.name, err)
		}
		deleted = append(deleted, file.name)
		deletedSet[file.name] = true
	}
	if policy.MaxTotalSize > 0 {
		total := int64(0)
		for _, entry := range entries {
			name := entry.Name()
			isRolling := name == dailyName || name == dailyName+".enc" || name == hourlyName || name == hourlyName+".enc"
			if deletedSet[name] || !matchesFullOrUnclassifiedBackup(name, project, fullNames) && !isRolling {
				continue
			}
			if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
				total += info.Size()
			}
		}
		for _, file := range files {
			if deletedSet[file.name] || protectedBases[file.name] || total <= policy.MaxTotalSize {
				continue
			}
			if err := os.Remove(filepath.Join(directory.path, file.name)); err != nil {
				return deleted, fmt.Errorf("delete backup over size cap %s: %w", file.name, err)
			}
			total -= file.info.Size()
			deleted = append(deleted, file.name)
			deletedSet[file.name] = true
		}
		if total > policy.MaxTotalSize && policy.Warn != nil {
			policy.Warn("backup.cap_exceeded_protected_restore_set")
		}
	}
	return deleted, nil
}

func matchesFullOrUnclassifiedBackup(name, project string, fullNames *regexp.Regexp) bool {
	if fullNames.MatchString(name) {
		return true
	}
	return strings.HasPrefix(name, project+"-") && strings.Contains(name, ".tar.gz")
}

func backupNameDate(name, prefix string) time.Time {
	value := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".enc"), ".tar.gz")
	if separator := strings.LastIndexByte(value, '_'); separator >= 0 {
		suffix := value[separator+1:]
		if len(suffix) == 2 {
			if _, err := strconv.Atoi(suffix); err == nil {
				value = value[:separator]
			}
		}
	}
	for _, layout := range []string{"2006-01-02_150405", "2006-01-02"} {
		if parsed, err := time.ParseInLocation(layout, value, time.UTC); err == nil {
			return parsed
		}
	}
	return time.Time{}
}
