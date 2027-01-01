package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/casapps/casai/src/app"
	"github.com/casapps/casai/src/common/i18n"
	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/server"
	"github.com/casapps/casai/src/server/instances"
	_ "github.com/casapps/casai/src/ui/cli"
	_ "github.com/casapps/casai/src/ui/gui"
	_ "github.com/casapps/casai/src/ui/tui"
	"github.com/spf13/pflag"
)

func main() {
	if hasSystemWebChildFlag(os.Args[1:]) {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := runSystemWebChild(ctx, os.Args[1:]); err != nil {
			os.Exit(reportMainError(os.Stderr, os.Args[0], err, 1))
		}
		return
	}
	if hasSystemRelayChildFlag(os.Args[1:]) {
		if err := runSystemRelayChild(context.Background(), os.Args[1:]); err != nil {
			os.Exit(reportMainError(os.Stderr, os.Args[0], err, 1))
		}
		return
	}
	if serverVersionRequested(os.Args[1:]) {
		_, _ = fmt.Fprint(os.Stdout, serverVersionText(filepath.Base(os.Args[0]), Version, CommitID, BuildDate))
		return
	}
	cfg, err := config.Load(os.Args[1:])
	if err != nil {
		os.Exit(reportMainError(os.Stderr, os.Args[0], err, 78))
	}
	cfg.Version = Version
	cfg.CommitID = CommitID
	cfg.BuildEpoch = BuildEpoch
	cfg.OfficialSite = OfficialSite
	if err := app.Run(context.Background(), cfg); err != nil {
		code := app.ExitCode(err)
		os.Exit(reportMainError(os.Stderr, os.Args[0], err, code))
	}
}

func reportMainError(stderr io.Writer, binaryName string, err error, code int) int {
	if code == 0 {
		code = 1
	}
	if code == 2 {
		_, _ = fmt.Fprintf(stderr, "Error: %v\nUsage: %s --help\n", err, filepath.Base(binaryName))
		return code
	}
	_, _ = fmt.Fprintf(stderr, "%s: %v\n", filepath.Base(binaryName), err)
	return code
}

func serverVersionRequested(args []string) bool {
	flags := pflag.NewFlagSet("casai", pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.ParseErrorsAllowlist.UnknownFlags = true
	flags.SetInterspersed(true)
	version := flags.BoolP("version", "v", false, "Show version and exit")
	if err := flags.Parse(args); err != nil {
		return false
	}
	return *version
}

func serverVersionText(binaryName, version, commitID, buildDate string) string {
	binaryName = filepath.Base(binaryName)
	if binaryName == "" || binaryName == "." {
		binaryName = "casai"
	}
	output := fmt.Sprintf("%s %s (%s)\n", binaryName, version, commitID)
	if buildDate != "" && buildDate != "N/A" {
		output += fmt.Sprintf("Built: %s\n", buildDate)
	}
	return output
}

func hasSystemWebChildFlag(args []string) bool {
	for _, arg := range args {
		if arg == instances.SystemWebChildMode {
			return true
		}
	}
	return false
}

func runSystemWebChild(ctx context.Context, args []string) (runErr error) {
	filtered, tokenCreated, remoteResetRequired := filterSystemWebChildArguments(args)
	if len(filtered) < 2 || filtered[0] != "--server" || filtered[1] != "system" {
		return fmt.Errorf("invalid internal system web-child invocation")
	}
	connection, err := instances.OpenInheritedPrivateWebChildChannel()
	if err != nil {
		return err
	}
	client, err := instances.NewSystemWebChildRPCClient(connection)
	if err != nil {
		_ = connection.Close()
		return err
	}
	defer func() {
		if closeErr := client.Close(); closeErr != nil {
			runErr = errors.Join(runErr, closeErr)
		}
	}()
	listeners, err := instances.OpenInheritedSystemWebListeners()
	if err != nil {
		return err
	}
	return server.RunSystemWebChildContext(ctx, filtered, client, listeners, tokenCreated, remoteResetRequired)
}

func filterSystemWebChildArguments(args []string) ([]string, bool, bool) {
	filtered := make([]string, 0, len(args))
	tokenCreated := false
	remoteResetRequired := false
	for _, arg := range args {
		switch arg {
		case instances.SystemWebChildMode:
		case instances.SystemWebChildTokenCreated:
			tokenCreated = true
		case instances.SystemWebChildRemoteResetRequired:
			remoteResetRequired = true
		default:
			filtered = append(filtered, arg)
		}
	}
	return filtered, tokenCreated, remoteResetRequired
}

func hasSystemRelayChildFlag(args []string) bool {
	for _, arg := range args {
		if arg == instances.SystemRelayChildMode {
			return true
		}
	}
	return false
}

type systemRelayChildRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      string          `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type systemRelayChildResponse struct {
	JSONRPC string `json:"jsonrpc"`
	ID      string `json:"id"`
	Result  any    `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type systemRelayChild struct {
	instances    *app.LocalInstances
	relay        *app.ProcessRelay
	cliPaths     config.CLIPaths
	attachments  map[string]*systemRelayAttachment
	writeMu      sync.Mutex
	attachmentMu sync.Mutex
}

type systemRelayAttachment struct {
	connection     io.ReadWriteCloser
	reader         *bufio.Reader
	name, streamID string
	sequence       uint64
}

func runSystemRelayChild(ctx context.Context, args []string) error {
	filtered := make([]string, 0, len(args)-1)
	for _, arg := range args {
		if arg != instances.SystemRelayChildMode {
			filtered = append(filtered, arg)
		}
	}
	if len(filtered) != 2 || filtered[0] != "--server" || filtered[1] != "user" {
		return fmt.Errorf("invalid internal relay invocation")
	}
	cfg, err := config.Load(filtered)
	if err != nil {
		return err
	}
	local := app.NewLocalInstances(cfg.CLIPaths.SocketDir, nil)
	relay := app.NewProcessRelay(local, cfg.CLIPaths.SocketDir, cfg.Version)
	child := &systemRelayChild{instances: local, relay: relay, cliPaths: cfg.CLIPaths, attachments: make(map[string]*systemRelayAttachment)}
	defer func() { _ = relay.Close() }()
	reader := bufio.NewReaderSize(os.Stdin, 66<<10)
	for {
		line, err := readSystemRelayLine(reader, 66<<10)
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		var call systemRelayChildRequest
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&call) != nil || decoder.Decode(new(any)) != io.EOF || call.JSONRPC != "2.0" || call.ID == "" || len(call.Params) == 0 || call.Params[0] != '{' {
			if err := child.write(systemRelayChildResponse{JSONRPC: "2.0", ID: call.ID, Error: &struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			}{Code: -32600, Message: "Invalid request"}}); err != nil {
				return err
			}
			continue
		}
		result, callErr := child.dispatch(ctx, call.Method, call.Params)
		response := systemRelayChildResponse{JSONRPC: "2.0", ID: call.ID, Result: result}
		if callErr != nil {
			response.Result = nil
			response.Error = &struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			}{Code: -32602, Message: "Invalid request"}
		}
		if err := child.write(response); err != nil {
			return err
		}
	}
}

