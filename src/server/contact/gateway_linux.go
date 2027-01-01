//go:build linux

package contact

import (
	"bufio"
	"encoding/binary"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

func defaultGatewayIP() string {
	file, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	if !scanner.Scan() {
		return ""
	}
	bestMetric := uint64(^uint64(0))
	best := ""
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 8 || fields[1] != "00000000" {
			continue
		}
		flags, flagsErr := strconv.ParseUint(fields[3], 16, 64)
		gateway, gatewayErr := strconv.ParseUint(fields[2], 16, 32)
		metric, metricErr := strconv.ParseUint(fields[6], 10, 64)
		if flagsErr != nil || gatewayErr != nil || metricErr != nil || flags&0x2 == 0 {
			continue
		}
		if metric >= bestMetric {
			continue
		}
		var bytes [4]byte
		binary.LittleEndian.PutUint32(bytes[:], uint32(gateway))
		address := netip.AddrFrom4(bytes)
		if address.IsValid() && !address.IsUnspecified() {
			bestMetric, best = metric, address.String()
		}
	}
	return best
}
