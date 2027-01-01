//go:build releasecheck

package staticlink

import (
	"os"
	"testing"
)

func TestReleaseArtifact(t *testing.T) {
	goos := os.Getenv("CASAI_RELEASE_GOOS")
	goarch := os.Getenv("CASAI_RELEASE_GOARCH")
	path := os.Getenv("CASAI_RELEASE_BINARY")
	if goos == "" && goarch == "" && path == "" {
		t.Skip("release artifact target is not configured")
	}
	if goos == "" || goarch == "" || path == "" {
		t.Fatal("CASAI_RELEASE_GOOS, CASAI_RELEASE_GOARCH, and CASAI_RELEASE_BINARY must all be set")
	}
	imports, err := Verify(goos, goarch, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("static linkage verified: %s/%s; allowed imports: %v", goos, goarch, imports)
	wrongArch := "amd64"
	if goarch == "amd64" {
		wrongArch = "arm64"
	}
	if _, err := Verify(goos, wrongArch, path); err == nil {
		t.Fatalf("Verify(%q, %q, %q) accepted a binary for the wrong architecture", goos, wrongArch, path)
	}
}

func TestVerifyRejectsMissingTarget(t *testing.T) {
	if _, err := Verify("", "", ""); err == nil {
		t.Fatal("Verify accepted an empty target")
	}
}

func TestVerifyRejectsUnsupportedOperatingSystem(t *testing.T) {
	if _, err := Verify("plan9", "amd64", "unused"); err == nil {
		t.Fatal("Verify accepted an unsupported operating system")
	}
}

func TestVerifyRejectsMalformedBinary(t *testing.T) {
	path := t.TempDir() + "/not-a-binary"
	if err := os.WriteFile(path, []byte("not a binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify("linux", "amd64", path); err == nil {
		t.Fatal("Verify accepted a malformed binary")
	}
}

func TestAllowedDependency(t *testing.T) {
	tests := []struct {
		goos       string
		dependency string
		want       bool
	}{
		{goos: "linux", dependency: "linux-vdso.so.1", want: true},
		{goos: "linux", dependency: "libc.so.6"},
		{goos: "freebsd", dependency: "libc.so.7"},
		{goos: "darwin", dependency: "/System/Library/Frameworks/Security.framework/Versions/A/Security", want: true},
		{goos: "darwin", dependency: "/usr/lib/libSystem.B.dylib", want: true},
		{goos: "darwin", dependency: "@rpath/libexample.dylib"},
		{goos: "windows", dependency: "KERNEL32.DLL", want: true},
		{goos: "windows", dependency: "libexample.dll"},
		{goos: "unknown", dependency: "kernel32.dll"},
	}
	for _, test := range tests {
		t.Run(test.goos+"/"+test.dependency, func(t *testing.T) {
			if got := allowedDependency(test.goos, test.dependency); got != test.want {
				t.Fatalf("allowedDependency(%q, %q) = %t, want %t", test.goos, test.dependency, got, test.want)
			}
		})
	}
}
