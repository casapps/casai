package app

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxRelayWorkspaceTextBytes = 24 << 10
	maxRelayWorkspaceResult    = 60 << 10
	workspaceProposalLifetime  = 30 * time.Minute
)

type instanceWorkspaceRelay struct {
	mu               sync.Mutex
	initialDirectory string
	sessions         map[string]*workspaceRelaySession
	retired          map[string]time.Time
	proposals        map[string]workspaceRelayProposal
	now              func() time.Time
	done             chan struct{}
	closeOnce        sync.Once
	closed           bool
	closeErr         error
}

type workspaceRelaySession struct {
	workspace    *Workspace
	lastActivity time.Time
}

type workspaceRelayProposal struct {
	sessionID string
	change    FileChange
	before    []byte
	expires   time.Time
}

func newInstanceWorkspaceRelay(path string) (*instanceWorkspaceRelay, error) {
	workspace, err := OpenWorkspace(path)
	if err != nil {
		return nil, err
	}
	if err := workspace.Close(); err != nil {
		return nil, err
	}
	relay := &instanceWorkspaceRelay{initialDirectory: path, sessions: make(map[string]*workspaceRelaySession), retired: make(map[string]time.Time), proposals: make(map[string]workspaceRelayProposal), now: time.Now, done: make(chan struct{})}
	go relay.expireSessions()
	return relay, nil
}

func (relay *instanceWorkspaceRelay) HandleProjectRequest(method string, raw json.RawMessage) (any, error) {
	var params struct {
		Name         string `json:"name"`
		SessionID    string `json:"session_id"`
		Directory    string `json:"directory"`
		Path         string `json:"path"`
		Content      string `json:"content"`
		ProposalID   string `json:"proposal_id"`
		ExpectedHash string `json:"expected_hash"`
	}
	if decodeWorkspaceRelayParams(method, raw, &params) != nil || !validWorkspaceRelaySession(params.SessionID) {
		return nil, errors.New("invalid workspace request")
	}
	relay.mu.Lock()
	defer relay.mu.Unlock()
	if relay.closed {
		return nil, errors.New("workspace relay is closed")
	}
	now := relay.now()
	relay.expireLocked(now)
	if _, retired := relay.retired[params.SessionID]; retired {
		return nil, errors.New("workspace session is unavailable")
	}
	if method == "agent.workspace.select" {
		if !filepath.IsAbs(params.Directory) {
			return nil, errors.New("workspace directory is invalid")
		}
		workspace, err := OpenWorkspace(params.Directory)
		if err != nil {
			return nil, err
		}
		if session := relay.sessions[params.SessionID]; session != nil {
			_ = session.workspace.Close()
		}
		relay.sessions[params.SessionID] = &workspaceRelaySession{workspace: workspace, lastActivity: now}
		relay.discardProposalsLocked(params.SessionID)
		return map[string]any{"selected": true}, nil
	}
	if method == "agent.workspace.discard" {
		relay.discardSessionLocked(params.SessionID, now)
		return map[string]any{"discarded": true}, nil
	}
	session, err := relay.sessionLocked(params.SessionID, now)
	if err != nil {
		return nil, err
	}
	workspace := session.workspace
	switch method {
	case "agent.workspace.list":
		files, err := workspace.ListFiles()
		if err != nil {
			return nil, err
		}
		bytesUsed := 0
		for _, path := range files {
			bytesUsed += len(path) + 3
		}
		if bytesUsed > 48<<10 {
			return nil, errors.New("workspace listing exceeds the relay limit")
		}
		return boundedWorkspaceRelayResult(map[string]any{"files": files})
	case "agent.workspace.read":
		content, err := workspace.ReadFile(params.Path)
		if err != nil || len(content) > 48<<10 || !utf8.Valid(content) {
			return nil, errors.New("workspace file cannot be returned")
		}
		return boundedWorkspaceRelayResult(map[string]any{"path": params.Path, "content": string(content)})
	case "agent.workspace.propose":
		content := []byte(params.Content)
		if len(content) > maxRelayWorkspaceTextBytes || !utf8.Valid(content) {
			return nil, errors.New("proposed content is invalid")
		}
		change, err := workspace.ProposeFileChange(params.Path, content)
		if err != nil {
			return nil, err
		}
		before, err := workspace.ReadFile(change.Path)
		if err != nil || len(before) > maxRelayWorkspaceTextBytes || !utf8.Valid(before) || workspaceContentHash(before) != change.ExpectedHash {
			return nil, errors.New("workspace file cannot be proposed")
		}
		id, err := workspaceProposalID()
		if err != nil {
			return nil, err
		}
		relay.proposals[id] = workspaceRelayProposal{sessionID: params.SessionID, change: change, before: before, expires: now.Add(workspaceProposalLifetime)}
		return boundedWorkspaceRelayResult(map[string]any{"proposal_id": id, "path": change.Path, "expected_hash": change.ExpectedHash, "before": string(before), "content": string(content), "expires_at": now.Add(workspaceProposalLifetime).Unix()})
	case "agent.workspace.apply":
		proposal, ok := relay.proposals[params.ProposalID]
		if !ok || proposal.sessionID != params.SessionID || params.ExpectedHash != proposal.change.ExpectedHash {
			return nil, errors.New("workspace proposal is unavailable")
		}
		if err := workspace.ApplyFileChange(proposal.change, true); err != nil {
			delete(relay.proposals, params.ProposalID)
			return map[string]any{"applied": false, "conflict": errors.Is(err, ErrChangeConflict)}, nil
		}
		delete(relay.proposals, params.ProposalID)
		return map[string]any{"applied": true, "path": proposal.change.Path}, nil
	case "agent.workspace.reject":
		proposal, ok := relay.proposals[params.ProposalID]
		if !ok || proposal.sessionID != params.SessionID {
			return nil, errors.New("workspace proposal is unavailable")
		}
		delete(relay.proposals, params.ProposalID)
		return map[string]any{"rejected": true}, nil
	default:
		return nil, errors.New("workspace method is unavailable")
	}
}

