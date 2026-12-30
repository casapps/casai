package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"unicode/utf8"
)

const (
	maxToolRounds           = 8
	maxToolCallsPerResponse = 4
)

type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type AgentResponse struct {
	Content   string
	ToolCalls []ToolCall
}

func workspaceToolDefinitions() []ToolDefinition {
	return []ToolDefinition{
		{
			Name:        "workspace_list_files",
			Description: "List regular files in the selected project workspace. The .git directory is excluded.",
			Parameters:  objectSchema(nil),
		},
		{
			Name:        "workspace_read_file",
			Description: "Read a UTF-8 text file inside the selected project workspace.",
			Parameters: objectSchema(map[string]any{
				"path": map[string]any{"type": "string", "description": "Workspace-relative file path"},
			}),
		},
		{
			Name:        "workspace_propose_file_change",
			Description: "Propose a replacement for one UTF-8 text file. The user must approve it, and it is applied only after the provider returns a successful final response.",
			Parameters: objectSchema(map[string]any{
				"path":    map[string]any{"type": "string", "description": "Workspace-relative file path"},
				"content": map[string]any{"type": "string", "description": "Complete replacement file content"},
			}),
		},
	}
}

func objectSchema(properties map[string]any) map[string]any {
	if properties == nil {
		properties = map[string]any{}
	}
	return map[string]any{"type": "object", "properties": properties, "required": requiredPropertyNames(properties), "additionalProperties": false}
}

func requiredPropertyNames(properties map[string]any) []string {
	required := make([]string, 0, len(properties))
	for key := range properties {
		required = append(required, key)
	}
	sort.Strings(required)
	return required
}

func (s *Session) runWorkspaceTool(call ToolCall) (string, *FileChange) {
	if call.ID == "" {
		return "tool call is missing its provider identifier", nil
	}
	var result any
	switch call.Name {
	case "workspace_list_files":
		if err := decodeToolArguments(call.Arguments, &struct{}{}); err != nil {
			return "invalid arguments for workspace_list_files", nil
		}
		files, err := s.workspace.ListFiles()
		if err != nil {
			return "workspace file listing failed", nil
		}
		result = map[string]any{"files": files}
	case "workspace_read_file":
		var arguments struct {
			Path string `json:"path"`
		}
		if err := decodeToolArguments(call.Arguments, &arguments); err != nil || arguments.Path == "" {
			return "invalid arguments for workspace_read_file", nil
		}
		content, err := s.workspace.ReadFile(arguments.Path)
		if err != nil {
			return "workspace file could not be read", nil
		}
		if !utf8.Valid(content) {
			return "workspace file is not UTF-8 text", nil
		}
		result = map[string]any{"path": arguments.Path, "content": string(content)}
	case "workspace_propose_file_change":
		var arguments struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := decodeToolArguments(call.Arguments, &arguments); err != nil || arguments.Path == "" {
			return "invalid arguments for workspace_propose_file_change", nil
		}
		if !utf8.ValidString(arguments.Content) {
			return "proposed file content is not UTF-8 text", nil
		}
		change, err := s.workspace.ProposeFileChange(arguments.Path, []byte(arguments.Content))
		if err != nil {
			return "workspace change could not be prepared", nil
		}
		before, err := s.workspace.ReadFile(change.Path)
		if err != nil {
			return "workspace change could not be reviewed", nil
		}
		if s.approve == nil || !s.approve(change, before) {
			return "the user declined or could not approve this file change", nil
		}
		return "the user approved this proposal; it will be applied only if the provider completes this turn successfully", &change
	default:
		return "workspace tool is not available", nil
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return "workspace tool result could not be encoded", nil
	}
	return string(encoded), nil
}

func decodeToolArguments(raw json.RawMessage, target any) error {
	if len(raw) == 0 {
		return errors.New("tool arguments are missing")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("tool arguments contain trailing values")
	}
	return nil
}
