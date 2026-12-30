package server

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/casapps/casai/src/server/security"
)

const maxPGPKeyserverResponseBytes = 64 * 1024

const pgpPrivateExportConfirmation = "EXPORT PGP PRIVATE KEY"
const pgpPublicExportConfirmation = "EXPORT PGP PUBLIC KEY"

type maintenancePGPCommand struct {
	Action  string
	Kind    string
	Path    string
	Startup []string
}

type PGPActionActor struct {
	Type       string
	ID         string
	OSUsername string
}

type PGPActionAudit struct {
	Action  string
	Actor   PGPActionActor
	Source  string
	Reason  string
	Outcome string
}

// PGPActionGuard binds the CLI flow to persisted authorization, rate and audit systems.
type PGPActionGuard interface {
	Authorize(context.Context, string) (PGPActionActor, error)
	FreshAuthenticate(context.Context, PGPActionActor) error
	AllowAttempt(context.Context, PGPActionActor, string, int, time.Duration) (bool, error)
	Confirm(context.Context, PGPActionActor, string, string) (string, string, error)
	ConfirmIdentityMismatch(context.Context, PGPActionActor) (bool, error)
	Audit(context.Context, PGPActionAudit) error
}

// PGPMaintenanceRuntime holds the dependencies supplied by the offline dispatcher.
type PGPMaintenanceRuntime struct {
	Lifecycle             *security.PGPLifecycle
	Manager               *security.PGPManager
	Publisher             *PGPKeyserverPublisher
	Guard                 PGPActionGuard
	Keyservers            []string
	RemoveSecurityTxtLine func(context.Context) error
	Output                io.Writer
}

// ParseMaintenancePGPCommand parses the existing offline maintenance flag.
func ParseMaintenancePGPCommand(args []string) (maintenancePGPCommand, error) {
	command := maintenancePGPCommand{Action: "help"}
	seenMaintenance := false
	seenPGP := false
	positionals := make([]string, 0, 2)
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if argument == "--maintenance" {
			if seenMaintenance {
				return command, errors.New("multiple maintenance commands supplied")
			}
			seenMaintenance = true
			continue
		}
		if !seenMaintenance {
			command.Startup = append(command.Startup, argument)
			continue
		}
		if !seenPGP {
			if argument == "pgp" {
				seenPGP = true
				continue
			}
			if strings.HasPrefix(argument, "-") {
				command.Startup = append(command.Startup, argument)
				if maintenanceFlagHasValue(argument) && index+1 < len(args) {
					index++
					command.Startup = append(command.Startup, args[index])
				}
				continue
			}
			return command, errors.New("maintenance pgp command is required")
		}
		if command.Action == "help" {
			if argument == "--help" || argument == "-h" {
				return command, nil
			}
			if argument != "generate" && argument != "rotate" && argument != "publish" && argument != "export" && argument != "import" && argument != "delete" {
				return command, errors.New("unsupported PGP maintenance action")
			}
			command.Action = argument
			continue
		}
		if strings.HasPrefix(argument, "-") {
			command.Startup = append(command.Startup, argument)
			if maintenanceFlagHasValue(argument) && index+1 < len(args) {
				index++
				command.Startup = append(command.Startup, args[index])
			}
			continue
		}
		positionals = append(positionals, argument)
	}
	if !seenMaintenance {
		return command, errors.New("--maintenance is required")
	}
	if !seenPGP || command.Action == "help" {
		return command, nil
	}
	switch command.Action {
	case "export":
		if len(positionals) == 0 || len(positionals) > 2 || positionals[0] != "public" && positionals[0] != "private" {
			return command, errors.New("PGP export requires public [path] or private <path>")
		}
		command.Kind = positionals[0]
		if command.Kind == "private" && len(positionals) != 2 || command.Kind == "public" && len(positionals) == 2 && positionals[1] == "" {
			return command, errors.New("PGP export path is invalid")
		}
		if len(positionals) == 2 {
			command.Path = positionals[1]
		}
	case "import":
		if len(positionals) != 1 {
			return command, errors.New("PGP import requires one private-key file")
		}
		command.Path = positionals[0]
	default:
		if len(positionals) != 0 {
			return command, errors.New("PGP action does not accept a file path")
		}
	}
	return command, nil
}

