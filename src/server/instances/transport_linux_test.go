//go:build linux

package instances

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUserBrokerSocketLifecycleAndPeerIdentity(t *testing.T) {
	root := shortSocketTestDirectory(t)
	socketPath := filepath.Join(root, "b.sock")
	registryPath := filepath.Join(root, "data", "instances.json")
	broker, err := StartUserBroker(socketPath, registryPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := broker.Close(); err != nil {
			t.Errorf("close user broker: %v", err)
		}
	})
	assertMode(t, filepath.Dir(socketPath), 0700)
	assertMode(t, socketPath, 0600)
	if _, err := StartUserBroker(socketPath, registryPath); err == nil {
		t.Fatal("second user broker was allowed to bind an active socket")
	}
	connection := dialUnix(t, socketPath)
	t.Cleanup(func() {
		if err := connection.Close(); err != nil {
			t.Errorf("close broker connection: %v", err)
		}
	})
	peer, err := peerUID(connection)
	if err != nil || peer != uint32(os.Geteuid()) {
		t.Fatalf("peer UID = %d, %v; current UID is %d", peer, err, os.Geteuid())
	}
	writeBrokerRequest(t, connection, `{"jsonrpc":"2.0","id":"1","method":"socket.list","params":{}}`)
	var listed response
	if err := json.NewDecoder(bufio.NewReader(connection)).Decode(&listed); err != nil {
		t.Fatal(err)
	}
	if listed.Error != nil || listed.Result == nil {
		t.Fatalf("socket.list response = %+v", listed)
	}
	if err := broker.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(socketPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("broker socket remains after close: %v", err)
	}
}

func TestSystemBrokerAndInstanceSocketValidation(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("system broker requires root")
	}
	root := shortSocketTestDirectory(t)
	systemPath := filepath.Join(root, "s.sock")
	system, err := StartSystemBroker(systemPath, filepath.Join(root, "data", "instances.json"))
	if err != nil {
		t.Fatal(err)
	}
	assertMode(t, filepath.Dir(systemPath), 0755)
	assertMode(t, systemPath, 0666)
	if _, err := StartSystemBroker(systemPath, filepath.Join(root, "data", "instances.json")); err == nil {
		t.Fatal("second system broker was allowed to bind an active socket")
	}
	if err := system.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := StartInstanceSocket(filepath.Join(root, "n.sock"), nil); err == nil {
		t.Fatal("nil instance host was accepted")
	}
	host, err := NewInstanceHost("Build", "alice", newHostTestProcess())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := host.Close(); err != nil {
			t.Errorf("close instance host: %v", err)
		}
	})
	socketPath := filepath.Join(root, "i.sock")
	if err := os.MkdirAll(filepath.Dir(socketPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(socketPath, []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := StartInstanceSocket(socketPath, host); err == nil {
		t.Fatal("non-socket path conflict was replaced")
	}
	if err := os.Remove(socketPath); err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	instance, err := StartInstanceSocket(socketPath, host)
	if err != nil {
		t.Fatal(err)
	}
	instanceClosed := false
	t.Cleanup(func() {
		if !instanceClosed {
			if err := instance.Close(); err != nil {
				t.Errorf("close instance socket: %v", err)
			}
		}
	})
	assertMode(t, filepath.Dir(socketPath), 0700)
	assertMode(t, socketPath, 0600)
	if _, err := StartInstanceSocket(socketPath, host); err == nil {
		t.Fatal("second instance socket was allowed to bind an active socket")
	}
	connection := dialUnix(t, socketPath)
	t.Cleanup(func() {
		if err := connection.Close(); err != nil {
			t.Errorf("close instance connection: %v", err)
		}
	})
	writeBrokerRequest(t, connection, `{"jsonrpc":"2.0","id":"1","method":"instance.attach","params":{"name":"Build","rows":24,"cols":80}}`)
	var attached response
	if err := json.NewDecoder(bufio.NewReader(connection)).Decode(&attached); err != nil {
		t.Fatal(err)
	}
	if attached.Error != nil || attached.Result == nil {
		t.Fatalf("instance.attach response = %+v", attached)
	}
	if err := instance.Close(); err != nil {
		t.Fatal(err)
	}
	instanceClosed = true
	if _, err := os.Lstat(socketPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("instance socket remains after close: %v", err)
	}
}

func shortSocketTestDirectory(t *testing.T) string {
	t.Helper()
	directory, err := os.MkdirTemp("", "c-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(directory); err != nil {
			t.Errorf("remove socket test directory: %v", err)
		}
	})
	return directory
}

func dialUnix(t *testing.T, path string) *net.UnixConn {
	t.Helper()
	connection, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	unix, ok := connection.(*net.UnixConn)
	if !ok {
		t.Fatalf("connection type = %T, want *net.UnixConn", connection)
	}
	if err := unix.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return unix
}

func writeBrokerRequest(t *testing.T, connection *net.UnixConn, value string) {
	t.Helper()
	if _, err := connection.Write([]byte(value + "\n")); err != nil {
		t.Fatal(err)
	}
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("mode for %s = %#o, want %#o", path, got, want)
	}
}
