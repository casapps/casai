package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/casapps/casai/src/app"
	"github.com/casapps/casai/src/server/instances"
)

func TestInternalChildFlagsAndInvalidInvocation(t *testing.T) {
	if hasSystemWebChildFlag([]string{"--server", "system"}) || !hasSystemWebChildFlag([]string{instances.SystemWebChildMode}) {
		t.Fatal("system web-child mode detection is incorrect")
	}
	if hasSystemRelayChildFlag([]string{"--server", "user"}) || !hasSystemRelayChildFlag([]string{instances.SystemRelayChildMode}) {
		t.Fatal("system relay-child mode detection is incorrect")
	}
	if err := runSystemWebChild(context.Background(), []string{"--server", "user", instances.SystemWebChildMode}); err == nil {
		t.Fatal("invalid web-child invocation succeeded")
	}
	if err := runSystemRelayChild(context.Background(), []string{"--server", "system", instances.SystemRelayChildMode}); err == nil {
		t.Fatal("invalid relay-child invocation succeeded")
	}
}

func TestServerVersionOutputUsesRuntimeBinaryNameAndMetadata(t *testing.T) {
	got := serverVersionText("/tmp/casai-renamed", "1.2.3", "abc1234", "2026-12-29T12:00:00Z")
	want := "casai-renamed 1.2.3 (abc1234)\nBuilt: 2026-12-29T12:00:00Z\n"
	if got != want {
		t.Fatalf("serverVersionText() = %q, want %q", got, want)
	}
	if got := serverVersionText("", "devel", "N/A", "N/A"); got != "casai devel (N/A)\n" {
		t.Fatalf("serverVersionText() fallback = %q", got)
	}
}

func TestServerVersionFlagUsesStandardFlagParsing(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want bool
	}{
		{"long flag", []string{"--version"}, true},
		{"short flag", []string{"-v"}, true},
		{"shared flag after server options", []string{"--server", "system", "--debug", "--version"}, true},
		{"version disabled", []string{"--version=false"}, false},
		{"no version flag", []string{"--server", "user", "--debug"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := serverVersionRequested(test.args); got != test.want {
				t.Fatalf("serverVersionRequested(%v) = %t, want %t", test.args, got, test.want)
			}
		})
	}
}

func TestSystemRelayParamsAndBoundedLineReader(t *testing.T) {
	var params struct {
		Name string `json:"name"`
	}
	if err := decodeSystemParams(json.RawMessage(`{"name":"Build"}`), &params); err != nil || params.Name != "Build" {
		t.Fatalf("decodeSystemParams() = %#v, %v", params, err)
	}
	for _, raw := range []string{`{"name":"Build","extra":true}`, `{"name":"Build"} {}`} {
		if err := decodeSystemParams(json.RawMessage(raw), &params); err == nil {
			t.Errorf("decodeSystemParams accepted %s", raw)
		}
	}
	line, err := readSystemRelayLine(bufio.NewReader(strings.NewReader("first\n")), 16)
	if err != nil || string(line) != "first" {
		t.Fatalf("readSystemRelayLine() = %q, %v", line, err)
	}
	if _, err := readSystemRelayLine(bufio.NewReader(strings.NewReader("too-long\n")), 4); !errors.Is(err, io.ErrShortBuffer) {
		t.Fatalf("oversized line error = %v", err)
	}
	if _, err := readSystemRelayLine(bufio.NewReader(strings.NewReader("partial")), 16); !errors.Is(err, io.EOF) {
		t.Fatalf("unterminated line error = %v", err)
	}
}

func TestSystemRelayInstancePathValidation(t *testing.T) {
	directory := t.TempDir()
	child := &systemRelayChild{instances: &app.LocalInstances{InstanceDir: directory}}
	path, err := child.instancePath("Build-1")
	want := filepath.Join(directory, "client", "Build-1.sock")
	if runtime.GOOS == "windows" {
		current, currentErr := user.Current()
		if currentErr != nil {
			t.Fatal(currentErr)
		}
		want = `\\.\pipe\casai-` + current.Username + `-client-Build-1`
	}
	if err != nil || path != want {
		t.Fatalf("instancePath() = %q, %v", path, err)
	}
	for _, name := range []string{"", "../escape", "bad/name", strings.Repeat("a", 65)} {
		if _, err := child.instancePath(name); err == nil {
			t.Errorf("instancePath accepted %q", name)
		}
	}
}

