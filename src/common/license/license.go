package license

import (
	"embed"
	"fmt"
	"io"
)

//go:embed LICENSE.md
var files embed.FS

func Read() ([]byte, error) {
	content, err := files.ReadFile("LICENSE.md")
	if err != nil {
		return nil, fmt.Errorf("read embedded license: %w", err)
	}
	return content, nil
}

func WriteTo(writer io.Writer) error {
	content, err := Read()
	if err != nil {
		return err
	}
	written, err := writer.Write(content)
	if err != nil {
		return fmt.Errorf("write license: %w", err)
	}
	if written != len(content) {
		return io.ErrShortWrite
	}
	return nil
}