func maintenanceFlagHasValue(argument string) bool {
	switch argument {
	case "--server", "--config", "--data", "--cache", "--log", "--port", "--address":
		return true
	default:
		return false
	}
}

// Run executes a parsed PGP maintenance action using parent-provided auth and DB adapters.
func (runtime *PGPMaintenanceRuntime) Run(ctx context.Context, args []string) error {
	command, err := ParseMaintenancePGPCommand(args)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	var output io.Writer = os.Stdout
	if runtime != nil && runtime.Output != nil {
		output = runtime.Output
	}
	if command.Action == "help" {
		_, err := fmt.Fprintln(output, "PGP maintenance commands:\n  pgp generate\n  pgp rotate\n  pgp publish\n  pgp export public [path]\n  pgp export private <path>\n  pgp import <file>\n  pgp delete")
		return err
	}
	if ctx == nil || runtime == nil || runtime.Lifecycle == nil || runtime.Manager == nil || runtime.Guard == nil {
		return errors.New("PGP maintenance runtime is incomplete")
	}
	actor, err := runtime.Guard.Authorize(ctx, "pgp."+command.Action)
	if err != nil {
		if command.Action == "import" || command.Action == "delete" || command.Action == "export" {
			return errors.Join(err, runtime.Guard.Audit(ctx, PGPActionAudit{Action: pgpAuditAction(command), Actor: pgpAuditActor(pgpAuditAction(command), actor), Source: "local", Reason: "authorization rejected", Outcome: "rejected"}))
		}
		return err
	}
	switch command.Action {
	case "generate":
		metadata, err := runtime.Lifecycle.Generate(ctx)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(output, metadata.Fingerprint); err != nil {
			return err
		}
		return runtime.publishGeneratedKey(ctx)
	case "rotate":
		metadata, err := runtime.Lifecycle.Rotate(ctx)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(output, metadata.Fingerprint); err != nil {
			return err
		}
		return runtime.publishGeneratedKey(ctx)
	case "publish":
		if runtime.Publisher == nil {
			return errors.New("PGP keyserver publishing is not configured")
		}
		return runtime.Publisher.Publish(ctx, runtime.Keyservers)
	case "export":
		if command.Kind == "public" {
			return runtime.runSensitive(ctx, actor, "security.public_key_exported", pgpPublicExportConfirmation, "", func() error {
				content, err := runtime.Manager.ExportPublicKey()
				if err != nil {
					return err
				}
				if command.Path == "" {
					_, err = output.Write(content)
					return err
				}
				return writePGPPublicExport(command.Path, content)
			})
		}
		return runtime.runSensitive(ctx, actor, "security.private_key_exported", pgpPrivateExportConfirmation, "", func() error {
			content, err := runtime.Manager.ExportPrivateKey()
			if err != nil {
				return err
			}
			return writePGPPrivateExport(command.Path, content)
		})
	case "import":
		return runtime.runSensitive(ctx, actor, "security.private_key_imported", "IMPORT PGP KEY", "", func() error {
			content, err := readPGPImportFile(command.Path)
			if err != nil {
				return err
			}
			matches, err := runtime.Manager.MatchesConfiguredIdentity(content)
			if err != nil {
				return err
			}
			allowMismatch := false
			if !matches {
				allowMismatch, err = runtime.Guard.ConfirmIdentityMismatch(ctx, actor)
				if err != nil {
					return err
				}
				if !allowMismatch {
					return errors.New("PGP key identity mismatch was not approved")
				}
			}
			metadata, err := runtime.Lifecycle.Import(ctx, content, allowMismatch)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintln(output, metadata.Fingerprint); err != nil {
				return err
			}
			return runtime.publishGeneratedKey(ctx)
		})
	case "delete":
		if runtime.RemoveSecurityTxtLine == nil {
			return errors.New("security.txt update is not configured")
		}
		return runtime.runSensitive(ctx, actor, "security.pgp_deleted", "DELETE PGP KEY", "This removes the project key and makes retained PGP-encrypted reports undecryptable.", func() error {
			if err := runtime.Lifecycle.Delete(ctx); err != nil {
				return err
			}
			return runtime.RemoveSecurityTxtLine(ctx)
		})
	default:
		return commandError{code: 2, err: errors.New("unsupported PGP maintenance action")}
	}
}

