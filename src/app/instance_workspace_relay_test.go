package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestInstanceWorkspaceRelayBindsProposalToSessionAndRequiresApply(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	relay, err := newInstanceWorkspaceRelay(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = relay.CloseProjectRequests() }()
	now := time.Unix(1_800_000_000, 0)
	relay.now = func() time.Time { return now }
	const sessionID = "session_0123456789abcdef"
	result, err := relay.HandleProjectRequest("agent.workspace.propose", workspaceRelayRequest(map[string]any{
		"name": "instance-one", "session_id": sessionID, "path": "notes.txt", "content": "after",
	}))
	if err != nil {
		t.Fatal(err)
	}
	proposal := result.(map[string]any)
	proposalID := proposal["proposal_id"].(string)
	expectedHash := proposal["expected_hash"].(string)
	if content, err := os.ReadFile(path); err != nil || string(content) != "before" {
		t.Fatalf("proposal changed workspace before approval: content=%q err=%v", content, err)
	}
	if _, err := relay.HandleProjectRequest("agent.workspace.apply", workspaceRelayRequest(map[string]any{
		"name": "instance-one", "session_id": "session_fedcba9876543210", "proposal_id": proposalID, "expected_hash": expectedHash,
	})); err == nil {
		t.Fatal("another session applied the proposal")
	}
	if err := os.WriteFile(path, []byte("changed elsewhere"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err = relay.HandleProjectRequest("agent.workspace.apply", workspaceRelayRequest(map[string]any{
		"name": "instance-one", "session_id": sessionID, "proposal_id": proposalID, "expected_hash": expectedHash,
	}))
	if err != nil || result.(map[string]any)["conflict"] != true {
		t.Fatalf("conflicting apply = %#v, %v; want conflict", result, err)
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != "changed elsewhere" {
		t.Fatalf("conflicting proposal changed workspace: content=%q err=%v", content, err)
	}
}

func TestInstanceWorkspaceRelayRejectsProposalAndExpiresIdleProposal(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	relay, err := newInstanceWorkspaceRelay(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = relay.CloseProjectRequests() }()
	now := time.Unix(1_800_000_000, 0)
	relay.now = func() time.Time { return now }
	const sessionID = "session_0123456789abcdef"
	result, err := relay.HandleProjectRequest("agent.workspace.propose", workspaceRelayRequest(map[string]any{
		"name": "instance-one", "session_id": sessionID, "path": "notes.txt", "content": "rejected",
	}))
	if err != nil {
		t.Fatal(err)
	}
	proposalID := result.(map[string]any)["proposal_id"].(string)
	if _, err := relay.HandleProjectRequest("agent.workspace.reject", workspaceRelayRequest(map[string]any{
		"name": "instance-one", "session_id": sessionID, "proposal_id": proposalID,
	})); err != nil {
		t.Fatal(err)
	}
	if _, err := relay.HandleProjectRequest("agent.workspace.apply", workspaceRelayRequest(map[string]any{
		"name": "instance-one", "session_id": sessionID, "proposal_id": proposalID, "expected_hash": "00",
	})); err == nil {
		t.Fatal("rejected proposal was still available")
	}
	result, err = relay.HandleProjectRequest("agent.workspace.propose", workspaceRelayRequest(map[string]any{
		"name": "instance-one", "session_id": sessionID, "path": "notes.txt", "content": "expired",
	}))
	if err != nil {
		t.Fatal(err)
	}
	proposalID = result.(map[string]any)["proposal_id"].(string)
	proposal := result.(map[string]any)
	now = now.Add(workspaceProposalLifetime + time.Second)
	if _, err := relay.HandleProjectRequest("agent.workspace.apply", workspaceRelayRequest(map[string]any{
		"name": "instance-one", "session_id": sessionID, "proposal_id": proposalID, "expected_hash": proposal["expected_hash"],
	})); err == nil {
		t.Fatal("expired proposal was still available")
	}
}

func TestInstanceWorkspaceRelayIsolatesWorkspaceRootsAndDiscardBySession(t *testing.T) {
	initial := t.TempDir()
	workspaceA := t.TempDir()
	workspaceB := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspaceA, "only-a.txt"), []byte("alpha"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspaceB, "only-b.txt"), []byte("bravo"), 0600); err != nil {
		t.Fatal(err)
	}
	relay, err := newInstanceWorkspaceRelay(initial)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = relay.CloseProjectRequests() }()
	const sessionA = "session_aaaaaaaaaaaaaaaa"
	const sessionB = "session_bbbbbbbbbbbbbbbb"
	for sessionID, directory := range map[string]string{sessionA: workspaceA, sessionB: workspaceB} {
		if _, err := relay.HandleProjectRequest("agent.workspace.select", workspaceRelayRequest(map[string]any{
			"name": "instance-one", "session_id": sessionID, "directory": directory,
		})); err != nil {
			t.Fatalf("select workspace for %s: %v", sessionID, err)
		}
	}
	read := func(sessionID, path string) (any, error) {
		return relay.HandleProjectRequest("agent.workspace.read", workspaceRelayRequest(map[string]any{
			"name": "instance-one", "session_id": sessionID, "path": path,
		}))
	}
	if result, err := read(sessionA, "only-a.txt"); err != nil || result.(map[string]any)["content"] != "alpha" {
		t.Fatalf("session A read its workspace = %#v, %v", result, err)
	}
	if result, err := read(sessionB, "only-b.txt"); err != nil || result.(map[string]any)["content"] != "bravo" {
		t.Fatalf("session B read its workspace = %#v, %v", result, err)
	}
	if _, err := read(sessionA, "only-b.txt"); err == nil {
		t.Fatal("session A read a file from session B's workspace")
	}
	if _, err := relay.HandleProjectRequest("agent.workspace.propose", workspaceRelayRequest(map[string]any{
		"name": "instance-one", "session_id": sessionB, "path": "only-a.txt", "content": "cross-session",
	})); err == nil {
		t.Fatal("session B proposed a change in session A's workspace")
	}
	result, err := relay.HandleProjectRequest("agent.workspace.propose", workspaceRelayRequest(map[string]any{
		"name": "instance-one", "session_id": sessionA, "path": "only-a.txt", "content": "changed",
	}))
	if err != nil {
		t.Fatal(err)
	}
	proposal := result.(map[string]any)
	if _, err := relay.HandleProjectRequest("agent.workspace.apply", workspaceRelayRequest(map[string]any{
		"name": "instance-one", "session_id": sessionB, "proposal_id": proposal["proposal_id"], "expected_hash": proposal["expected_hash"],
	})); err == nil {
		t.Fatal("session B applied session A's proposal")
	}
	if _, err := relay.HandleProjectRequest("agent.workspace.discard", workspaceRelayRequest(map[string]any{
		"name": "instance-one", "session_id": sessionA,
	})); err != nil {
		t.Fatal(err)
	}
	if _, exists := relay.sessions[sessionA]; exists {
		t.Fatal("discard left session A's workspace open")
	}
	if _, exists := relay.sessions[sessionB]; !exists {
		t.Fatal("discard closed session B's workspace")
	}
	if _, err := read(sessionA, "only-a.txt"); err == nil {
		t.Fatal("discarded session reopened a workspace")
	}
	if result, err := read(sessionB, "only-b.txt"); err != nil || result.(map[string]any)["content"] != "bravo" {
		t.Fatalf("session B lost access after session A discard = %#v, %v", result, err)
	}
}

