//go:build linux || windows || darwin || freebsd

package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	localinstances "github.com/casapps/casai/src/server/instances"
)

type ProcessRelay struct {
	Instances  *LocalInstances
	SocketDir  string
	BinaryPath string
	Surface    string
	Title      string
	Version    string
	mu         sync.Mutex
	hosts      map[string]*localinstances.InstanceHost
	sockets    map[string]*localinstances.InstanceSocket
	heartbeats map[string]context.CancelFunc
}

type relayPTYProcess interface {
	localinstances.InstanceProcess
	PID() int
	Done() <-chan struct{}
}

func NewProcessRelay(instances *LocalInstances, socketDir, version string) *ProcessRelay {
	relay := &ProcessRelay{Instances: instances, SocketDir: socketDir, Surface: "tui", Version: version}
	if instances != nil {
		instances.Relay = relay
	}
	return relay
}

func (relay *ProcessRelay) Create(ctx context.Context, requestedName *string) (SocketRecord, error) {
	if relay == nil || relay.Instances == nil {
		return SocketRecord{}, errors.New("instance relay is unavailable")
	}
	name, err := randomInstanceName()
	if err != nil {
		return SocketRecord{}, err
	}
	if requestedName != nil {
		name = *requestedName
	}
	if err := validateInstanceName(name); err != nil {
		return SocketRecord{}, err
	}
	records, err := relay.Instances.List(ctx)
	if err != nil {
		return SocketRecord{}, err
	}
	for _, record := range records {
		if strings.EqualFold(record.Name, name) {
			return SocketRecord{}, errors.New("instance name is already in use")
		}
	}
	binary := relay.BinaryPath
	if binary == "" {
		binary, err = os.Executable()
		if err != nil {
			return SocketRecord{}, err
		}
	}
	process, err := startRelayPTY(context.Background(), binary, 24, 80)
	if err != nil {
		return SocketRecord{}, err
	}
	current, err := user.Current()
	if err != nil {
		_ = process.Close()
		return SocketRecord{}, err
	}
	owner := current.Username
	surface := relay.Surface
	if surface == "" {
		surface = "tui"
	}
	title := relay.Title
	if title == "" {
		title = name
	}
	version := relay.Version
	if version == "" {
		version = "devel"
	}
	host, err := localinstances.NewInstanceHost(name, owner, process)
	if err != nil {
		_ = process.Close()
		return SocketRecord{}, err
	}
	workspacePath, err := os.Getwd()
	if err != nil {
		_ = host.Close()
		return SocketRecord{}, err
	}
	workspaceRelay, err := newInstanceWorkspaceRelay(workspacePath)
	if err != nil {
		_ = host.Close()
		return SocketRecord{}, err
	}
	host.SetProjectRequestHandler(workspaceRelay)
	socketPath := filepath.Join(relay.SocketDir, "client", name+".sock")
	if runtime.GOOS == "windows" {
		socketPath = `\\.\pipe\casai-` + current.Username + `-client-` + name
	}
	socket, err := localinstances.StartInstanceSocket(socketPath, host)
	if err != nil {
		_ = process.Close()
		return SocketRecord{}, err
	}
	record, err := relay.Instances.Register(ctx, SocketRecord{Name: name, Surface: surface, PID: process.PID(), Title: title, Version: version, Protocol: 1})
	if err != nil {
		_ = socket.Close()
		_ = process.Close()
		return SocketRecord{}, err
	}
	relay.mu.Lock()
	if relay.hosts == nil {
		relay.hosts = make(map[string]*localinstances.InstanceHost)
		relay.sockets = make(map[string]*localinstances.InstanceSocket)
		relay.heartbeats = make(map[string]context.CancelFunc)
	}
	relay.hosts[name], relay.sockets[name] = host, socket
	heartbeatContext, cancelHeartbeat := context.WithCancel(context.Background())
	relay.heartbeats[name] = cancelHeartbeat
	host.OnClose = func() {
		cancelHeartbeat()
		_ = socket.Close()
		_, _ = relay.Instances.Deregister(context.Background(), name)
		relay.mu.Lock()
		delete(relay.hosts, name)
		delete(relay.sockets, name)
		delete(relay.heartbeats, name)
		relay.mu.Unlock()
	}
	relay.mu.Unlock()
	go relay.keepRegistered(heartbeatContext, record)
	go func() { <-process.Done(); _ = host.Close() }()
	return record, nil
}

func randomInstanceName() (string, error) {
	var value [8]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return "instance-" + hex.EncodeToString(value[:]), nil
}

func (relay *ProcessRelay) keepRegistered(ctx context.Context, record SocketRecord) {
	const heartbeatInterval = 30 * time.Second
	const retryCeiling = 30 * time.Second
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		backoff := time.Second
		for {
			if ctx.Err() != nil {
				return
			}
			requestContext, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err := relay.Instances.Heartbeat(requestContext, record.Name, record.Title)
			if err != nil {
				_, err = relay.Instances.Register(requestContext, record)
			}
			cancel()
			if err == nil {
				break
			}
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				if !timer.Stop() {
					<-timer.C
				}
				return
			case <-timer.C:
			}
			if backoff < retryCeiling/2 {
				backoff *= 2
			} else {
				backoff = retryCeiling
			}
		}
	}
}

func (relay *ProcessRelay) Close() error {
	if relay == nil {
		return nil
	}
	relay.mu.Lock()
	hosts := make([]*localinstances.InstanceHost, 0, len(relay.hosts))
	for _, host := range relay.hosts {
		hosts = append(hosts, host)
	}
	relay.mu.Unlock()
	var firstErr error
	for _, host := range hosts {
		if err := host.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