func (runtime *PGPMaintenanceRuntime) publishGeneratedKey(ctx context.Context) error {
	if runtime.Publisher == nil || len(runtime.Keyservers) == 0 {
		return nil
	}
	return runtime.Publisher.Publish(ctx, runtime.Keyservers)
}

func (runtime *PGPMaintenanceRuntime) runSensitive(ctx context.Context, actor PGPActionActor, action, phrase, warning string, operation func() error) error {
	if runtime.Guard == nil {
		return errors.New("PGP action guard is unavailable")
	}
	reason := "operation rejected before confirmation"
	outcome := "rejected"
	operationErr := func() error {
		allowed, err := runtime.Guard.AllowAttempt(ctx, actor, "pgp_sensitive", 5, time.Hour)
		if err != nil {
			return err
		}
		if !allowed {
			return errors.New("PGP sensitive-action rate limit exceeded")
		}
		if action == "security.private_key_exported" {
			allowed, err = runtime.Guard.AllowAttempt(ctx, actor, action, 1, time.Hour)
			if err != nil {
				return err
			}
			if !allowed {
				return errors.New("PGP sensitive-action rate limit exceeded")
			}
		}
		if err := runtime.Guard.FreshAuthenticate(ctx, actor); err != nil {
			return err
		}
		typed, suppliedReason, err := runtime.Guard.Confirm(ctx, actor, phrase, warning)
		if suppliedReason = strings.TrimSpace(suppliedReason); suppliedReason != "" {
			reason = suppliedReason
		}
		if err != nil {
			return err
		}
		if !pgpConfirmationMatches(phrase, typed) {
			return errors.New("typed PGP confirmation did not match")
		}
		if reason == "" {
			return errors.New("a reason is required for this PGP action")
		}
		auditActor := pgpAuditActor(action, actor)
		if err := runtime.Guard.Audit(ctx, PGPActionAudit{Action: action, Actor: auditActor, Source: "local", Reason: reason, Outcome: "authorized"}); err != nil {
			return err
		}
		return operation()
	}()
	if operationErr == nil {
		outcome = "success"
	}
	auditErr := runtime.Guard.Audit(ctx, PGPActionAudit{Action: action, Actor: pgpAuditActor(action, actor), Source: "local", Reason: reason, Outcome: outcome})
	return errors.Join(operationErr, auditErr)
}

func pgpAuditActor(action string, actor PGPActionActor) PGPActionActor {
	if action == "security.private_key_exported" {
		actor.Type = "operator"
		if strings.TrimSpace(actor.OSUsername) != "" {
			actor.ID = actor.OSUsername
		}
	}
	return actor
}

func pgpAuditAction(command maintenancePGPCommand) string {
	if command.Action == "export" && command.Kind == "private" {
		return "security.private_key_exported"
	}
	if command.Action == "export" && command.Kind == "public" {
		return "security.public_key_exported"
	}
	if command.Action == "import" {
		return "security.private_key_imported"
	}
	if command.Action == "delete" {
		return "security.pgp_deleted"
	}
	return "security.pgp_" + command.Action
}

func readPGPImportFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > 4*1024*1024 {
		return nil, errors.New("PGP import file is invalid")
	}
	return os.ReadFile(path)
}

