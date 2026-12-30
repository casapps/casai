package server

import (
	"fmt"
	"io"
)

func writeOperatorTokenDisclosure(output io.Writer, token string, interactive bool) error {
	if output == nil || token == "" || !interactive {
		return nil
	}
	_, err := fmt.Fprintf(output, "Generated operator token (shown once): %s\n", token)
	return err
}
