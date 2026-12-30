package app

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	maxWorkspaceFileBytes = 1 << 20
	maxWorkspaceFiles     = 1000
)

var (
	ErrWorkspacePath      = errors.New("workspace path is invalid or outside the workspace")
	ErrWorkspaceFileLarge = errors.New("workspace file exceeds the size limit")
	ErrChangeNotApproved  = errors.New("file change requires explicit approval")
	ErrChangeConflict     = errors.New("file changed after the proposal was created")
)

type Workspace struct {
	root *os.Root
}

type FileChange struct {
	Path         string
	ExpectedHash string
	Mode         fs.FileMode
	Content      []byte
}

func OpenWorkspace(path string) (*Workspace, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("workspace path is required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace path: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace directory: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, fmt.Errorf("inspect workspace directory: %w", err)
	}
	if !info.IsDir() {
		return nil, errors.New("workspace path is not a directory")
	}
	root, err := os.OpenRoot(resolved)
	if err != nil {
		return nil, fmt.Errorf("open workspace directory: %w", err)
	}
	return &Workspace{root: root}, nil
}

func (workspace *Workspace) Close() error {
	if workspace == nil || workspace.root == nil {
		return nil
	}
	return workspace.root.Close()
}

func (workspace *Workspace) ListFiles() ([]string, error) {
	if workspace == nil || workspace.root == nil {
		return nil, errors.New("workspace is unavailable")
	}
	files := make([]string, 0)
	var walk func(string) error
	walk = func(directory string) error {
		opened, err := workspace.root.Open(directory)
		if err != nil {
			return err
		}
		entries, readErr := opened.ReadDir(-1)
		closeErr := opened.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		for _, entry := range entries {
			path := entry.Name()
			if directory != "." {
				path = directory + "/" + path
			}
			if entry.IsDir() {
				if entry.Name() != ".git" {
					if err := walk(path); err != nil {
						return err
					}
				}
				continue
			}
			if entry.Type()&fs.ModeSymlink != 0 || sensitiveWorkspacePath(path) {
				continue
			}
			files = append(files, path)
			if len(files) > maxWorkspaceFiles {
				return errors.New("workspace file listing exceeds the limit")
			}
		}
		return nil
	}
	err := walk(".")
	if err != nil {
		return nil, fmt.Errorf("list workspace files: %w", err)
	}
	return files, nil
}

func (workspace *Workspace) ReadFile(path string) ([]byte, error) {
	if workspace == nil || workspace.root == nil {
		return nil, errors.New("workspace is unavailable")
	}
	clean, err := cleanWorkspacePath(path)
	if err != nil {
		return nil, err
	}
	if sensitiveWorkspacePath(clean) {
		return nil, ErrWorkspacePath
	}
	file, err := workspace.root.Open(clean)
	if err != nil {
		return nil, fmt.Errorf("read workspace file: %w", err)
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(io.LimitReader(file, maxWorkspaceFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read workspace file: %w", err)
	}
	if len(content) > maxWorkspaceFileBytes {
		return nil, ErrWorkspaceFileLarge
	}
	return content, nil
}

func (workspace *Workspace) ProposeFileChange(path string, content []byte) (FileChange, error) {
	if len(content) > maxWorkspaceFileBytes {
		return FileChange{}, ErrWorkspaceFileLarge
	}
	current, err := workspace.ReadFile(path)
	if err != nil {
		return FileChange{}, err
	}
	clean, err := cleanWorkspacePath(path)
	if err != nil {
		return FileChange{}, err
	}
	if sensitiveWorkspacePath(clean) {
		return FileChange{}, ErrWorkspacePath
	}
	info, err := workspace.root.Stat(clean)
	if err != nil {
		return FileChange{}, fmt.Errorf("inspect workspace file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return FileChange{}, errors.New("workspace changes require a regular file")
	}
	digest := sha256.Sum256(current)
	return FileChange{Path: clean, ExpectedHash: hex.EncodeToString(digest[:]), Mode: info.Mode().Perm(), Content: append([]byte(nil), content...)}, nil
}

func (workspace *Workspace) ApplyFileChange(change FileChange, approved bool) error {
	if workspace == nil || workspace.root == nil {
		return errors.New("workspace is unavailable")
	}
	if !approved {
		return ErrChangeNotApproved
	}
	clean, err := cleanWorkspacePath(change.Path)
	if err != nil || clean != change.Path || sensitiveWorkspacePath(clean) {
		return ErrWorkspacePath
	}
	if len(change.Content) > maxWorkspaceFileBytes {
		return ErrWorkspaceFileLarge
	}
	current, err := workspace.ReadFile(clean)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(current)
	if !strings.EqualFold(change.ExpectedHash, hex.EncodeToString(digest[:])) {
		return ErrChangeConflict
	}

	directory := filepath.ToSlash(filepath.Dir(clean))
	if directory == "." {
		directory = "."
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return fmt.Errorf("create staged workspace file: %w", err)
	}
	temporary := filepath.ToSlash(filepath.Join(directory, ".casai-"+hex.EncodeToString(nonce[:])+".tmp"))
	mode := change.Mode.Perm()
	if mode == 0 {
		mode = 0600
	}
	file, err := workspace.root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("create staged workspace file: %w", err)
	}
	if _, err := file.Write(change.Content); err != nil {
		_ = file.Close()
		_ = workspace.root.Remove(temporary)
		return fmt.Errorf("write staged workspace file: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = workspace.root.Remove(temporary)
		return fmt.Errorf("sync staged workspace file: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = workspace.root.Remove(temporary)
		return fmt.Errorf("close staged workspace file: %w", err)
	}
	if err := workspace.root.Rename(temporary, clean); err != nil {
		_ = workspace.root.Remove(temporary)
		return fmt.Errorf("apply approved workspace change: %w", err)
	}
	return nil
}

func cleanWorkspacePath(path string) (string, error) {
	path = strings.ReplaceAll(path, "\\", "/")
	if !fs.ValidPath(path) || path == "." || filepath.IsAbs(path) || filepath.VolumeName(path) != "" {
		return "", ErrWorkspacePath
	}
	return path, nil
}

func sensitiveWorkspacePath(path string) bool {
	normalized := strings.ToLower(filepath.ToSlash(path))
	base := strings.ToLower(filepath.Base(path))
	if base == ".env" || strings.HasPrefix(base, ".env.") || base == ".netrc" || base == ".npmrc" || base == ".pypirc" || base == "server.token" || base == "credentials" || strings.HasPrefix(base, "credentials.") || base == "secrets" || strings.HasPrefix(base, "secrets.") || normalized == ".claude/settings.local.json" || strings.HasSuffix(normalized, "/.claude/settings.local.json") {
		return true
	}
	extension := strings.ToLower(filepath.Ext(base))
	if extension == ".pem" || extension == ".key" || extension == ".p12" || extension == ".pfx" || extension == ".keystore" {
		return true
	}
	return strings.HasPrefix(base, "id_")
}
