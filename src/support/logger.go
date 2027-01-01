package support

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
)

// Logger is the process-wide structured logger, set once at startup by the
// active UI adapter (see src/ui/cli.NewRootCommand's PersistentPreRunE) from
// the resolved --debug flag.
var Logger *slog.Logger

// ConsoleMu serializes console records with one-shot console output such as
// the startup banner.
var ConsoleMu sync.Mutex

// OutputFormat is the resolved format used by structured CLI result writers.
var OutputFormat = "table"

// ColorEnabled reports whether colored/emoji output is enabled for this
// run, set once at startup from the resolved --color flag (see
// ResolveColor). Defaults to false until an adapter resolves it.
var ColorEnabled bool

// NewLogger returns a structured logger. Text output on a TTY, JSON output
// otherwise (piped/redirected/automation contexts), per AI.md PART 3's
// CLI/automation output rules.
func NewLogger(debug bool) *slog.Logger {
	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}

	opts := &slog.HandlerOptions{Level: level}

	return slog.New(newConsoleHandler(opts))
}

// NewServerLogger writes each record to stderr and the configured server log.
func NewServerLogger(debug bool, file io.Writer, fileFormat string) *slog.Logger {
	return NewServerLoggerWithErrors(debug, file, fileFormat, nil, "")
}

func NewServerLoggerWithErrors(debug bool, file io.Writer, fileFormat string, errorFile io.Writer, errorFormat string) *slog.Logger {
	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}
	return NewServerLoggerWithLevel(level, file, fileFormat, errorFile, errorFormat, nil)
}

func NewServerLoggerWithLevel(level slog.Level, file io.Writer, fileFormat string, errorFile io.Writer, errorFormat string, debugFile io.Writer) *slog.Logger {
	levelVar := &slog.LevelVar{}
	levelVar.Set(level)
	return NewServerLoggerWithLevelVar(levelVar, file, fileFormat, errorFile, errorFormat, debugFile)
}

func NewServerLoggerWithLevelVar(level *slog.LevelVar, file io.Writer, fileFormat string, errorFile io.Writer, errorFormat string, debugFile io.Writer) *slog.Logger {
	options := &slog.HandlerOptions{Level: level}
	handlers := []slog.Handler{newConsoleHandler(options)}
	if file != nil {
		if fileFormat == "json" {
			handlers = append(handlers, slog.NewJSONHandler(file, options))
		} else {
			handlers = append(handlers, slog.NewTextHandler(file, options))
		}
	}
	if errorFile != nil {
		switch errorFormat {
		case "json":
			handlers = append(handlers, slog.NewJSONHandler(errorFile, &slog.HandlerOptions{Level: slog.LevelError}))
		case "text":
			handlers = append(handlers, slog.NewTextHandler(errorFile, &slog.HandlerOptions{Level: slog.LevelError}))
		default:
			handlers = append(handlers, &nginxErrorHandler{writer: errorFile, mu: &sync.Mutex{}})
		}
	}
	if debugFile != nil {
		handler := slog.NewTextHandler(debugFile, &slog.HandlerOptions{Level: slog.LevelDebug})
		handlers = append(handlers, exactLevelHandler{inner: handler, level: slog.LevelDebug})
	}
	return slog.New(&multiHandler{handlers: handlers})
}

type exactLevelHandler struct {
	inner slog.Handler
	level slog.Level
}

func (handler exactLevelHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level == handler.level && handler.inner.Enabled(ctx, level)
}

func (handler exactLevelHandler) Handle(ctx context.Context, record slog.Record) error {
	if record.Level != handler.level {
		return nil
	}
	return handler.inner.Handle(ctx, record)
}

func (handler exactLevelHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return exactLevelHandler{inner: handler.inner.WithAttrs(attrs), level: handler.level}
}

func (handler exactLevelHandler) WithGroup(name string) slog.Handler {
	return exactLevelHandler{inner: handler.inner.WithGroup(name), level: handler.level}
}

func newConsoleHandler(options *slog.HandlerOptions) slog.Handler {
	if info, err := os.Stderr.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
		return &lockedConsoleHandler{inner: slog.NewTextHandler(os.Stderr, options)}
	}
	return &lockedConsoleHandler{inner: slog.NewJSONHandler(os.Stderr, options)}
}

type lockedConsoleHandler struct{ inner slog.Handler }

func (handler *lockedConsoleHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return handler.inner.Enabled(ctx, level)
}

func (handler *lockedConsoleHandler) Handle(ctx context.Context, record slog.Record) error {
	ConsoleMu.Lock()
	defer ConsoleMu.Unlock()
	return handler.inner.Handle(ctx, record)
}

func (handler *lockedConsoleHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &lockedConsoleHandler{inner: handler.inner.WithAttrs(attrs)}
}

func (handler *lockedConsoleHandler) WithGroup(name string) slog.Handler {
	return &lockedConsoleHandler{inner: handler.inner.WithGroup(name)}
}

type multiHandler struct{ handlers []slog.Handler }

type nginxErrorHandler struct {
	writer io.Writer
	attrs  []slog.Attr
	mu     *sync.Mutex
}

func (handler *nginxErrorHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelError
}

