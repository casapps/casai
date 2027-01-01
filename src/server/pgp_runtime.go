package server

import (
	"context"
	"encoding/base64"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/security"
)

func newRuntimePGPManager(ctx context.Context, settings serverSettings, store *database.Store, fqdn string) (*security.PGPManager, error) {
	if store == nil {
		return nil, nil
	}
	installationSecret, _, found, err := store.GetAppSecretBytes(ctx, "installation_secret")
	if err != nil {
		return nil, err
	}
	if !found || len(installationSecret) != 32 {
		return nil, errors.New("installation_secret is unavailable")
	}
	encryptionKey, err := base64.StdEncoding.DecodeString(stringValueAtPath(settings.values, "security.encryption_key", ""))
	if err != nil || len(encryptionKey) != 32 {
		return nil, errors.New("security.encryption_key is unavailable")
	}
	identityName := strings.TrimSpace(stringValueAtPath(settings.values, "branding.title", "casai")) + " Security"
	identityEmail := strings.ReplaceAll(strings.TrimSpace(stringValueAtPath(settings.values, "contact.security.email", "")), "{fqdn}", strings.TrimSpace(fqdn))
	manager, err := security.NewPGPManager(security.PGPOptions{
		Directory:          filepath.Join(settings.directories.Config, "security"),
		InstallationSecret: installationSecret,
		EncryptionKey:      encryptionKey,
		IdentityName:       identityName,
		IdentityEmail:      identityEmail,
	})
	if err != nil {
		return nil, err
	}
	metadataStore, err := newPGPDatabaseStore(store)
	if err != nil {
		return nil, err
	}
	lifecycle, err := security.NewPGPLifecycle(manager, metadataStore)
	if err != nil {
		return nil, err
	}
	if err := lifecycle.Recover(ctx); err != nil {
		previous, _, previousFound, previousErr := store.GetAppSecretBytes(ctx, "installation_secret_previous")
		untilRecord, untilFound, untilErr := store.GetAppSecret(ctx, "installation_secret_previous_until")
		if previousErr != nil || untilErr != nil || !previousFound || !untilFound || len(previous) != 32 {
			return nil, err
		}
		until, parseErr := database.ParseSecretTimestamp(untilRecord.Value)
		if parseErr != nil || !time.Now().UTC().Before(until) {
			return nil, err
		}
		previousManager, managerErr := security.NewPGPManager(security.PGPOptions{
			Directory: filepath.Join(settings.directories.Config, "security"), InstallationSecret: previous,
			EncryptionKey: encryptionKey, IdentityName: identityName, IdentityEmail: identityEmail,
		})
		if managerErr != nil {
			return nil, errors.Join(err, managerErr)
		}
		previousLifecycle, lifecycleErr := security.NewPGPLifecycle(previousManager, metadataStore)
		if lifecycleErr == nil {
			lifecycleErr = previousLifecycle.Recover(ctx)
		}
		if lifecycleErr != nil {
			return nil, errors.Join(err, lifecycleErr)
		}
		privateKey, exportErr := previousManager.ExportPrivateKey()
		if exportErr != nil {
			return nil, errors.Join(err, exportErr)
		}
		_, importErr := manager.ImportPrivateKey(ctx, privateKey)
		for index := range privateKey {
			privateKey[index] = 0
		}
		if importErr != nil {
			return nil, errors.Join(err, importErr)
		}
		if recoverErr := lifecycle.Recover(ctx); recoverErr != nil {
			return nil, recoverErr
		}
	}
	return manager, nil
}
