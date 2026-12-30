package config

import (
	"errors"
	"os"
	"path"
	"runtime"
	"strings"
)

// Directories contains the platform defaults used when no CLI, environment,
// or configuration-file override supplies a directory.
type Directories struct {
	Config string
	Data   string
	Cache  string
	Log    string
	Backup string
}

// DefaultDirectories resolves the invoking user's application directories.
func DefaultDirectories(internalOrg, internalName string) (Directories, error) {
	return UserDirectories(internalOrg, internalName)
}

// UserDirectories resolves the invoking user's paths even when the process is
// elevated. The server's default user scope and native application use it.
func UserDirectories(internalOrg, internalName string) (Directories, error) {
	return resolveDefaultDirectories(internalOrg, internalName, false)
}

// SystemDirectories resolves privileged service paths independently of the
// identity that asks for them. Callers must enforce authorization separately.
func SystemDirectories(internalOrg, internalName string) (Directories, error) {
	return resolveDefaultDirectories(internalOrg, internalName, true)
}

func resolveDefaultDirectories(internalOrg, internalName string, privileged bool) (Directories, error) {
	if !validPathSegment.MatchString(internalOrg) || !validPathSegment.MatchString(internalName) {
		return Directories{}, errors.New("invalid internal application path")
	}
	container := isContainer()
	if container {
		return DirectoriesFor(runtime.GOOS, "", false, true, "", "", "", internalOrg, internalName, internalName)
	}
	if privileged {
		return DirectoriesFor(runtime.GOOS, "", true, false, os.Getenv("ProgramData"), os.Getenv("APPDATA"), os.Getenv("LOCALAPPDATA"), internalOrg, internalName, internalName)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Directories{}, err
	}
	return DirectoriesFor(runtime.GOOS, home, privileged, container,
		os.Getenv("ProgramData"), os.Getenv("APPDATA"), os.Getenv("LOCALAPPDATA"), internalOrg, internalName, internalName)
}

// DirectoriesFor resolves platform defaults with explicit host details, which
// also lets tests cover system, user, and container path layouts.
func DirectoriesFor(goos, home string, privileged, container bool, programData, appData, localAppData, internalOrg, internalName, projectName string) (Directories, error) {
	if !validPathSegment.MatchString(internalOrg) || !validPathSegment.MatchString(internalName) {
		return Directories{}, errors.New("invalid internal application path")
	}
	if !validPathSegment.MatchString(projectName) {
		return Directories{}, errors.New("invalid project path")
	}
	join := func(parts ...string) string {
		result := path.Join(parts...)
		if goos == "windows" {
			return strings.ReplaceAll(result, "/", `\`)
		}
		return result
	}
	joinFrom := func(root string, parts ...string) string {
		allParts := append([]string{root}, parts...)
		return join(allParts...)
	}
	if container {
		return Directories{
			Config: join("/config", projectName),
			Data:   join("/data", projectName),
			Cache:  join("/data", projectName, "cache"),
			Log:    join("/data", "log", projectName),
			Backup: join("/data", "backups", projectName),
		}, nil
	}
	switch goos {
	case "linux", "freebsd", "openbsd", "netbsd":
		if privileged {
			configRoot, dataRoot, cacheRoot, logRoot, backupRoot := "/etc", "/var/lib", "/var/cache", "/var/log", "/mnt/Backups"
			if goos != "linux" {
				configRoot, dataRoot, backupRoot = "/usr/local/etc", "/var/db", "/var/backups"
			}
			return Directories{
				Config: joinFrom(configRoot, internalOrg, internalName),
				Data:   joinFrom(dataRoot, internalOrg, internalName),
				Cache:  joinFrom(cacheRoot, internalOrg, internalName),
				Log:    joinFrom(logRoot, internalOrg, internalName),
				Backup: joinFrom(backupRoot, internalOrg, internalName),
			}, nil
		}
		if !isAbsoluteDirectory(goos, home) {
			return Directories{}, errors.New("home directory must be absolute for user paths")
		}
		return Directories{
			Config: joinFrom(home, ".config", internalOrg, internalName),
			Data:   joinFrom(home, ".local", "share", internalOrg, internalName),
			Cache:  joinFrom(home, ".cache", internalOrg, internalName),
			Log:    joinFrom(home, ".local", "log", internalOrg, internalName),
			Backup: joinFrom(home, ".local", "share", "Backups", internalOrg, internalName),
		}, nil
	case "darwin":
		base := join(home, "Library", "Application Support", internalOrg, internalName)
		dataDir := base
		cacheRoot, logRoot, backupRoot := join(home, "Library", "Caches"), join(home, "Library", "Logs"), join(home, "Library", "Backups")
		if privileged {
			base = join("/Library", "Application Support", internalOrg, internalName)
			dataDir = join(base, "data")
			cacheRoot, logRoot, backupRoot = "/Library/Caches", "/Library/Logs", "/Library/Backups"
		} else if !isAbsoluteDirectory(goos, home) {
			return Directories{}, errors.New("home directory must be absolute for user paths")
		}
		return Directories{
			Config: base,
			Data:   dataDir,
			Cache:  joinFrom(cacheRoot, internalOrg, internalName),
			Log:    joinFrom(logRoot, internalOrg, internalName),
			Backup: joinFrom(backupRoot, internalOrg, internalName),
		}, nil
	case "windows":
		if privileged {
			if !isAbsoluteDirectory(goos, programData) {
				return Directories{}, errors.New("ProgramData must be an absolute directory")
			}
			base := join(programData, internalOrg, internalName)
			return Directories{
				Config: base,
				Data:   join(base, "data"),
				Cache:  join(base, "cache"),
				Log:    join(base, "logs"),
				Backup: joinFrom(programData, "Backups", internalOrg, internalName),
			}, nil
		}
		if !isAbsoluteDirectory(goos, appData) || !isAbsoluteDirectory(goos, localAppData) {
			return Directories{}, errors.New("AppData and LocalAppData must be absolute directories")
		}
		base := join(localAppData, internalOrg, internalName)
		return Directories{
			Config: join(appData, internalOrg, internalName),
			Data:   base,
			Cache:  join(base, "cache"),
			Log:    join(base, "logs"),
			Backup: joinFrom(localAppData, "Backups", internalOrg, internalName),
		}, nil
	default:
		return Directories{}, errors.New("unsupported operating system")
	}
}

func isAbsoluteDirectory(goos, value string) bool {
	if goos != "windows" {
		return path.IsAbs(value)
	}
	cleaned := strings.ReplaceAll(value, "/", `\`)
	if len(cleaned) >= 3 && ((cleaned[0] >= 'A' && cleaned[0] <= 'Z') || (cleaned[0] >= 'a' && cleaned[0] <= 'z')) && cleaned[1] == ':' && cleaned[2] == '\\' {
		return true
	}
	if !strings.HasPrefix(cleaned, `\\`) {
		return false
	}
	parts := strings.FieldsFunc(strings.TrimPrefix(cleaned, `\\`), func(character rune) bool { return character == '\\' })
	return len(parts) >= 2
}

func isContainer() bool {
	if _, err := os.Stat("/run/systemd/system"); err == nil {
		return false
	}
	if _, err := os.Stat("/sbin/openrc-run"); err == nil {
		if _, err := os.Stat("/run/openrc"); err == nil {
			return false
		}
	}
	if os.Getenv("container") != "" || os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return true
	}
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}
