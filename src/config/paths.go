package config

import (
	"errors"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

var (
	ErrPathTraversal = errors.New("path traversal attempt detected")
	ErrInvalidPath   = errors.New("invalid path characters")
	ErrPathTooLong   = errors.New("path exceeds maximum length")
	validPathSegment = regexp.MustCompile(`^[a-z0-9_-]+$`)
	validFileSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// NormalizePath validates and normalizes a configured URL prefix or identifier.
func NormalizePath(input string) (string, error) {
	if len(input) > 2048 {
		return "", ErrPathTooLong
	}
	if strings.Contains(input, "..") {
		return "", ErrPathTraversal
	}
	for _, segment := range strings.Split(strings.Trim(input, "/"), "/") {
		if segment == "" {
			continue
		}
		if len(segment) > 64 {
			return "", ErrPathTooLong
		}
		if segment == "." || segment == ".." {
			return "", ErrPathTraversal
		}
		if !validPathSegment.MatchString(segment) {
			return "", ErrInvalidPath
		}
	}
	cleaned := strings.Trim(path.Clean(input), "/")
	if cleaned == "." {
		return "", nil
	}
	return cleaned, nil
}

// SafeResourcePath validates a relative path used to identify files or resources.
func SafeResourcePath(input string) (string, error) {
	if len(input) > 2048 || strings.Contains(input, "\\") {
		return "", ErrPathTraversal
	}
	segments := strings.Split(strings.Trim(input, "/"), "/")
	kept := make([]string, 0, len(segments))
	for _, segment := range segments {
		if segment == "" {
			continue
		}
		if len(segment) > 255 {
			return "", ErrPathTooLong
		}
		if !validFileSegment.MatchString(segment) {
			return "", ErrInvalidPath
		}
		kept = append(kept, segment)
	}
	if len(kept) == 0 {
		return "", ErrInvalidPath
	}
	return strings.Join(kept, "/"), nil
}

// SafeDirPath validates a filesystem directory override without making it relative.
func SafeDirPath(input string) (string, error) {
	if input == "" {
		return "", errors.New("empty path")
	}
	for _, character := range input {
		if unicode.IsControl(character) {
			return "", ErrInvalidPath
		}
	}
	for _, segment := range strings.Split(filepath.ToSlash(input), "/") {
		if segment == ".." {
			return "", ErrPathTraversal
		}
	}
	return filepath.Clean(input), nil
}

// SafeFilePath joins a resource path to a base directory and verifies containment.
func SafeFilePath(baseDir, userPath string) (string, error) {
	safe, err := SafeResourcePath(userPath)
	if err != nil {
		return "", err
	}
	absoluteBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	absolutePath, err := filepath.Abs(filepath.Join(absoluteBase, filepath.FromSlash(safe)))
	if err != nil {
		return "", err
	}
	relativePath, err := filepath.Rel(absoluteBase, absolutePath)
	if err != nil {
		return "", err
	}
	if relativePath == ".." || strings.HasPrefix(relativePath, ".."+string(filepath.Separator)) || filepath.IsAbs(relativePath) {
		return "", ErrPathTraversal
	}
	return absolutePath, nil
}
