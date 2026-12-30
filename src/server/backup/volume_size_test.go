package backup

import "testing"

func TestParseMaxTotalSizeResolvesPercentAndUnits(t *testing.T) {
	for _, test := range []struct {
		value  string
		volume int64
		want   int64
	}{
		{value: "10%", volume: 1000, want: 100},
		{value: "2G", volume: 1 << 40, want: 2 << 30},
		{value: "0", volume: 1000, want: 0},
	} {
		got, err := ParseMaxTotalSize(test.value, test.volume)
		if err != nil || got != test.want {
			t.Errorf("ParseMaxTotalSize(%q, %d) = %d, %v; want %d", test.value, test.volume, got, err, test.want)
		}
	}
}

func TestParseMaxTotalSizeRequiresVolumeForPercent(t *testing.T) {
	if _, err := ParseMaxTotalSize("10%", 0); err == nil {
		t.Fatal("percentage limit accepted without a volume size")
	}
}

func TestBackupDiskCapacityThresholds(t *testing.T) {
	if err := checkDiskCapacity(1000, 199, 100, 90); err == nil {
		t.Fatal("capacity below twice the latest backup size was accepted")
	}
	if err := checkDiskCapacity(1000, 99, 1, 90); err == nil {
		t.Fatal("volume usage above disk threshold was accepted")
	}
	if err := checkDiskCapacity(1000, 200, 100, 90); err != nil {
		t.Fatalf("capacity exactly at disk threshold was rejected: %v", err)
	}
}

func TestVolumeStatsReportsCapacity(t *testing.T) {
	total, free, err := VolumeStats(t.TempDir())
	if err != nil || total <= 0 || free < 0 || free > total {
		t.Fatalf("VolumeStats() = total %d free %d error %v", total, free, err)
	}
}
