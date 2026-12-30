//go:build windows

package app

import "context"

func startRelayPTY(ctx context.Context, binary string, rows, cols int) (relayPTYProcess, error) {
	return StartPTYProcess(ctx, binary, rows, cols)
}
