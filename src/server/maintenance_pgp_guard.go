package server

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/user"
	"strings"
	"time"

	"github.com/casapps/casai/src/platform"
	"github.com/casapps/casai/src/server/database"
	"golang.org/x/term"
)

type maintenancePGPGuard struct {
	store         *database.Store
	operatorToken string
	currentUser   func() (*user.User, error)
	privileged    func() bool
	readSecret    func(string) ([]byte, error)
	input         *os.File
	output        *os.File
	now           func() time.Time
}

func newMaintenancePGPGuard(store *database.Store, operatorToken string) (*maintenancePGPGuard, error) {
	if store == nil || strings.TrimSpace(operatorToken) == "" {
		return nil, errors.New("PGP maintenance authorization is unavailable")
	}
	return &maintenancePGPGuard{
		store: store, operatorToken: operatorToken, currentUser: user.Current,
		privileged: platform.IsPrivileged, readSecret: readPGPSecret,
		input: os.Stdin, output: os.Stderr, now: time.Now,
	}, nil
}

func (guard *maintenancePGPGuard) Authorize(_ context.Context, _ string) (PGPActionActor, error) {
	current, err := guard.currentUser()
	if err != nil {
		return PGPActionActor{}, errors.New("cannot identify the local operator")
	}
	if guard.privileged() {
		return PGPActionActor{Type: "root", ID: "uid:" + current.Uid, OSUsername: current.Username}, nil
	}
	provided, err := guard.readSecret("Enter server token: ")
	if err != nil {
		return PGPActionActor{}, err
	}
	if subtle.ConstantTimeCompare(provided, []byte(guard.operatorToken)) != 1 {
		return PGPActionActor{}, errors.New("PGP maintenance authorization failed")
	}
	return PGPActionActor{Type: "server_token", ID: "operator", OSUsername: current.Username}, nil
}

func (guard *maintenancePGPGuard) FreshAuthenticate(_ context.Context, actor PGPActionActor) error {
	if actor.Type == "root" {
		return nil
	}
	provided, err := guard.readSecret("Re-enter server token: ")
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(provided, []byte(guard.operatorToken)) != 1 {
		return errors.New("fresh server-token authentication failed")
	}
	return nil
}

func (guard *maintenancePGPGuard) AllowAttempt(ctx context.Context, actor PGPActionActor, action string, limit int, window time.Duration) (bool, error) {
	if limit < 1 || window <= 0 {
		return false, errors.New("PGP maintenance rate limit is invalid")
	}
	identity := sha256.Sum256([]byte(actor.Type + ":" + actor.ID))
	key := "pgp_action:" + hex.EncodeToString(identity[:]) + ":" + action
	count, _, _, err := guard.store.IncrementRateLimit(ctx, key, window, guard.now().UTC())
	return count <= int64(limit), err
}

func (guard *maintenancePGPGuard) Confirm(_ context.Context, actor PGPActionActor, phrase, warning string) (string, string, error) {
	if guard.input == nil || guard.output == nil || !isInteractiveFile(guard.input) {
		return "", "", errors.New("PGP confirmation requires an interactive terminal")
	}
	if warning != "" {
		if _, err := fmt.Fprintln(guard.output, warning); err != nil {
			return "", "", err
		}
	}
	if _, err := fmt.Fprintf(guard.output, "Type %q to confirm: ", phrase); err != nil {
		return "", "", err
	}
	reader := bufio.NewReader(guard.input)
	typed, err := reader.ReadString('\n')
	if err != nil {
		return "", "", errors.New("could not read PGP confirmation")
	}
	if _, err := fmt.Fprint(guard.output, "Reason: "); err != nil {
		return "", "", err
	}
	reason, err := reader.ReadString('\n')
	if err != nil {
		return "", "", errors.New("could not read PGP action reason")
	}
	if actor.Type == "" {
		return "", "", errors.New("PGP actor is unavailable")
	}
	return strings.TrimSpace(typed), strings.TrimSpace(reason), nil
}

func (guard *maintenancePGPGuard) ConfirmIdentityMismatch(context.Context, PGPActionActor) (bool, error) {
	if guard.input == nil || guard.output == nil || !isInteractiveFile(guard.input) {
		return false, errors.New("PGP identity override requires an interactive terminal")
	}
	if _, err := fmt.Fprint(guard.output, "The imported key identity differs from the configured project identity. Type YES to continue: "); err != nil {
		return false, err
	}
	answer, err := bufio.NewReader(guard.input).ReadString('\n')
	if err != nil {
		return false, errors.New("could not read PGP identity confirmation")
	}
	return strings.TrimSpace(answer) == "YES", nil
}

func (guard *maintenancePGPGuard) Audit(ctx context.Context, event PGPActionAudit) error {
	if event.Actor.Type == "" {
		event.Actor.Type = "anonymous"
	}
	reason := strings.TrimSpace(event.Reason)
	if source := strings.TrimSpace(event.Source); source != "" {
		if reason != "" {
			reason += " "
		}
		reason += "source=" + source
	}
	return guard.store.RecordSecurityAction(ctx, event.Action, event.Actor.Type, event.Actor.ID, reason, event.Outcome)
}

func isInteractiveFile(file *os.File) bool {
	return file != nil && term.IsTerminal(int(file.Fd()))
}

func readPGPSecret(prompt string) ([]byte, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return nil, errors.New("server-token authentication requires an interactive terminal")
	}
	if _, err := fmt.Fprint(os.Stderr, prompt); err != nil {
		return nil, err
	}
	value, err := term.ReadPassword(int(os.Stdin.Fd()))
	_, _ = fmt.Fprintln(os.Stderr)
	return value, err
}
