package security

import (
	"bytes"
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"golang.org/x/crypto/argon2"
)

const (
	pgpPublicFilename        = "pgp.pub.asc"
	pgpPrivateFilename       = "pgp.priv.asc.enc"
	pgpOldPrivateFilename    = "pgp.priv.old.asc.enc"
	pgpStagedPublicFilename  = "pgp.pub.asc.new"
	pgpStagedPrivateFilename = "pgp.priv.asc.enc.new"
	pgpKDFMemoryKiB          = 64 * 1024
	pgpKDFIterations         = 3
	pgpKDFParallelism        = 4
	pgpSaltBytes             = 16
	pgpKeyBytes              = 32
)

var (
	ErrPGPUnavailable      = errors.New("project PGP key is unavailable")
	ErrPGPKeyInvalid       = errors.New("PGP key is invalid")
	ErrPGPMetadataNotFound = errors.New("project PGP metadata is unavailable")
)

type PGPKeyMetadata struct {
	Fingerprint         string
	CreatedAt           time.Time
	ExpiresAt           *time.Time
	LastRotatedAt       *time.Time
	KeyserversPublished []PGPKeyserverPublication
	Revoked             bool
}

type PGPKeyserverPublication struct {
	Host        string    `json:"host"`
	PublishedAt time.Time `json:"published_at"`
}

// PGPMetadataStore supplies the database operations that must share a transaction.
type PGPMetadataStore interface {
	GetPGPMetadata(context.Context) (*PGPKeyMetadata, error)
	PutPGPMetadata(context.Context, PGPKeyMetadata) error
	RotatePGPKey(context.Context, PGPKeyMetadata, func([]byte) ([]byte, error)) error
	RevokePGPKey(context.Context, string) error
}

// PGPLifecycle coordinates durable key files with database commit markers.
type PGPLifecycle struct {
	Manager *PGPManager
	Store   PGPMetadataStore
	Now     func() time.Time
}

type pgpStagedKey struct {
	Fingerprint string
	CreatedAt   time.Time
	ExpiresAt   *time.Time
	Public      []byte
	Private     []byte
	Entity      *openpgp.Entity
}

type PGPOptions struct {
	Directory          string
	InstallationSecret []byte
	EncryptionKey      []byte
	IdentityName       string
	IdentityEmail      string
}

type PGPManager struct {
	directory          string
	installationSecret []byte
	encryptionKey      []byte
	identityName       string
	identityEmail      string
	random             io.Reader
	mu                 sync.RWMutex
}

