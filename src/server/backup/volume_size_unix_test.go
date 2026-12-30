//go:build unix

package backup

import "testing"

func TestStatfsCountConvertsSignedAndUnsignedFields(t *testing.T) {
	for _, test := range []struct {
		name  string
		value any
		want  uint64
		valid bool
	}{
		{name: "signed", value: int64(12), want: 12, valid: true},
		{name: "unsigned", value: uint64(24), want: 24, valid: true},
		{name: "negative", value: int64(-1)},
		{name: "unsupported", value: "12"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, valid := statfsCount(test.value)
			if got != test.want || valid != test.valid {
				t.Fatalf("statfsCount(%v) = %d, %t; want %d, %t", test.value, got, valid, test.want, test.valid)
			}
		})
	}
}