func (handler *nginxErrorHandler) Handle(_ context.Context, record slog.Record) error {
	fields := make(map[string]string)
	add := func(attribute slog.Attr) {
		fields[attribute.Key] = fmt.Sprint(attribute.Value.Any())
	}
	for _, attribute := range handler.attrs {
		add(attribute)
	}
	record.Attrs(func(attribute slog.Attr) bool { add(attribute); return true })
	message := record.Message
	if detail := fields["error"]; detail != "" {
		message += ": " + detail
		delete(fields, "error")
	}
	for key, value := range fields {
		if key != "client" && key != "server" && key != "request" && key != "host" && key != "request_id" {
			message += " " + key + "=" + value
		}
	}
	line := fmt.Sprintf("%s [error] %d#0: %s", record.Time.Local().Format("2006/01/02 15:04:05"), os.Getpid(), logText(message))
	for _, key := range []string{"client", "server", "request", "host", "request_id"} {
		if value := fields[key]; value != "" {
			line += ", " + key + ": \"" + logText(value) + "\""
		}
	}
	handler.mu.Lock()
	defer handler.mu.Unlock()
	_, err := fmt.Fprintln(handler.writer, line)
	return err
}

func (handler *nginxErrorHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cloned := *handler
	cloned.attrs = append(append([]slog.Attr(nil), handler.attrs...), attrs...)
	return &cloned
}

func (handler *nginxErrorHandler) WithGroup(string) slog.Handler { return handler }

func logText(value string) string {
	return strings.Map(func(character rune) rune {
		if character < 0x20 || character == 0x7f {
			return ' '
		}
		return character
	}, value)
}

func (handler *multiHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for _, child := range handler.handlers {
		if child.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

func (handler *multiHandler) Handle(ctx context.Context, record slog.Record) error {
	var combined error
	for _, child := range handler.handlers {
		if child.Enabled(ctx, record.Level) {
			combined = errors.Join(combined, child.Handle(ctx, record))
		}
	}
	return combined
}

func (handler *multiHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	children := make([]slog.Handler, len(handler.handlers))
	for index, child := range handler.handlers {
		children[index] = child.WithAttrs(attrs)
	}
	return &multiHandler{handlers: children}
}

func (handler *multiHandler) WithGroup(name string) slog.Handler {
	children := make([]slog.Handler, len(handler.handlers))
	for index, child := range handler.handlers {
		children[index] = child.WithGroup(name)
	}
	return &multiHandler{handlers: children}
}

// NewForwardingLogger preserves local structured logging and forwards a JSON
// copy of each record to an asynchronous remote sink.
func NewForwardingLogger(logger *slog.Logger, forward func(time.Time, string, string, bool), configuredSecrets ...[]string) *slog.Logger {
	if logger == nil || forward == nil && len(configuredSecrets) == 0 {
		return logger
	}
	var secrets []string
	if len(configuredSecrets) > 0 {
		secrets = append(secrets, configuredSecrets[0]...)
	}
	return slog.New(&forwardingHandler{inner: logger.Handler(), forward: forward, secrets: secrets})
}

type forwardingHandler struct {
	inner   slog.Handler
	forward func(time.Time, string, string, bool)
	attrs   []slog.Attr
	group   string
	secrets []string
}

func (handler *forwardingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return handler.inner.Enabled(ctx, level)
}

func (handler *forwardingHandler) Handle(ctx context.Context, record slog.Record) error {
	record = redactRecord(record, handler.secrets)
	if err := handler.inner.Handle(ctx, record); err != nil {
		return err
	}
	if handler.forward == nil {
		return nil
	}
	var buffer bytes.Buffer
	jsonHandler := slog.NewJSONHandler(&buffer, nil).WithAttrs(handler.attrs)
	if handler.group != "" {
		jsonHandler = jsonHandler.WithGroup(handler.group)
	}
	if err := jsonHandler.Handle(ctx, record); err == nil {
		var fields map[string]any
		if json.Unmarshal(buffer.Bytes(), &fields) == nil {
			line := record.Message
			if encoded, marshalErr := json.Marshal(fields); marshalErr == nil {
				line = string(encoded)
			}
			handler.forward(record.Time, line, record.Level.String(), record.Level < slog.LevelInfo)
		}
	}
	return nil
}

func (handler *forwardingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cloned := *handler
	redacted := redactAttrs(attrs, handler.secrets)
	cloned.inner = handler.inner.WithAttrs(redacted)
	cloned.attrs = append(append([]slog.Attr(nil), handler.attrs...), redacted...)
	return &cloned
}

func redactRecord(record slog.Record, secrets []string) slog.Record {
	if len(secrets) == 0 {
		return record
	}
	redacted := slog.NewRecord(record.Time, record.Level, redactText(record.Message, secrets), record.PC)
	record.Attrs(func(attribute slog.Attr) bool {
		redacted.AddAttrs(redactAttrs([]slog.Attr{attribute}, secrets)...)
		return true
	})
	return redacted
}

func redactAttrs(attrs []slog.Attr, secrets []string) []slog.Attr {
	result := make([]slog.Attr, len(attrs))
	for index, attribute := range attrs {
		if attribute.Value.Kind() == slog.KindString {
			attribute.Value = slog.StringValue(redactText(attribute.Value.String(), secrets))
		} else if attribute.Value.Kind() == slog.KindAny {
			if attribute.Value.Any() != nil {
				attribute.Value = slog.StringValue(redactText(fmt.Sprint(attribute.Value.Any()), secrets))
			}
		} else if attribute.Value.Kind() == slog.KindGroup {
			attribute.Value = slog.GroupValue(redactAttrs(attribute.Value.Group(), secrets)...)
		}
		result[index] = attribute
	}
	return result
}

func redactText(value string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" {
			value = strings.ReplaceAll(value, secret, "xxxxx")
		}
	}
	return value
}

func (handler *forwardingHandler) WithGroup(name string) slog.Handler {
	cloned := *handler
	cloned.inner = handler.inner.WithGroup(name)
	if cloned.group == "" {
		cloned.group = name
	} else {
		cloned.group += "." + name
	}
	return &cloned
}