func TestSystemRelayInstanceCallValidatesResponse(t *testing.T) {
	for _, test := range []struct {
		name      string
		response  func(string) string
		wantError bool
	}{
		{"valid", func(id string) string { return fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"result":{"ok":true}}`, id) }, false},
		{"wrong id", func(string) string { return `{"jsonrpc":"2.0","id":"wrong","result":{}}` }, true},
		{"unknown field", func(id string) string {
			return fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"result":{},"unexpected":true}`, id)
		}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, peer := net.Pipe()
			defer func() {
				if err := client.Close(); err != nil {
					t.Errorf("close client: %v", err)
				}
			}()
			go func() {
				defer func() { _ = peer.Close() }()
				line, err := bufio.NewReader(peer).ReadBytes('\n')
				if err != nil {
					return
				}
				var request struct {
					ID string `json:"id"`
				}
				if json.Unmarshal(bytes.TrimSpace(line), &request) != nil {
					return
				}
				_, _ = fmt.Fprintln(peer, test.response(request.ID))
			}()
			child := &systemRelayChild{}
			result, err := child.instanceCall(context.Background(), client, bufio.NewReader(client), "instance.attach", json.RawMessage(`{}`))
			if test.wantError && err == nil {
				t.Fatal("instanceCall accepted an invalid response")
			}
			if !test.wantError && (err != nil || string(result) != `{"ok":true}`) {
				t.Fatalf("instanceCall() = %s, %v", result, err)
			}
		})
	}
	client, peer := net.Pipe()
	defer func() {
		if err := client.Close(); err != nil {
			t.Errorf("close client: %v", err)
		}
	}()
	defer func() { _ = peer.Close() }()
	child := &systemRelayChild{}
	if _, err := child.instanceCall(context.Background(), client, bufio.NewReader(client), "instance.input", json.RawMessage(`{"data":"`+strings.Repeat("x", 66<<10)+`"}`)); !errors.Is(err, io.ErrShortBuffer) {
		t.Fatalf("oversized request error = %v", err)
	}
}

func TestSystemRelayWriteSerializesAndBoundsOutput(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "relay-output-")
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = previous }()
	writeErr := (&systemRelayChild{}).write(map[string]any{"ok": true})
	os.Stdout = previous
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	encoded, err := os.ReadFile(file.Name())
	if err != nil || !bytes.Equal(bytes.TrimSpace(encoded), []byte(`{"ok":true}`)) {
		t.Fatalf("serialized output = %q, %v", encoded, err)
	}
	if err := (&systemRelayChild{}).write(strings.Repeat("x", 66<<10)); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("oversized response error = %v", err)
	}
}

func TestSystemRelayDispatchRejectsUnknownMethod(t *testing.T) {
	child := &systemRelayChild{}
	if _, err := child.dispatch(context.Background(), "unknown.method", json.RawMessage(`{}`)); err == nil {
		t.Fatal("dispatch accepted an unknown method")
	}
}

func TestSystemRelayDispatchRejectsInvalidInstanceOperations(t *testing.T) {
	child := &systemRelayChild{
		instances:   &app.LocalInstances{InstanceDir: t.TempDir()},
		attachments: make(map[string]*systemRelayAttachment),
	}
	for _, test := range []struct {
		method string
		params string
	}{
		{"socket.list", `{"unexpected":true}`},
		{"instance.create", `{"unexpected":true}`},
		{"instance.attach", `{"name":"../escape","rows":24,"cols":80}`},
		{"instance.input", `{"name":"Build","stream_id":"missing","data":""}`},
		{"instance.resize", `{"name":"Build","stream_id":"missing","rows":24,"cols":80}`},
		{"instance.detach", `{"name":"Build","stream_id":"missing"}`},
		{"instance.close", `{"name":"Build"}`},
		{"token.list", `{}`},
	} {
		if _, err := child.dispatch(context.Background(), test.method, json.RawMessage(test.params)); err == nil {
			t.Errorf("dispatch(%s, %s) succeeded", test.method, test.params)
		}
	}
}

