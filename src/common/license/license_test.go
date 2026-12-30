package license

import (
	"bytes"
	"os"
	"testing"
)

func TestEmbeddedLicenseMatchesRepositoryLicense(t *testing.T) {
	want, err := os.ReadFile("../../../LICENSE.md")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Read()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("embedded LICENSE.md differs from repository LICENSE.md")
	}
}

func TestWriteToWritesCompleteLicense(t *testing.T) {
	var output bytes.Buffer
	if err := WriteTo(&output); err != nil {
		t.Fatal(err)
	}
	if output.Len() == 0 || !bytes.Contains(output.Bytes(), []byte("# 1. Source Code")) || !bytes.Contains(output.Bytes(), []byte("# 2. Built Binaries")) {
		t.Fatal("license output is incomplete")
	}
}