func writePGPPublicExport(path string, content []byte) error {
	if strings.TrimSpace(path) == "" || len(content) == 0 {
		return errors.New("public PGP export path and key are required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(absolute, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		_ = os.Remove(absolute)
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(absolute)
		return err
	}
	return file.Close()
}

type pgpKeyserverState struct {
	Records []pgpKeyserverRecord `json:"records"`
}

type pgpKeyserverRecord struct {
	Fingerprint string    `json:"fingerprint"`
	Host        string    `json:"host"`
	Attempts    int       `json:"attempts"`
	NextAt      time.Time `json:"next_at,omitempty"`
	PublishedAt time.Time `json:"published_at,omitempty"`
	Final       bool      `json:"final,omitempty"`
	LastFailure string    `json:"last_failure,omitempty"`
}

type pgpPublicKeyProvider interface {
	ExportPublicKey() ([]byte, error)
	Fingerprint() (string, error)
}

// PGPKeyserverPublisher persists each host's retry schedule across restarts.
type PGPKeyserverPublisher struct {
	Manager         pgpPublicKeyProvider
	StatePath       string
	Client          *http.Client
	Now             func() time.Time
	RecordPublished func(context.Context, string, string, time.Time) error
	Logf            func(string, ...any)
	mu              sync.Mutex
}

// Publish sends the current public key to configured keyservers that are due.
func (publisher *PGPKeyserverPublisher) Publish(ctx context.Context, hosts []string) error {
	if publisher == nil || publisher.Manager == nil || strings.TrimSpace(publisher.StatePath) == "" {
		return errors.New("PGP keyserver publisher is not configured")
	}
	if ctx == nil {
		return errors.New("PGP keyserver request context is required")
	}
	content, err := publisher.Manager.ExportPublicKey()
	if err != nil {
		return err
	}
	fingerprint, err := publisher.Manager.Fingerprint()
	if err != nil {
		return err
	}
	publisher.mu.Lock()
	defer publisher.mu.Unlock()
	state, err := publisher.loadState()
	if err != nil {
		return err
	}
	now := publisher.now()
	var failures []error
	for _, host := range hosts {
		host = strings.ToLower(strings.TrimSpace(host))
		if !validPGPKeyserverHost(host) {
			failures = append(failures, fmt.Errorf("invalid PGP keyserver host"))
			continue
		}
		index := pgpKeyserverRecordIndex(state.Records, fingerprint, host)
		if index >= 0 && !state.Records[index].PublishedAt.IsZero() {
			if publisher.RecordPublished != nil {
				if err := publisher.RecordPublished(ctx, fingerprint, host, state.Records[index].PublishedAt); err != nil {
					failures = append(failures, fmt.Errorf("record PGP keyserver publication: %w", err))
				}
			}
			continue
		}
		if index >= 0 && (state.Records[index].Final || state.Records[index].Attempts >= 8 || now.Before(state.Records[index].NextAt)) {
			continue
		}
		if index < 0 {
			state.Records = append(state.Records, pgpKeyserverRecord{Fingerprint: fingerprint, Host: host})
			index = len(state.Records) - 1
		}
		record := &state.Records[index]
		record.Attempts++
		record.NextAt = now.Add(pgpKeyserverBackoff(record.Attempts))
		record.LastFailure = "attempt_pending"
		if err := publisher.saveState(state); err != nil {
			return err
		}
		status, submitErr := publisher.submit(ctx, host, fingerprint, content)
		if submitErr != nil {
			record.LastFailure = "network"
			if record.Attempts >= 8 {
				record.Final = true
				record.NextAt = time.Time{}
			}
			if err := publisher.saveState(state); err != nil {
				return errors.Join(submitErr, err)
			}
			if record.Final {
				publisher.log("final_failure", host, fingerprint, record.Attempts)
			} else {
				publisher.log("retry", host, fingerprint, record.Attempts)
			}
			failures = append(failures, fmt.Errorf("PGP keyserver request failed"))
			continue
		}
		if status != http.StatusOK {
			record.LastFailure = pgpKeyserverStatusClass(status)
			record.Final = status != http.StatusTooManyRequests && (status < 500 || status > 599)
			if !record.Final && record.Attempts >= 8 {
				record.Final = true
			}
			if record.Final {
				record.NextAt = time.Time{}
			}
			if err := publisher.saveState(state); err != nil {
				return err
			}
			if record.Final {
				publisher.log("final_failure", host, fingerprint, record.Attempts)
			} else {
				publisher.log("retry", host, fingerprint, record.Attempts)
			}
			failures = append(failures, fmt.Errorf("PGP keyserver returned HTTP %d", status))
			continue
		}
		record.PublishedAt = now
		record.NextAt = time.Time{}
		record.LastFailure = ""
		if err := publisher.saveState(state); err != nil {
			return err
		}
		if publisher.RecordPublished != nil {
			if err := publisher.RecordPublished(ctx, fingerprint, host, now); err != nil {
				failures = append(failures, fmt.Errorf("record PGP keyserver publication: %w", err))
			}
		}
		publisher.log("published", host, fingerprint, record.Attempts)
	}
	sort.Slice(state.Records, func(i, j int) bool {
		if state.Records[i].Fingerprint != state.Records[j].Fingerprint {
			return state.Records[i].Fingerprint < state.Records[j].Fingerprint
		}
		return state.Records[i].Host < state.Records[j].Host
	})
	if err := publisher.saveState(state); err != nil {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// RetryDue reprocesses only configured hosts whose durable retry time has passed.
func (publisher *PGPKeyserverPublisher) RetryDue(ctx context.Context, hosts []string) error {
	if publisher == nil || publisher.Manager == nil {
		return nil
	}
	fingerprint, err := publisher.Manager.Fingerprint()
	if errors.Is(err, security.ErrPGPUnavailable) {
		return nil
	}
	if err != nil {
		return err
	}
	publisher.mu.Lock()
	state, err := publisher.loadState()
	if err != nil {
		publisher.mu.Unlock()
		return err
	}
	now := publisher.now()
	publisher.mu.Unlock()
	due := make([]string, 0, len(hosts))
	for _, host := range hosts {
		host = strings.ToLower(strings.TrimSpace(host))
		index := pgpKeyserverRecordIndex(state.Records, fingerprint, host)
		if index >= 0 && !state.Records[index].PublishedAt.IsZero() && publisher.RecordPublished != nil {
			due = append(due, host)
		} else if index >= 0 && !state.Records[index].Final && state.Records[index].PublishedAt.IsZero() && state.Records[index].Attempts > 0 && !now.Before(state.Records[index].NextAt) {
			due = append(due, host)
		}
	}
	if len(due) == 0 {
		return nil
	}
	return publisher.Publish(ctx, due)
}

func (publisher *PGPKeyserverPublisher) submit(ctx context.Context, host, fingerprint string, publicKey []byte) (int, error) {
	var request *http.Request
	var err error
	if host == "keys.openpgp.org" {
		body, marshalErr := json.Marshal(struct {
			KeyText string `json:"keytext"`
		}{KeyText: string(publicKey)})
		if marshalErr != nil {
			return 0, marshalErr
		}
		request, err = http.NewRequestWithContext(ctx, http.MethodPost, "https://keys.openpgp.org/vks/v1/upload", bytes.NewReader(body))
		if err == nil {
			request.Header.Set("Content-Type", "application/json")
		}
	} else {
		form := url.Values{"keytext": []string{string(publicKey)}}
		request, err = http.NewRequestWithContext(ctx, http.MethodPost, "https://"+host+"/pks/add", strings.NewReader(form.Encode()))
		if err == nil {
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	}
	if err != nil {
		return 0, err
	}
	client := publisher.httpClient()
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxPGPKeyserverResponseBytes+1))
	if err != nil || len(body) > maxPGPKeyserverResponseBytes {
		return response.StatusCode, errors.New("PGP keyserver response is invalid")
	}
	if host == "keys.openpgp.org" && response.StatusCode == http.StatusOK {
		var receipt struct {
			Fingerprint string `json:"key_fpr"`
			Status      string `json:"status"`
		}
		if json.Unmarshal(body, &receipt) != nil || !strings.EqualFold(receipt.Fingerprint, fingerprint) || strings.TrimSpace(receipt.Status) == "" {
			return response.StatusCode, errors.New("PGP keyserver returned an invalid receipt")
		}
	}
	return response.StatusCode, nil
}

func (publisher *PGPKeyserverPublisher) httpClient() *http.Client {
	client := &http.Client{Timeout: 30 * time.Second}
	if publisher.Client != nil {
		copy := *publisher.Client
		client = &copy
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if client.Timeout <= 0 {
		client.Timeout = 30 * time.Second
	}
	return client
}

func (publisher *PGPKeyserverPublisher) loadState() (pgpKeyserverState, error) {
	info, err := os.Lstat(publisher.StatePath)
	if errors.Is(err, os.ErrNotExist) {
		return pgpKeyserverState{}, nil
	}
	if err != nil {
		return pgpKeyserverState{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return pgpKeyserverState{}, errors.New("PGP keyserver state file is not protected")
	}
	content, err := os.ReadFile(publisher.StatePath)
	if errors.Is(err, os.ErrNotExist) {
		return pgpKeyserverState{}, nil
	}
	if err != nil {
		return pgpKeyserverState{}, err
	}
	var state pgpKeyserverState
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&state) != nil || hasTrailingPGPJSON(decoder) {
		return pgpKeyserverState{}, errors.New("PGP keyserver state is invalid")
	}
	for _, record := range state.Records {
		if len(record.Fingerprint) != 40 || strings.ToUpper(record.Fingerprint) != record.Fingerprint || !validPGPKeyserverHost(record.Host) || record.Attempts < 0 || record.Attempts > 8 || record.PublishedAt.IsZero() && record.Attempts == 0 {
			return pgpKeyserverState{}, errors.New("PGP keyserver state is invalid")
		}
	}
	return state, nil
}

func (publisher *PGPKeyserverPublisher) saveState(state pgpKeyserverState) error {
	if err := os.MkdirAll(filepath.Dir(publisher.StatePath), 0o700); err != nil {
		return err
	}
	content, err := json.Marshal(state)
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(publisher.StatePath), ".keyservers-*.tmp")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer func() { _ = os.Remove(name) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(content); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, publisher.StatePath); err != nil {
		return err
	}
	directory, err := os.Open(filepath.Dir(publisher.StatePath))
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}

func (publisher *PGPKeyserverPublisher) now() time.Time {
	if publisher.Now != nil {
		return publisher.Now().UTC()
	}
	return time.Now().UTC()
}

func (publisher *PGPKeyserverPublisher) log(outcome, host, fingerprint string, attempts int) {
	if publisher.Logf != nil {
		publisher.Logf("pgp keyserver host=%s fingerprint=%s outcome=%s attempts=%d", host, fingerprint, outcome, attempts)
	}
}

func pgpKeyserverRecordIndex(records []pgpKeyserverRecord, fingerprint, host string) int {
	for index := range records {
		if records[index].Fingerprint == fingerprint && records[index].Host == host {
			return index
		}
	}
	return -1
}

func pgpKeyserverBackoff(attempt int) time.Duration {
	delay := time.Minute
	for index := 1; index < attempt && delay < 6*time.Hour; index++ {
		delay *= 2
	}
	if delay > 6*time.Hour {
		return 6 * time.Hour
	}
	return delay
}

func hasTrailingPGPJSON(decoder *json.Decoder) bool {
	var extra any
	return !errors.Is(decoder.Decode(&extra), io.EOF)
}

func pgpKeyserverStatusClass(status int) string {
	if status == http.StatusTooManyRequests {
		return "http_429"
	}
	if status >= 500 {
		return "http_5xx"
	}
	return "http_final"
}

func validPGPKeyserverHost(host string) bool {
	if host == "" || len(host) > 253 || net.ParseIP(host) != nil || strings.ContainsAny(host, "/:@?#\\ ") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, character := range label {
			if (character < 'a' || character > 'z') && (character < '0' || character > '9') && character != '-' {
				return false
			}
		}
	}
	return true
}

// writePGPPrivateExport writes a decrypted key without following or replacing an existing path.
func writePGPPrivateExport(path string, content []byte) error {
	if strings.TrimSpace(path) == "" || len(content) == 0 {
		return errors.New("private PGP export path and key are required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(absolute, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		_ = os.Remove(absolute)
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(absolute)
		return err
	}
	return file.Close()
}

// pgpConfirmationMatches compares a typed phrase without a prefix or whitespace acceptance.
func pgpConfirmationMatches(expected, supplied string) bool {
	if len(expected) != len(supplied) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(supplied)) == 1
}
