//go:build windows

package server

import (
	"fmt"
	"os"
)

func daemonizeServer(_ []string) (bool, error) {
	_, _ = fmt.Fprintln(os.Stderr, "Warning: --daemon is not supported on Windows")
	_, _ = fmt.Fprintln(os.Stderr, "Use --service --install for Windows Service (it also enables and starts it)")
	return false, nil
}