func TestSystemRelayChildProcessesRequestsAndRejectsOversizedInput(t *testing.T) {
	input, err := os.CreateTemp(t.TempDir(), "relay-input-")
	if err != nil {
		t.Fatal(err)
	}
	requests := "{\"jsonrpc\":\"2.0\",\"id\":\"1\",\"method\":\"unknown.method\",\"params\":{}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":\"2\",\"method\":\"unknown.method\",\"params\":null}\n"
	if _, err := input.WriteString(requests); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	output, err := os.CreateTemp(t.TempDir(), "relay-response-")
	if err != nil {
		t.Fatal(err)
	}
	previousInput, previousOutput := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = input, output
	runErr := runSystemRelayChild(context.Background(), []string{"--server", "user", instances.SystemRelayChildMode})
	os.Stdin, os.Stdout = previousInput, previousOutput
	if runErr != nil {
		t.Fatalf("runSystemRelayChild() error = %v", runErr)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	encoded, err := os.ReadFile(output.Name())
	if err != nil {
		t.Fatal(err)
	}
	if lines := bytes.Split(bytes.TrimSpace(encoded), []byte("\n")); len(lines) != 2 || !bytes.Contains(lines[0], []byte(`"id":"1"`)) || !bytes.Contains(lines[1], []byte(`"id":"2"`)) {
		t.Fatalf("relay responses = %q", encoded)
	}

	if err := os.WriteFile(input.Name(), []byte(strings.Repeat("x", 66<<10)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	input, err = os.Open(input.Name())
	if err != nil {
		t.Fatal(err)
	}
	oversizedOutput, err := os.CreateTemp(t.TempDir(), "relay-oversized-response-")
	if err != nil {
		_ = input.Close()
		t.Fatal(err)
	}
	defer func() {
		if err := input.Close(); err != nil {
			t.Errorf("close oversized relay input: %v", err)
		}
		if err := oversizedOutput.Close(); err != nil {
			t.Errorf("close oversized relay output: %v", err)
		}
	}()
	os.Stdin, os.Stdout = input, oversizedOutput
	runErr = runSystemRelayChild(context.Background(), []string{"--server", "user", instances.SystemRelayChildMode})
	os.Stdin, os.Stdout = previousInput, previousOutput
	if !errors.Is(runErr, io.ErrShortBuffer) {
		t.Fatalf("oversized relay input error = %v", runErr)
	}
}

func TestSystemRelayCallUserBrokerWithoutConfiguredPath(t *testing.T) {
	child := &systemRelayChild{instances: &app.LocalInstances{}}
	if _, err := child.callUserBroker(context.Background(), "token.list", json.RawMessage(`{}`)); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("callUserBroker() error = %v, want closed pipe", err)
	}
}

func TestSystemRelayForwardOutputValidatesAndForwardsNotifications(t *testing.T) {
	for _, test := range []struct {
		name        string
		sequence    int
		data        string
		wantForward bool
	}{
		{"valid EOF", 1, "", true},
		{"out of order", 2, "", false},
		{"invalid data", 1, "not-base64!", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, peer := net.Pipe()
			file, err := os.CreateTemp(t.TempDir(), "relay-notification-")
			if err != nil {
				t.Fatal(err)
			}
			previous := os.Stdout
			os.Stdout = file
			finished := make(chan struct{})
			child := &systemRelayChild{attachments: map[string]*systemRelayAttachment{"stream-1": {name: "Build", streamID: "stream-1"}}}
			attachment := &systemRelayAttachment{connection: client, reader: bufio.NewReader(client), name: "Build", streamID: "stream-1"}
			go func() {
				child.forwardOutput(attachment)
				close(finished)
			}()
			notification := fmt.Sprintf(`{"jsonrpc":"2.0","method":"instance.output","params":{"name":"Build","stream_id":"stream-1","sequence":%d,"data":%q,"eof":true}}`, test.sequence, test.data)
			if _, err := fmt.Fprintln(peer, notification); err != nil {
				t.Errorf("write relay notification: %v", err)
			}
			if err := peer.Close(); err != nil {
				t.Errorf("close relay peer: %v", err)
			}
			<-finished
			os.Stdout = previous
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			encoded, err := os.ReadFile(file.Name())
			if err != nil {
				t.Fatal(err)
			}
			forwarded := len(encoded) != 0
			if forwarded != test.wantForward {
				t.Fatalf("forwarded = %t, output %q", forwarded, encoded)
			}
			if test.wantForward && !bytes.Contains(encoded, []byte(`"method":"instance.output"`)) {
				t.Fatalf("output did not contain the notification: %s", encoded)
			}
		})
	}
}
