package main

import (
	"testing"
	"time"

	"github.com/casapps/casai/src/support"
)

func TestDeriveBuildDate(t *testing.T) {
	oldEpoch, oldDate := BuildEpoch, BuildDate
	oldSupportEpoch, oldSupportDate := support.BuildEpoch, support.BuildDate
	t.Cleanup(func() {
		BuildEpoch, BuildDate = oldEpoch, oldDate
		support.BuildEpoch, support.BuildDate = oldSupportEpoch, oldSupportDate
	})

	for _, test := range []struct {
		name  string
		epoch string
		want  string
	}{
		{name: "valid epoch", epoch: "1765112713", want: time.Unix(1765112713, 0).UTC().Format(time.RFC3339)},
		{name: "unset epoch", epoch: "0", want: "N/A"},
		{name: "invalid epoch", epoch: "invalid", want: "N/A"},
	} {
		t.Run(test.name, func(t *testing.T) {
			BuildEpoch = test.epoch
			BuildDate = "N/A"
			support.BuildDate = "N/A"
			deriveBuildDate()
			if BuildDate != test.want {
				t.Fatalf("BuildDate = %q, want %q", BuildDate, test.want)
			}
		})
	}
}
