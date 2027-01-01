//go:build darwin || freebsd || openbsd || netbsd || dragonfly

package contact

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

func defaultGatewayIP() string {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "route", "-n", "get", "default").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "gateway:" {
			return fields[1]
		}
	}
	return ""
}