func (relay *instanceWorkspaceRelay) CloseProjectRequests() error {
	relay.closeOnce.Do(func() {
		relay.mu.Lock()
		defer relay.mu.Unlock()
		relay.closed = true
		close(relay.done)
		for id, session := range relay.sessions {
			if err := session.workspace.Close(); err != nil && relay.closeErr == nil {
				relay.closeErr = err
			}
			delete(relay.sessions, id)
		}
		relay.proposals = nil
		relay.retired = nil
	})
	return relay.closeErr
}

func (relay *instanceWorkspaceRelay) expireSessions() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-relay.done:
			return
		case <-ticker.C:
			relay.mu.Lock()
			if !relay.closed {
				relay.expireLocked(relay.now())
			}
			relay.mu.Unlock()
		}
	}
}

func (relay *instanceWorkspaceRelay) expireLocked(now time.Time) {
	for id, session := range relay.sessions {
		if !session.lastActivity.Add(workspaceProposalLifetime).After(now) {
			_ = session.workspace.Close()
			delete(relay.sessions, id)
			relay.retired[id] = now.Add(workspaceProposalLifetime)
			relay.discardProposalsLocked(id)
		}
	}
	for id, expires := range relay.retired {
		if !expires.After(now) {
			delete(relay.retired, id)
		}
	}
	for id, proposal := range relay.proposals {
		if !proposal.expires.After(now) {
			delete(relay.proposals, id)
		}
	}
}

func (relay *instanceWorkspaceRelay) sessionLocked(sessionID string, now time.Time) (*workspaceRelaySession, error) {
	session := relay.sessions[sessionID]
	if session == nil {
		workspace, err := OpenWorkspace(relay.initialDirectory)
		if err != nil {
			return nil, err
		}
		session = &workspaceRelaySession{workspace: workspace}
		relay.sessions[sessionID] = session
	}
	session.lastActivity = now
	for id, proposal := range relay.proposals {
		if proposal.sessionID == sessionID {
			proposal.expires = now.Add(workspaceProposalLifetime)
			relay.proposals[id] = proposal
		}
	}
	return session, nil
}

func (relay *instanceWorkspaceRelay) discardSessionLocked(sessionID string, now time.Time) {
	if session := relay.sessions[sessionID]; session != nil {
		_ = session.workspace.Close()
		delete(relay.sessions, sessionID)
	}
	relay.retired[sessionID] = now.Add(workspaceProposalLifetime)
	relay.discardProposalsLocked(sessionID)
}

func (relay *instanceWorkspaceRelay) discardProposalsLocked(sessionID string) {
	for id, proposal := range relay.proposals {
		if proposal.sessionID == sessionID {
			delete(relay.proposals, id)
		}
	}
}

func decodeWorkspaceRelayParams(method string, raw json.RawMessage, params *struct {
	Name         string `json:"name"`
	SessionID    string `json:"session_id"`
	Directory    string `json:"directory"`
	Path         string `json:"path"`
	Content      string `json:"content"`
	ProposalID   string `json:"proposal_id"`
	ExpectedHash string `json:"expected_hash"`
}) error {
	fields := map[string]map[string]bool{
		"agent.workspace.select":  {"name": true, "session_id": true, "directory": true},
		"agent.workspace.list":    {"name": true, "session_id": true},
		"agent.workspace.read":    {"name": true, "session_id": true, "path": true},
		"agent.workspace.propose": {"name": true, "session_id": true, "path": true, "content": true},
		"agent.workspace.apply":   {"name": true, "session_id": true, "proposal_id": true, "expected_hash": true},
		"agent.workspace.reject":  {"name": true, "session_id": true, "proposal_id": true},
		"agent.workspace.discard": {"name": true, "session_id": true},
	}
	allowed, ok := fields[method]
	if !ok {
		return errors.New("unknown workspace method")
	}
	var values map[string]json.RawMessage
	if json.Unmarshal(raw, &values) != nil || values == nil {
		return errors.New("invalid workspace parameters")
	}
	for key := range values {
		if !allowed[key] {
			return errors.New("invalid workspace parameters")
		}
	}
	for key := range allowed {
		if _, exists := values[key]; !exists {
			return errors.New("invalid workspace parameters")
		}
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(params) != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid workspace parameters")
	}
	return nil
}

func validWorkspaceRelaySession(value string) bool {
	if len(value) < 16 || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '-' || character == '_' {
			continue
		}
		return false
	}
	return true
}

func workspaceProposalID() (string, error) {
	var value [24]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

func workspaceContentHash(content []byte) string {
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}

func boundedWorkspaceRelayResult(value any) (any, error) {
	encoded, err := json.Marshal(value)
	if err != nil || len(encoded) > maxRelayWorkspaceResult {
		return nil, errors.New("workspace result exceeds the relay limit")
	}
	return value, nil
}