type pgpPrivateEnvelope struct {
	Version    int    `json:"version"`
	KDF        string `json:"kdf"`
	MemoryKiB  uint32 `json:"memory_kib"`
	Iterations uint32 `json:"iterations"`
	Parallel   uint8  `json:"parallelism"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

func NewPGPManager(options PGPOptions) (*PGPManager, error) {
	if strings.TrimSpace(options.Directory) == "" {
		return nil, errors.New("PGP directory is required")
	}
	if len(options.InstallationSecret) != pgpKeyBytes {
		return nil, errors.New("installation_secret must contain exactly 32 bytes")
	}
	if len(options.EncryptionKey) != pgpKeyBytes {
		return nil, errors.New("security.encryption_key must contain exactly 32 bytes")
	}
	return &PGPManager{
		directory:          options.Directory,
		installationSecret: append([]byte(nil), options.InstallationSecret...),
		encryptionKey:      append([]byte(nil), options.EncryptionKey...),
		identityName:       strings.TrimSpace(options.IdentityName),
		identityEmail:      strings.TrimSpace(options.IdentityEmail),
		random:             rand.Reader,
	}, nil
}

func NewPGPLifecycle(manager *PGPManager, store PGPMetadataStore) (*PGPLifecycle, error) {
	if manager == nil || store == nil {
		return nil, errors.New("PGP manager and metadata store are required")
	}
	return &PGPLifecycle{Manager: manager, Store: store, Now: time.Now}, nil
}

func (lifecycle *PGPLifecycle) now() time.Time {
	if lifecycle != nil && lifecycle.Now != nil {
		return lifecycle.Now().UTC()
	}
	return time.Now().UTC()
}

// Generate commits metadata before activating staged key files.
func (lifecycle *PGPLifecycle) Generate(ctx context.Context) (PGPKeyMetadata, error) {
	if err := lifecycle.validate(ctx); err != nil {
		return PGPKeyMetadata{}, err
	}
	manager := lifecycle.Manager
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if manager.hasActiveKeyMaterial() {
		return PGPKeyMetadata{}, errors.New("a project PGP key already exists")
	}
	stage, err := manager.stageGeneratedKey(lifecycle.now(), nil)
	if err != nil {
		return PGPKeyMetadata{}, err
	}
	if err := manager.writeStage(stage); err != nil {
		return PGPKeyMetadata{}, errors.Join(err, manager.discardStage())
	}
	metadata := stage.metadata(nil)
	if err := lifecycle.Store.PutPGPMetadata(ctx, metadata); err != nil {
		return PGPKeyMetadata{}, errors.Join(err, manager.discardStage())
	}
	if err := manager.activateStage(stage.Fingerprint, false); err != nil {
		return metadata, err
	}
	return metadata, nil
}

// Rotate stages a signed key and re-encrypts stored PGP bodies in one DB transaction.
func (lifecycle *PGPLifecycle) Rotate(ctx context.Context) (PGPKeyMetadata, error) {
	if err := lifecycle.validate(ctx); err != nil {
		return PGPKeyMetadata{}, err
	}
	manager := lifecycle.Manager
	manager.mu.Lock()
	defer manager.mu.Unlock()
	oldEntity, err := manager.readPrivateEntity()
	if err != nil {
		return PGPKeyMetadata{}, err
	}
	stage, err := manager.stageGeneratedKey(lifecycle.now(), oldEntity)
	if err != nil {
		return PGPKeyMetadata{}, err
	}
	if err := manager.writeStage(stage); err != nil {
		return PGPKeyMetadata{}, errors.Join(err, manager.discardStage())
	}
	rotatedAt := lifecycle.now()
	metadata := stage.metadata(&rotatedAt)
	reencrypt := func(ciphertext []byte) ([]byte, error) {
		plaintext, err := decryptPGPBody(oldEntity, ciphertext)
		if err != nil {
			return nil, err
		}
		return encryptReportPGP(stage.Entity, plaintext)
	}
	transactionContext, cancel := context.WithTimeout(ctx, 5*time.Minute)
	err = lifecycle.Store.RotatePGPKey(transactionContext, metadata, reencrypt)
	cancel()
	if err != nil {
		return PGPKeyMetadata{}, errors.Join(err, manager.discardStage())
	}
	if err := manager.activateStage(stage.Fingerprint, true); err != nil {
		return metadata, err
	}
	return metadata, nil
}

// Import replaces or adopts an imported key, rotating stored bodies when needed.
func (lifecycle *PGPLifecycle) Import(ctx context.Context, armored []byte, allowIdentityMismatch bool) (PGPKeyMetadata, error) {
	if err := lifecycle.validate(ctx); err != nil {
		return PGPKeyMetadata{}, err
	}
	manager := lifecycle.Manager
	manager.mu.Lock()
	defer manager.mu.Unlock()
	entity, err := parsePrivatePGPEntity(armored)
	if err != nil {
		return PGPKeyMetadata{}, err
	}
	if !pgpEntityMatchesIdentity(entity, manager.identityName, manager.identityEmail) && !allowIdentityMismatch {
		return PGPKeyMetadata{}, errors.New("imported PGP key identity does not match the configured security contact")
	}
	var oldEntity *openpgp.Entity
	if manager.hasActiveKeyMaterial() {
		oldEntity, err = manager.readPrivateEntity()
		if err != nil {
			return PGPKeyMetadata{}, err
		}
	}
	if oldEntity != nil && fmt.Sprintf("%X", oldEntity.PrimaryKey.Fingerprint) == fmt.Sprintf("%X", entity.PrimaryKey.Fingerprint) {
		oldEntity = nil
	}
	stage, err := manager.stageEntity(entity, oldEntity, lifecycle.now())
	if err != nil {
		return PGPKeyMetadata{}, err
	}
	if err := manager.writeStage(stage); err != nil {
		return PGPKeyMetadata{}, errors.Join(err, manager.discardStage())
	}
	if oldEntity == nil {
		metadata := stage.metadata(nil)
		if err := lifecycle.Store.PutPGPMetadata(ctx, metadata); err != nil {
			return PGPKeyMetadata{}, errors.Join(err, manager.discardStage())
		}
		if err := manager.activateStage(stage.Fingerprint, false); err != nil {
			return metadata, err
		}
		return metadata, nil
	}
	rotatedAt := lifecycle.now()
	metadata := stage.metadata(&rotatedAt)
	reencrypt := func(ciphertext []byte) ([]byte, error) {
		plaintext, err := decryptPGPBody(oldEntity, ciphertext)
		if err != nil {
			return nil, err
		}
		return encryptReportPGP(stage.Entity, plaintext)
	}
	transactionContext, cancel := context.WithTimeout(ctx, 5*time.Minute)
	err = lifecycle.Store.RotatePGPKey(transactionContext, metadata, reencrypt)
	cancel()
	if err != nil {
		return PGPKeyMetadata{}, errors.Join(err, manager.discardStage())
	}
	if err := manager.activateStage(stage.Fingerprint, true); err != nil {
		return metadata, err
	}
	return metadata, nil
}

// Recover adopts an existing key and resolves a staged commit before callers serve submissions.
func (lifecycle *PGPLifecycle) Recover(ctx context.Context) error {
	if err := lifecycle.validate(ctx); err != nil {
		return err
	}
	manager := lifecycle.Manager
	manager.mu.Lock()
	defer manager.mu.Unlock()
	metadata, err := lifecycle.Store.GetPGPMetadata(ctx)
	if errors.Is(err, ErrPGPMetadataNotFound) {
		if _, statErr := os.Lstat(manager.publicPath()); errors.Is(statErr, os.ErrNotExist) {
			if cleanupErr := manager.discardStage(); cleanupErr != nil {
				return cleanupErr
			}
			return nil
		} else if statErr != nil {
			return statErr
		}
		entity, readErr := manager.readPublicEntity()
		if readErr != nil {
			return readErr
		}
		adopted := metadataFromEntity(entity, nil)
		if err := lifecycle.Store.PutPGPMetadata(ctx, adopted); err != nil {
			return err
		}
		metadata = &adopted
	} else if err != nil {
		return err
	}
	if metadata == nil {
		return errors.New("PGP metadata store returned an empty record")
	}
	if err := validatePGPKeyMetadata(*metadata); err != nil {
		return err
	}
	if metadata.Revoked {
		return manager.removeAllKeyFiles()
	}
	stagedPublic, err := readPGPRegular(manager.stagedPublicPath())
	if errors.Is(err, os.ErrNotExist) {
		if _, stagedPrivateErr := os.Lstat(manager.stagedPrivatePath()); stagedPrivateErr == nil {
			if cleanupErr := manager.discardStage(); cleanupErr != nil {
				return cleanupErr
			}
		} else if !errors.Is(stagedPrivateErr, os.ErrNotExist) {
			return stagedPrivateErr
		}
		active, activeErr := manager.readPublicEntity()
		if activeErr != nil || fmt.Sprintf("%X", active.PrimaryKey.Fingerprint) != metadata.Fingerprint {
			return ErrPGPKeyInvalid
		}
		private, privateErr := manager.readPrivateEntity()
		if privateErr != nil || fmt.Sprintf("%X", private.PrimaryKey.Fingerprint) != metadata.Fingerprint {
			return ErrPGPKeyInvalid
		}
		return nil
	}
	if err != nil {
		return err
	}
	stagedEntity, err := parsePublicPGPEntity(stagedPublic)
	if err != nil {
		return err
	}
	stageFingerprint := fmt.Sprintf("%X", stagedEntity.PrimaryKey.Fingerprint)
	if stageFingerprint != metadata.Fingerprint {
		return manager.discardStage()
	}
	return manager.activateStage(stageFingerprint, metadata.LastRotatedAt != nil)
}

// RemoveExpiredOldPrivateKey removes the retired encrypted key after 30 days.
func (manager *PGPManager) RemoveExpiredOldPrivateKey(now time.Time) (bool, error) {
	if manager == nil {
		return false, ErrPGPUnavailable
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	info, err := os.Lstat(manager.oldPrivatePath())
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, errors.New("retired PGP key path is not a regular file")
	}
	if now.Before(info.ModTime().Add(30 * 24 * time.Hour)) {
		return false, nil
	}
	if err := os.Remove(manager.oldPrivatePath()); err != nil {
		return false, err
	}
	return true, syncPGPDirectory(manager.directory)
}

// Delete commits revocation before removing key files so startup recovery completes deletion.
func (lifecycle *PGPLifecycle) Delete(ctx context.Context) error {
	if err := lifecycle.validate(ctx); err != nil {
		return err
	}
	manager := lifecycle.Manager
	manager.mu.Lock()
	defer manager.mu.Unlock()
	metadata, err := lifecycle.Store.GetPGPMetadata(ctx)
	if errors.Is(err, ErrPGPMetadataNotFound) {
		return manager.removeAllKeyFiles()
	}
	if err != nil {
		return err
	}
	if metadata == nil {
		return errors.New("PGP metadata store returned an empty record")
	}
	if err := validatePGPKeyMetadata(*metadata); err != nil {
		return err
	}
	if err := lifecycle.Store.RevokePGPKey(ctx, metadata.Fingerprint); err != nil {
		return err
	}
	return manager.removeAllKeyFiles()
}

func (lifecycle *PGPLifecycle) validate(ctx context.Context) error {
	if ctx == nil || lifecycle == nil || lifecycle.Manager == nil || lifecycle.Store == nil {
		return errors.New("PGP lifecycle dependencies are required")
	}
	return ctx.Err()
}

func validatePGPKeyMetadata(metadata PGPKeyMetadata) error {
	if len(metadata.Fingerprint) != 40 || strings.ToUpper(metadata.Fingerprint) != metadata.Fingerprint || metadata.CreatedAt.IsZero() {
		return errors.New("PGP key metadata is invalid")
	}
	if _, err := hex.DecodeString(metadata.Fingerprint); err != nil {
		return errors.New("PGP key metadata is invalid")
	}
	if metadata.ExpiresAt != nil && !metadata.ExpiresAt.After(metadata.CreatedAt) {
		return errors.New("PGP key metadata is invalid")
	}
	return nil
}

func (manager *PGPManager) Available() bool {
	if manager == nil {
		return false
	}
	publicInfo, publicErr := os.Lstat(manager.publicPath())
	privateInfo, privateErr := os.Lstat(manager.privatePath())
	return publicErr == nil && privateErr == nil && publicInfo.Mode().IsRegular() && privateInfo.Mode().IsRegular()
}

func (manager *PGPManager) hasActiveKeyMaterial() bool {
	if manager == nil {
		return false
	}
	_, publicErr := os.Lstat(manager.publicPath())
	_, privateErr := os.Lstat(manager.privatePath())
	return publicErr == nil || privateErr == nil
}

func (manager *PGPManager) Fingerprint() (string, error) {
	if manager == nil {
		return "", ErrPGPUnavailable
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	entity, err := manager.readPublicEntity()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%X", entity.PrimaryKey.Fingerprint), nil
}

func (manager *PGPManager) Generate(ctx context.Context) (string, error) {
	if manager == nil {
		return "", ErrPGPUnavailable
	}
	if err := checkPGPContext(ctx); err != nil {
		return "", err
	}
	identityEmail, err := mail.ParseAddress(manager.identityEmail)
	if strings.TrimSpace(manager.identityName) == "" || err != nil || identityEmail.Address != manager.identityEmail {
		return "", errors.New("PGP identity name and security contact email are required")
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if manager.Available() {
		return "", errors.New("a project PGP key already exists")
	}
	entity, err := openpgp.NewEntity(manager.identityName, "", manager.identityEmail, &packet.Config{
		Rand:            manager.random,
		DefaultHash:     crypto.SHA256,
		DefaultCipher:   packet.CipherAES256,
		Algorithm:       packet.PubKeyAlgoEdDSA,
		Curve:           packet.Curve25519,
		KeyLifetimeSecs: uint32((2 * 365 * 24 * time.Hour) / time.Second),
	})
	if err != nil {
		return "", fmt.Errorf("generate PGP keypair: %w", err)
	}
	publicKey, err := serializePublicPGP(entity)
	if err != nil {
		return "", err
	}
	privateKey, err := serializePrivatePGP(entity)
	if err != nil {
		return "", err
	}
	encryptedPrivate, err := manager.encryptPrivateKey(privateKey)
	if err != nil {
		return "", err
	}
	if err := manager.writePair(publicKey, encryptedPrivate); err != nil {
		return "", err
	}
	return fmt.Sprintf("%X", entity.PrimaryKey.Fingerprint), nil
}

func (manager *PGPManager) ImportPrivateKey(ctx context.Context, armoredPrivate []byte, allowIdentityMismatch ...bool) (string, error) {
	if manager == nil {
		return "", ErrPGPUnavailable
	}
	if err := checkPGPContext(ctx); err != nil {
		return "", err
	}
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armoredPrivate))
	if err != nil || len(entities) != 1 || entities[0].PrivateKey == nil {
		return "", ErrPGPKeyInvalid
	}
	entity := entities[0]
	if err := entity.PrivateKey.Decrypt(nil); err != nil {
		return "", ErrPGPKeyInvalid
	}
	identityMatches := pgpEntityMatchesIdentity(entity, manager.identityName, manager.identityEmail)
	if !identityMatches && (len(allowIdentityMismatch) == 0 || !allowIdentityMismatch[0]) {
		return "", errors.New("imported PGP key identity does not match the configured security contact")
	}
	publicKey, err := serializePublicPGP(entity)
	if err != nil {
		return "", err
	}
	privateKey, err := serializePrivatePGP(entity)
	if err != nil {
		return "", err
	}
	encryptedPrivate, err := manager.encryptPrivateKey(privateKey)
	if err != nil {
		return "", err
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if err := manager.writePair(publicKey, encryptedPrivate); err != nil {
		return "", err
	}
	return fmt.Sprintf("%X", entity.PrimaryKey.Fingerprint), nil
}

func (manager *PGPManager) ExportPublicKey() ([]byte, error) {
	if manager == nil {
		return nil, ErrPGPUnavailable
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	content, err := readPGPRegular(manager.publicPath())
	if err != nil {
		return nil, ErrPGPUnavailable
	}
	if _, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(content)); err != nil {
		return nil, ErrPGPKeyInvalid
	}
	return content, nil
}

func (manager *PGPManager) ExportPrivateKey() ([]byte, error) {
	if manager == nil {
		return nil, ErrPGPUnavailable
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	entity, err := manager.readPrivateEntity()
	if err != nil {
		return nil, err
	}
	return serializePrivatePGP(entity)
}

// MatchesConfiguredIdentity checks an imported armored private key without exposing it.
func (manager *PGPManager) MatchesConfiguredIdentity(armoredPrivate []byte) (bool, error) {
	if manager == nil {
		return false, ErrPGPUnavailable
	}
	entity, err := parsePrivatePGPEntity(armoredPrivate)
	if err != nil {
		return false, err
	}
	return pgpEntityMatchesIdentity(entity, manager.identityName, manager.identityEmail), nil
}

// EncryptSecurityReport uses the project key for storage and maintainer content.
// A supplied researcher key is only for the researcher's acknowledgment email.
func (manager *PGPManager) EncryptSecurityReport(ctx context.Context, plaintext []byte, researcherPublicKey string) ([]byte, string, error) {
	if manager == nil {
		return nil, "", ErrPGPUnavailable
	}
	if err := checkPGPContext(ctx); err != nil {
		return nil, "", err
	}
	if len(plaintext) == 0 {
		return nil, "", errors.New("security report content is empty")
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	var recipient *openpgp.Entity
	if strings.TrimSpace(researcherPublicKey) != "" {
		entities, err := openpgp.ReadArmoredKeyRing(strings.NewReader(researcherPublicKey))
		if err != nil || len(entities) != 1 || entities[0].PrimaryKey == nil {
			return nil, "", ErrPGPKeyInvalid
		}
		recipient = entities[0]
	} else if manager.projectPublicKeyPresent() {
		var err error
		recipient, err = manager.readPublicEntity()
		if err != nil {
			return nil, "", err
		}
		privateEntity, err := manager.readPrivateEntity()
		if err != nil || !bytes.Equal(recipient.PrimaryKey.Fingerprint[:], privateEntity.PrimaryKey.Fingerprint[:]) {
			return nil, "", ErrPGPKeyInvalid
		}
	} else {
		if _, err := os.Lstat(manager.publicPath()); !errors.Is(err, os.ErrNotExist) {
			return nil, "", fmt.Errorf("inspect project PGP key: %w", err)
		}
		if _, err := os.Lstat(manager.privatePath()); err == nil {
			return nil, "", ErrPGPKeyInvalid
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, "", fmt.Errorf("inspect project PGP private key: %w", err)
		}
		ciphertext, err := encryptReportAES(manager.encryptionKey, plaintext, manager.random)
		if err != nil {
			return nil, "", err
		}
		return ciphertext, "aes-256-gcm", nil
	}
	ciphertext, err := encryptReportPGP(recipient, plaintext)
	if err != nil {
		return nil, "", err
	}
	return ciphertext, "pgp", nil
}

func (manager *PGPManager) projectPublicKeyPresent() bool {
	if manager == nil {
		return false
	}
	_, err := os.Lstat(manager.publicPath())
	return err == nil
}

func (manager *PGPManager) DecryptSecurityReport(ctx context.Context, ciphertext []byte, algorithm string) ([]byte, error) {
	if manager == nil {
		return nil, ErrPGPUnavailable
	}
	if err := checkPGPContext(ctx); err != nil {
		return nil, err
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	switch algorithm {
	case "aes-256-gcm":
		return decryptReportAES(manager.encryptionKey, ciphertext)
	case "pgp":
		entity, err := manager.readPrivateEntity()
		if err != nil {
			return nil, err
		}
		block, err := armor.Decode(bytes.NewReader(ciphertext))
		if err != nil || block.Type != openpgp.MessageType {
			return nil, ErrPGPKeyInvalid
		}
		message, err := openpgp.ReadMessage(block.Body, openpgp.EntityList{entity}, nil, nil)
		if err != nil {
			return nil, fmt.Errorf("decrypt PGP security report: %w", err)
		}
		plaintext, err := io.ReadAll(message.UnverifiedBody)
		if err != nil {
			return nil, fmt.Errorf("read PGP security report: %w", err)
		}
		return plaintext, nil
	default:
		return nil, fmt.Errorf("unsupported security report encryption algorithm %q", algorithm)
	}
}

func (manager *PGPManager) encryptPrivateKey(plaintext []byte) ([]byte, error) {
	salt := make([]byte, pgpSaltBytes)
	if _, err := io.ReadFull(manager.random, salt); err != nil {
		return nil, fmt.Errorf("generate PGP private-key salt: %w", err)
	}
	nonce := make([]byte, 12)
	if _, err := io.ReadFull(manager.random, nonce); err != nil {
		return nil, fmt.Errorf("generate PGP private-key nonce: %w", err)
	}
	derived := argon2.IDKey(manager.installationSecret, salt, pgpKDFIterations, pgpKDFMemoryKiB, pgpKDFParallelism, pgpKeyBytes)
	block, err := aes.NewCipher(derived)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	envelope := pgpPrivateEnvelope{Version: 1, KDF: "argon2id-v1.3", MemoryKiB: pgpKDFMemoryKiB, Iterations: pgpKDFIterations, Parallel: pgpKDFParallelism, Salt: base64.StdEncoding.EncodeToString(salt), Nonce: base64.StdEncoding.EncodeToString(nonce), Ciphertext: base64.StdEncoding.EncodeToString(aead.Seal(nil, nonce, plaintext, []byte("casai-pgp-private-key-v1")))}
	return json.Marshal(envelope)
}

func (manager *PGPManager) decryptPrivateKey(encoded []byte) ([]byte, error) {
	var envelope pgpPrivateEnvelope
	if err := json.Unmarshal(encoded, &envelope); err != nil || envelope.Version != 1 || envelope.KDF != "argon2id-v1.3" || envelope.MemoryKiB == 0 || envelope.MemoryKiB > pgpKDFMemoryKiB || envelope.Iterations == 0 || envelope.Iterations > pgpKDFIterations || envelope.Parallel == 0 || envelope.Parallel > pgpKDFParallelism {
		return nil, errors.New("PGP private-key envelope is invalid")
	}
	salt, saltErr := base64.StdEncoding.DecodeString(envelope.Salt)
	nonce, nonceErr := base64.StdEncoding.DecodeString(envelope.Nonce)
	ciphertext, ciphertextErr := base64.StdEncoding.DecodeString(envelope.Ciphertext)
	if saltErr != nil || nonceErr != nil || ciphertextErr != nil || len(salt) != pgpSaltBytes || len(nonce) != 12 || len(ciphertext) < 16 {
		return nil, errors.New("PGP private-key envelope is invalid")
	}
	derived := argon2.IDKey(manager.installationSecret, salt, envelope.Iterations, envelope.MemoryKiB, envelope.Parallel, pgpKeyBytes)
	block, err := aes.NewCipher(derived)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plaintext, err := aead.Open(nil, nonce, ciphertext, []byte("casai-pgp-private-key-v1"))
	if err != nil {
		return nil, errors.New("PGP private-key decryption failed")
	}
	return plaintext, nil
}

func (manager *PGPManager) readPublicEntity() (*openpgp.Entity, error) {
	content, err := readPGPRegular(manager.publicPath())
	if err != nil {
		return nil, ErrPGPUnavailable
	}
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(content))
	if err != nil || len(entities) != 1 || entities[0].PrimaryKey == nil {
		return nil, ErrPGPKeyInvalid
	}
	return entities[0], nil
}

func (manager *PGPManager) readPrivateEntity() (*openpgp.Entity, error) {
	if manager == nil {
		return nil, ErrPGPUnavailable
	}
	content, err := readPGPRegular(manager.privatePath())
	if err != nil {
		return nil, ErrPGPUnavailable
	}
	plaintext, err := manager.decryptPrivateKey(content)
	if err != nil {
		return nil, err
	}
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(plaintext))
	if err != nil || len(entities) != 1 || entities[0].PrivateKey == nil {
		return nil, ErrPGPKeyInvalid
	}
	if err := entities[0].PrivateKey.Decrypt(nil); err != nil {
		return nil, ErrPGPKeyInvalid
	}
	return entities[0], nil
}

func (manager *PGPManager) writePair(publicKey, privateKey []byte) error {
	if err := os.MkdirAll(manager.directory, 0o700); err != nil {
		return fmt.Errorf("create PGP directory: %w", err)
	}
	if err := writePGPFile(manager.privatePath(), privateKey); err != nil {
		return err
	}
	return writePGPFile(manager.publicPath(), publicKey)
}

func (manager *PGPManager) stageGeneratedKey(now time.Time, signer *openpgp.Entity) (*pgpStagedKey, error) {
	identityEmail, err := mail.ParseAddress(manager.identityEmail)
	if strings.TrimSpace(manager.identityName) == "" || err != nil || identityEmail.Address != manager.identityEmail {
		return nil, errors.New("PGP identity name and security contact email are required")
	}
	entity, err := openpgp.NewEntity(manager.identityName, "", manager.identityEmail, &packet.Config{
		Rand:            manager.random,
		Time:            func() time.Time { return now },
		DefaultHash:     crypto.SHA256,
		DefaultCipher:   packet.CipherAES256,
		Algorithm:       packet.PubKeyAlgoEdDSA,
		Curve:           packet.Curve25519,
		KeyLifetimeSecs: uint32((2 * 365 * 24 * time.Hour) / time.Second),
	})
	if err != nil {
		return nil, fmt.Errorf("generate PGP keypair: %w", err)
	}
	return manager.stageEntity(entity, signer, now)
}

func (manager *PGPManager) stageEntity(entity, signer *openpgp.Entity, now time.Time) (*pgpStagedKey, error) {
	if entity == nil || entity.PrimaryKey == nil || entity.PrivateKey == nil {
		return nil, ErrPGPKeyInvalid
	}
	if signer != nil {
		for identityName := range entity.Identities {
			if err := entity.SignIdentity(identityName, signer, &packet.Config{Rand: manager.random, Time: func() time.Time { return now }, DefaultHash: crypto.SHA256}); err != nil {
				return nil, fmt.Errorf("sign rotated PGP identity: %w", err)
			}
		}
	}
	publicKey, err := serializePublicPGP(entity)
	if err != nil {
		return nil, err
	}
	privateKey, err := serializePrivatePGP(entity)
	if err != nil {
		return nil, err
	}
	encryptedPrivate, err := manager.encryptPrivateKey(privateKey)
	if err != nil {
		return nil, err
	}
	metadata := metadataFromEntity(entity, nil)
	if metadata.CreatedAt.IsZero() {
		metadata.CreatedAt = now.UTC()
	}
	return &pgpStagedKey{Fingerprint: fmt.Sprintf("%X", entity.PrimaryKey.Fingerprint), CreatedAt: metadata.CreatedAt, ExpiresAt: metadata.ExpiresAt, Public: publicKey, Private: encryptedPrivate, Entity: entity}, nil
}

func (manager *PGPManager) writeStage(stage *pgpStagedKey) error {
	if stage == nil || stage.Fingerprint == "" || len(stage.Public) == 0 || len(stage.Private) == 0 {
		return ErrPGPKeyInvalid
	}
	if err := os.MkdirAll(manager.directory, 0o700); err != nil {
		return fmt.Errorf("create PGP directory: %w", err)
	}
	if err := writePGPFile(manager.stagedPrivatePath(), stage.Private); err != nil {
		return err
	}
	if err := writePGPFile(manager.stagedPublicPath(), stage.Public); err != nil {
		_ = manager.discardStage()
		return err
	}
	return nil
}

func (stage *pgpStagedKey) metadata(rotatedAt *time.Time) PGPKeyMetadata {
	return PGPKeyMetadata{Fingerprint: stage.Fingerprint, CreatedAt: stage.CreatedAt, ExpiresAt: stage.ExpiresAt, LastRotatedAt: rotatedAt}
}

func (manager *PGPManager) activateStage(fingerprint string, retainOld bool) error {
	publicBytes, err := readPGPRegular(manager.stagedPublicPath())
	if errors.Is(err, os.ErrNotExist) {
		active, activeErr := manager.readPublicEntity()
		if activeErr == nil && fmt.Sprintf("%X", active.PrimaryKey.Fingerprint) == fingerprint {
			return nil
		}
		return ErrPGPKeyInvalid
	}
	if err != nil {
		return err
	}
	publicEntity, err := parsePublicPGPEntity(publicBytes)
	if err != nil || fmt.Sprintf("%X", publicEntity.PrimaryKey.Fingerprint) != fingerprint {
		return ErrPGPKeyInvalid
	}
	privateBytes, privateErr := readPGPRegular(manager.stagedPrivatePath())
	if errors.Is(privateErr, os.ErrNotExist) {
		active, activeErr := manager.readPrivateEntity()
		if activeErr != nil || fmt.Sprintf("%X", active.PrimaryKey.Fingerprint) != fingerprint {
			return ErrPGPKeyInvalid
		}
	} else if privateErr != nil {
		return privateErr
	} else {
		plaintext, err := manager.decryptPrivateKey(privateBytes)
		if err != nil {
			return err
		}
		privateEntity, err := parsePrivatePGPEntity(plaintext)
		if err != nil || fmt.Sprintf("%X", privateEntity.PrimaryKey.Fingerprint) != fingerprint {
			return ErrPGPKeyInvalid
		}
	}
	if retainOld {
		current, currentErr := manager.readPrivateEntity()
		if currentErr != nil {
			return currentErr
		}
		if fmt.Sprintf("%X", current.PrimaryKey.Fingerprint) != fingerprint {
			oldPrivate, err := readPGPRegular(manager.privatePath())
			if err != nil {
				return fmt.Errorf("preserve previous PGP private key: %w", err)
			}
			if err := writePGPFile(manager.oldPrivatePath(), oldPrivate); err != nil {
				return err
			}
		}
	}
	if _, err := os.Lstat(manager.stagedPrivatePath()); err == nil {
		if err := os.Rename(manager.stagedPrivatePath(), manager.privatePath()); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(manager.stagedPublicPath(), manager.publicPath()); err != nil {
		return err
	}
	return syncPGPDirectory(manager.directory)
}

func (manager *PGPManager) discardStage() error {
	var failures []error
	for _, path := range []string{manager.stagedPublicPath(), manager.stagedPrivatePath()} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, err)
		}
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	return syncPGPDirectory(manager.directory)
}

func (manager *PGPManager) removeAllKeyFiles() error {
	var failures []error
	for _, path := range []string{manager.publicPath(), manager.privatePath(), manager.oldPrivatePath(), manager.stagedPublicPath(), manager.stagedPrivatePath()} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, err)
		}
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	return syncPGPDirectory(manager.directory)
}

func (manager *PGPManager) stagedPublicPath() string {
	return filepath.Join(manager.directory, pgpStagedPublicFilename)
}

func (manager *PGPManager) stagedPrivatePath() string {
	return filepath.Join(manager.directory, pgpStagedPrivateFilename)
}

func (manager *PGPManager) oldPrivatePath() string {
	return filepath.Join(manager.directory, pgpOldPrivateFilename)
}

func metadataFromEntity(entity *openpgp.Entity, rotatedAt *time.Time) PGPKeyMetadata {
	metadata := PGPKeyMetadata{Fingerprint: fmt.Sprintf("%X", entity.PrimaryKey.Fingerprint), CreatedAt: entity.PrimaryKey.CreationTime.UTC(), LastRotatedAt: rotatedAt}
	if signature, _ := entity.PrimarySelfSignature(); signature != nil && signature.KeyLifetimeSecs != nil {
		expiresAt := signature.CreationTime.Add(time.Duration(*signature.KeyLifetimeSecs) * time.Second).UTC()
		metadata.ExpiresAt = &expiresAt
	}
	return metadata
}

func parsePublicPGPEntity(armored []byte) (*openpgp.Entity, error) {
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armored))
	if err != nil || len(entities) != 1 || entities[0].PrimaryKey == nil {
		return nil, ErrPGPKeyInvalid
	}
	return entities[0], nil
}

func parsePrivatePGPEntity(armored []byte) (*openpgp.Entity, error) {
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armored))
	if err != nil || len(entities) != 1 || entities[0].PrivateKey == nil || entities[0].PrimaryKey == nil {
		return nil, ErrPGPKeyInvalid
	}
	if err := entities[0].PrivateKey.Decrypt(nil); err != nil {
		return nil, ErrPGPKeyInvalid
	}
	return entities[0], nil
}

func decryptPGPBody(entity *openpgp.Entity, ciphertext []byte) ([]byte, error) {
	block, err := armor.Decode(bytes.NewReader(ciphertext))
	if err != nil || block.Type != openpgp.MessageType {
		return nil, ErrPGPKeyInvalid
	}
	message, err := openpgp.ReadMessage(block.Body, openpgp.EntityList{entity}, nil, nil)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(message.UnverifiedBody)
}

func syncPGPDirectory(path string) error {
	directory, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}

func (manager *PGPManager) publicPath() string {
	return filepath.Join(manager.directory, pgpPublicFilename)
}
func (manager *PGPManager) privatePath() string {
	return filepath.Join(manager.directory, pgpPrivateFilename)
}

func serializePublicPGP(entity *openpgp.Entity) ([]byte, error) {
	var output bytes.Buffer
	writer, err := armor.Encode(&output, openpgp.PublicKeyType, nil)
	if err != nil {
		return nil, err
	}
	if err := entity.Serialize(writer); err != nil {
		_ = writer.Close()
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func serializePrivatePGP(entity *openpgp.Entity) ([]byte, error) {
	var output bytes.Buffer
	writer, err := armor.Encode(&output, openpgp.PrivateKeyType, nil)
	if err != nil {
		return nil, err
	}
	if err := entity.SerializePrivate(writer, nil); err != nil {
		_ = writer.Close()
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func encryptReportPGP(recipient *openpgp.Entity, plaintext []byte) ([]byte, error) {
	var output bytes.Buffer
	writer, err := armor.Encode(&output, openpgp.MessageType, nil)
	if err != nil {
		return nil, err
	}
	cleartext, err := openpgp.Encrypt(writer, []*openpgp.Entity{recipient}, nil, nil, nil)
	if err != nil {
		_ = writer.Close()
		return nil, err
	}
	if _, err := cleartext.Write(plaintext); err != nil {
		_ = writer.Close()
		return nil, err
	}
	if err := cleartext.Close(); err != nil {
		_ = writer.Close()
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func encryptReportAES(key, plaintext []byte, random io.Reader) ([]byte, error) {
	if len(key) != pgpKeyBytes {
		return nil, errors.New("security.encryption_key must contain exactly 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(random, nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, plaintext, nil), nil
}

func decryptReportAES(key, ciphertext []byte) ([]byte, error) {
	if len(key) != pgpKeyBytes {
		return nil, errors.New("security.encryption_key must contain exactly 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < aead.NonceSize()+aead.Overhead() {
		return nil, errors.New("AES-GCM security report is truncated")
	}
	nonce, message := ciphertext[:aead.NonceSize()], ciphertext[aead.NonceSize():]
	plaintext, err := aead.Open(nil, nonce, message, nil)
	if err != nil {
		return nil, errors.New("AES-GCM security report decryption failed")
	}
	return plaintext, nil
}

func pgpEntityMatchesIdentity(entity *openpgp.Entity, expectedName, expectedEmail string) bool {
	for _, identity := range entity.Identities {
		if identity.UserId != nil && strings.TrimSpace(identity.UserId.Name) == strings.TrimSpace(expectedName) && strings.EqualFold(strings.TrimSpace(identity.UserId.Email), strings.TrimSpace(expectedEmail)) {
			return true
		}
	}
	return false
}

func writePGPFile(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".pgp-key-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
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
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}

func readPGPRegular(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("PGP key path is not a regular file")
	}
	return os.ReadFile(path)
}

func checkPGPContext(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}