func (child *systemRelayChild) dispatch(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "preferences.get":
		var params struct{}
		if decodeSystemParams(raw, &params) != nil {
			return nil, io.ErrUnexpectedEOF
		}
		cli, err := config.LoadCLIConfig(child.cliPaths, nil)
		if err != nil {
			return nil, err
		}
		theme := cli.String("tui.theme")
		if theme == "system" {
			theme = "auto"
		}
		language := cli.String("defaults.lang")
		if language == "" {
			language = "auto"
		}
		return map[string]string{"theme": theme, "lang": language}, nil
	case "preferences.set":
		var params struct {
			Values map[string]string `json:"values"`
		}
		if decodeSystemParams(raw, &params) != nil || len(params.Values) == 0 || len(params.Values) > 2 {
			return nil, io.ErrUnexpectedEOF
		}
		values := make(map[string]any, len(params.Values))
		for key, value := range params.Values {
			switch key {
			case "theme":
				if value == "auto" {
					value = "system"
				}
				if value != "dark" && value != "light" && value != "system" {
					return nil, io.ErrUnexpectedEOF
				}
				values["tui.theme"] = value
			case "lang":
				value = strings.ToLower(strings.TrimSpace(value))
				if value != "auto" && !i18n.Supported(value) {
					return nil, io.ErrUnexpectedEOF
				}
				values["defaults.lang"] = value
			default:
				return nil, io.ErrUnexpectedEOF
			}
		}
		return map[string]bool{"saved": true}, config.WriteCLIConfigValues(child.cliPaths.ConfigFile, values)
	case "socket.list":
		var params struct{}
		if decodeSystemParams(raw, &params) != nil {
			return nil, io.ErrUnexpectedEOF
		}
		records, err := child.instances.List(ctx)
		return map[string]any{"sockets": records}, err
	case "instance.create":
		var params struct{}
		if decodeSystemParams(raw, &params) != nil {
			return nil, io.ErrUnexpectedEOF
		}
		record, err := child.instances.Create(ctx, nil)
		return map[string]any{"created": err == nil, "socket": record}, err
	case "instance.attach":
		var params struct {
			Name string `json:"name"`
			Rows int    `json:"rows"`
			Cols int    `json:"cols"`
		}
		if decodeSystemParams(raw, &params) != nil {
			return nil, io.ErrUnexpectedEOF
		}
		path, err := child.instancePath(params.Name)
		if err != nil {
			return nil, err
		}
		connection, err := child.instances.Dialer.DialContext(ctx, path)
		if err != nil {
			return nil, err
		}
		reader := bufio.NewReader(connection)
		result, err := child.instanceCall(ctx, connection, reader, "instance.attach", raw)
		if err != nil {
			_ = connection.Close()
			return nil, err
		}
		var attached struct {
			StreamID string `json:"stream_id"`
			Rows     int    `json:"rows"`
			Cols     int    `json:"cols"`
		}
		if decodeSystemParams(result, &attached) != nil || attached.StreamID == "" {
			_ = connection.Close()
			return nil, io.ErrUnexpectedEOF
		}
		stream := &systemRelayAttachment{connection: connection, reader: reader, name: params.Name, streamID: attached.StreamID}
		child.attachmentMu.Lock()
		child.attachments[attached.StreamID] = stream
		child.attachmentMu.Unlock()
		go child.forwardOutput(stream)
		return map[string]any{"stream_id": attached.StreamID, "rows": attached.Rows, "cols": attached.Cols}, nil
	case "instance.input", "instance.resize", "instance.detach":
		var params struct {
			Name     string `json:"name"`
			StreamID string `json:"stream_id"`
			Data     string `json:"data"`
			Rows     int    `json:"rows"`
			Cols     int    `json:"cols"`
		}
		if decodeSystemParams(raw, &params) != nil {
			return nil, io.ErrUnexpectedEOF
		}
		child.attachmentMu.Lock()
		attachment := child.attachments[params.StreamID]
		child.attachmentMu.Unlock()
		if attachment == nil || attachment.name != params.Name {
			return nil, io.ErrUnexpectedEOF
		}
		if method == "instance.input" {
			data, err := base64.StdEncoding.DecodeString(params.Data)
			if err != nil || len(data) > 48<<10 {
				return nil, io.ErrUnexpectedEOF
			}
		}
		path, err := child.instancePath(params.Name)
		if err != nil {
			return nil, err
		}
		connection, err := child.instances.Dialer.DialContext(ctx, path)
		if err != nil {
			return nil, err
		}
		result, err := child.instanceCall(ctx, connection, bufio.NewReader(connection), method, raw)
		_ = connection.Close()
		if method == "instance.detach" {
			child.attachmentMu.Lock()
			delete(child.attachments, params.StreamID)
			child.attachmentMu.Unlock()
			_ = attachment.connection.Close()
		}
		return result, err
	case "instance.close":
		var params struct {
			Name string `json:"name"`
		}
		if decodeSystemParams(raw, &params) != nil {
			return nil, io.ErrUnexpectedEOF
		}
		return map[string]any{"closed": true}, child.instances.Close(ctx, params.Name)
	case "agent.workspace.select", "agent.workspace.list", "agent.workspace.read", "agent.workspace.propose", "agent.workspace.apply", "agent.workspace.reject", "agent.workspace.discard":
		var params map[string]json.RawMessage
		if decodeSystemParams(raw, &params) != nil {
			return nil, io.ErrUnexpectedEOF
		}
		var name string
		if json.Unmarshal(params["name"], &name) != nil {
			return nil, io.ErrUnexpectedEOF
		}
		path, err := child.instancePath(name)
		if err != nil {
			return nil, err
		}
		connection, err := child.instances.Dialer.DialContext(ctx, path)
		if err != nil {
			return nil, err
		}
		result, err := child.instanceCall(ctx, connection, bufio.NewReader(connection), method, raw)
		if closeErr := connection.Close(); err == nil {
			err = closeErr
		}
		return result, err
	case "token.set", "token.revoke", "token.list":
		return child.callUserBroker(ctx, method, raw)
	default:
		return nil, io.ErrUnexpectedEOF
	}
}

