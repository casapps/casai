package server

import (
	"bytes"
	"testing"
)

func TestWriteOperatorTokenDisclosureRequiresInteractiveOutput(t *testing.T) {
	const token = "adm_test-token-not-real"
	var output bytes.Buffer
	if err := writeOperatorTokenDisclosure(&output, token, false); err != nil {
		t.Fatal(err)
	}
	if output.Len() != 0 {
		t.Fatalf("non-interactive token disclosure wrote %q", output.String())
	}
	if err := writeOperatorTokenDisclosure(&output, token, true); err != nil {
		t.Fatal(err)
	}
	if want := "Generated operator token (shown once): " + token + "\n"; output.String() != want {
		t.Fatalf("interactive token disclosure = %q, want %q", output.String(), want)
	}
}