func TestInstanceWorkspaceRelayExpiresIdleWorkspaceSession(t *testing.T) {
	relay, err := newInstanceWorkspaceRelay(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = relay.CloseProjectRequests() }()
	now := time.Unix(1_800_000_000, 0)
	relay.now = func() time.Time { return now }
	const sessionA = "session_aaaaaaaaaaaaaaaa"
	const sessionB = "session_bbbbbbbbbbbbbbbb"
	for _, sessionID := range []string{sessionA, sessionB} {
		if _, err := relay.HandleProjectRequest("agent.workspace.list", workspaceRelayRequest(map[string]any{
			"name": "instance-one", "session_id": sessionID,
		})); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(workspaceProposalLifetime - time.Minute)
	if _, err := relay.HandleProjectRequest("agent.workspace.list", workspaceRelayRequest(map[string]any{
		"name": "instance-one", "session_id": sessionB,
	})); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute + time.Second)
	relay.mu.Lock()
	relay.expireLocked(now)
	relay.mu.Unlock()
	if _, exists := relay.sessions[sessionA]; exists {
		t.Fatal("idle session workspace remained open past its expiry")
	}
	if _, err := relay.HandleProjectRequest("agent.workspace.list", workspaceRelayRequest(map[string]any{
		"name": "instance-one", "session_id": sessionA,
	})); err == nil {
		t.Fatal("expired session reopened a workspace")
	}
}

func workspaceRelayRequest(value map[string]any) json.RawMessage {
	data, _ := json.Marshal(value)
	return data
}
