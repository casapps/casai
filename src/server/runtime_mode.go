package server

import (
	"fmt"
	"os"
	"strings"

	"github.com/casapps/casai/src/config"
	"gopkg.in/yaml.v3"
)

// ConfigRuntimeMode returns the top-level mode selected by server.yml and
// ordered server.d drop-ins. An empty mode leaves automatic detection active.
func ConfigRuntimeMode(configDir string) (string, error) {
	if configDir == "" {
		configDir = os.Getenv("CONFIG_DIR")
	}
	if configDir == "" {
		directories, err := config.DefaultDirectories("casapps", "casai")
		if err != nil {
			return "", err
		}
		configDir = directories.Config
	}
	safePath, err := config.SafeDirPath(configDir)
	if err != nil {
		return "", err
	}
	files, err := serverConfigFiles(safePath)
	if err != nil {
		return "", err
	}
	mode := ""
	for _, file := range files {
		if err := config.EnforceConfigPermissions(file, false, startupPermissionWarning); err != nil {
			return "", err
		}
		contents, err := os.ReadFile(file)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		var document yaml.Node
		if err := yaml.Unmarshal(contents, &document); err != nil {
			fmt.Fprintf(os.Stderr, "warning: ignoring malformed runtime mode configuration %q: %v\n", file, err)
			continue
		}
		if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
			fmt.Fprintf(os.Stderr, "warning: ignoring malformed runtime mode configuration %q\n", file)
			continue
		}
		modeLine, modeCount := runtimeModeLine(document.Content[0])
		if modeCount > 1 {
			fmt.Fprintf(os.Stderr, "warning: ignoring duplicate runtime mode key in %q:%d\n", file, modeLine)
			continue
		}
		var layer struct {
			Mode any `yaml:"mode"`
		}
		if err := document.Decode(&layer); err != nil {
			fmt.Fprintf(os.Stderr, "warning: ignoring malformed runtime mode configuration %q: %v\n", file, err)
			continue
		}
		if layer.Mode == nil {
			continue
		}
		value, ok := layer.Mode.(string)
		if !ok {
			fmt.Fprintf(os.Stderr, "warning: ignoring invalid runtime mode in %q:%d for key mode\n", file, modeLine)
			continue
		}
		value = strings.ToLower(strings.TrimSpace(value))
		switch value {
		case "server", "gui", "tui", "cli":
			mode = value
		default:
			fmt.Fprintf(os.Stderr, "warning: ignoring invalid runtime mode in %q:%d for key mode\n", file, modeLine)
		}
	}
	return mode, nil
}

func runtimeModeLine(node *yaml.Node) (int, int) {
	line := 0
	count := 0
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value == "mode" {
			line = node.Content[index].Line
			count++
		}
	}
	return line, count
}
