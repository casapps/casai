package config

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestNormalizePath(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr error
	}{
		{name: "collapse slashes", input: "/my//admin/", want: "my/admin"},
		{name: "root", input: "///", want: ""},
		{name: "traversal", input: "/server/../secret", wantErr: ErrPathTraversal},
		{name: "uppercase", input: "/Admin", wantErr: ErrInvalidPath},
		{name: "invalid character", input: "/admin/<script>", wantErr: ErrInvalidPath},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := NormalizePath(test.input)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("NormalizePath(%q) error = %v, want %v", test.input, err, test.wantErr)
			}
			if got != test.want {
				t.Fatalf("NormalizePath(%q) = %q, want %q", test.input, got, test.want)
			}
		})
	}
}

func TestSafeResourcePath(t *testing.T) {
	if got, err := SafeResourcePath("/static/css/main.css"); err != nil || got != "static/css/main.css" {
		t.Fatalf("SafeResourcePath returned %q, %v", got, err)
	}
	for _, input := range []string{"../secret", ".hidden", "a\\b", ""} {
		if _, err := SafeResourcePath(input); err == nil {
			t.Errorf("SafeResourcePath(%q) accepted an invalid path", input)
		}
	}
}

func TestSafeDirPath(t *testing.T) {
	got, err := SafeDirPath("/var/lib/casai")
	if err != nil || got != filepath.Clean("/var/lib/casai") {
		t.Fatalf("SafeDirPath returned %q, %v", got, err)
	}
	for _, input := range []string{"", "/var/../etc", "bad\npath"} {
		if _, err := SafeDirPath(input); err == nil {
			t.Errorf("SafeDirPath(%q) accepted an invalid path", input)
		}
	}
}

func TestSafeFilePath(t *testing.T) {
	base := t.TempDir()
	got, err := SafeFilePath(base, "assets/site.css")
	if err != nil || got != filepath.Join(base, "assets", "site.css") {
		t.Fatalf("SafeFilePath returned %q, %v", got, err)
	}
	if _, err := SafeFilePath(base, "../secret"); err == nil {
		t.Fatal("SafeFilePath accepted traversal")
	}
	if _, err := SafeFilePath(string(filepath.Separator), "etc/passwd"); err != nil {
		t.Fatalf("SafeFilePath rejected a path below the filesystem root: %v", err)
	}
}