func (child *systemRelayChild) instancePath(name string) (string, error) {
	if name == "" || len(name) > 64 {
		return "", io.ErrUnexpectedEOF
	}
	for _, character := range name {
		valid := character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '.' || character == '_' || character == '-'
		if !valid {
			return "", io.ErrUnexpectedEOF
		}
	}
	if runtime.GOOS == "windows" {
		current, err := user.Current()
		if err != nil {
			return "", err
		}
		return `\\.\pipe\casai-` + current.Username + `-client-` + name, nil
	}
	return filepath.Join(child.instances.InstanceDir, "client", name+".sock"), nil
}

func (child *systemRelayChild) instanceCall(ctx context.Context, connection io.ReadWriteCloser, reader *bufio.Reader, method string, params json.RawMessage) (json.RawMessage, error) {
	var id uint64
	for id == 0 {
		id = uint64(time.Now().UnixNano())
	}
	request, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": fmt.Sprint(id), "method": method, "params": params})
	if err != nil || len(request)+1 > 66<<10 {
		return nil, io.ErrShortBuffer
	}
	if deadline, ok := connection.(interface{ SetWriteDeadline(time.Time) error }); ok {
		if d, has := ctx.Deadline(); has {
			_ = deadline.SetWriteDeadline(d)
		}
	}
	if _, err := connection.Write(append(request, '\n')); err != nil {
		return nil, err
	}
	if deadline, ok := connection.(interface{ SetReadDeadline(time.Time) error }); ok {
		if d, has := ctx.Deadline(); has {
			_ = deadline.SetReadDeadline(d)
		}
	}
	line, err := readSystemRelayLine(reader, 66<<10)
	if err != nil {
		return nil, err
	}
	var response struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      string          `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&response) != nil || response.JSONRPC != "2.0" || response.ID != fmt.Sprint(id) || len(response.Error) != 0 || len(response.Result) == 0 || !json.Valid(response.Result) {
		return nil, io.ErrUnexpectedEOF
	}
	return response.Result, nil
}

func (child *systemRelayChild) callUserBroker(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	paths := child.instances.BrokerPaths
	if len(paths) == 0 {
		paths = []string{child.instances.BrokerPath}
	}
	var lastErr error
	for _, path := range paths {
		if path == "" {
			continue
		}
		connection, err := child.instances.Dialer.DialContext(ctx, path)
		if err != nil {
			lastErr = err
			continue
		}
		result, callErr := child.instanceCall(ctx, connection, bufio.NewReader(connection), method, params)
		_ = connection.Close()
		if callErr == nil {
			return result, nil
		}
		lastErr = callErr
	}
	if lastErr == nil {
		lastErr = io.ErrClosedPipe
	}
	return nil, lastErr
}

func (child *systemRelayChild) forwardOutput(attachment *systemRelayAttachment) {
	for {
		line, err := readSystemRelayLine(attachment.reader, 66<<10)
		if err != nil {
			_ = attachment.connection.Close()
			return
		}
		var notification struct {
			JSONRPC string `json:"jsonrpc"`
			Method  string `json:"method"`
			Params  struct {
				Name     string `json:"name"`
				StreamID string `json:"stream_id"`
				Sequence uint64 `json:"sequence"`
				Data     string `json:"data"`
				EOF      bool   `json:"eof"`
				ExitCode *int   `json:"exit_code"`
			} `json:"params"`
		}
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&notification) != nil || decoder.Decode(new(any)) != io.EOF || notification.JSONRPC != "2.0" || notification.Method != "instance.output" || notification.Params.Name != attachment.name || notification.Params.StreamID != attachment.streamID || notification.Params.Sequence != attachment.sequence+1 {
			_ = attachment.connection.Close()
			return
		}
		data, decodeErr := base64.StdEncoding.DecodeString(notification.Params.Data)
		if decodeErr != nil || len(data) > 48<<10 {
			_ = attachment.connection.Close()
			return
		}
		attachment.sequence = notification.Params.Sequence
		message := map[string]any{"jsonrpc": "2.0", "method": "instance.output", "params": notification.Params}
		if err := child.write(message); err != nil {
			_ = attachment.connection.Close()
			return
		}
		if notification.Params.EOF {
			child.attachmentMu.Lock()
			delete(child.attachments, attachment.streamID)
			child.attachmentMu.Unlock()
			_ = attachment.connection.Close()
			return
		}
	}
}

func (child *systemRelayChild) write(value any) error {
	encoded, err := json.Marshal(value)
	if err != nil || len(encoded)+1 > 66<<10 {
		return io.ErrShortWrite
	}
	child.writeMu.Lock()
	defer child.writeMu.Unlock()
	_, err = os.Stdout.Write(append(encoded, '\n'))
	return err
}

func decodeSystemParams(raw json.RawMessage, destination any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	var trailing any
	if decoder.Decode(&trailing) != io.EOF {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func readSystemRelayLine(reader *bufio.Reader, limit int) ([]byte, error) {
	line := make([]byte, 0, min(limit, 4096))
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(line)+len(fragment) > limit {
			return nil, io.ErrShortBuffer
		}
		line = append(line, fragment...)
		if err == nil {
			return line[:len(line)-1], nil
		}
		if err != bufio.ErrBufferFull {
			return nil, err
		}
	}
}
