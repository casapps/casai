package security

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

func newTestPGPManager(t *testing.T, directory string) *PGPManager {
	t.Helper()
	manager, err := NewPGPManager(PGPOptions{
		Directory:          directory,
		InstallationSecret: bytes.Repeat([]byte{0x31}, 32),
		EncryptionKey:      bytes.Repeat([]byte{0x72}, 32),
		IdentityName:       "casai Security",
		IdentityEmail:      "security@example.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

func TestEncryptSecurityReportUsesAESOnlyWhenProjectKeyIsAbsent(t *testing.T) {
	manager := newTestPGPManager(t, filepath.Join(t.TempDir(), "security"))
	plaintext := []byte("private vulnerability details")
	ciphertext, algorithm, err := manager.EncryptSecurityReport(context.Background(), plaintext, "")
	if err != nil || algorithm != "aes-256-gcm" {
		t.Fatalf("fallback encryption algorithm=%q err=%v", algorithm, err)
	}
	if bytes.Contains(ciphertext, plaintext) {
		t.Fatal("AES fallback ciphertext contains plaintext")
	}
	decrypted, err := manager.DecryptSecurityReport(context.Background(), ciphertext, algorithm)
	if err != nil || !bytes.Equal(decrypted, plaintext) {
		t.Fatalf("AES fallback decrypt=%q err=%v", decrypted, err)
	}
}

func TestAESFallbackDoesNotRequireAConfiguredPGPIdentity(t *testing.T) {
	manager, err := NewPGPManager(PGPOptions{
		Directory:          filepath.Join(t.TempDir(), "security"),
		InstallationSecret: bytes.Repeat([]byte{0x31}, 32),
		EncryptionKey:      bytes.Repeat([]byte{0x72}, 32),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, algorithm, err := manager.EncryptSecurityReport(context.Background(), []byte("report"), ""); err != nil || algorithm != "aes-256-gcm" {
		t.Fatalf("AES fallback algorithm=%q err=%v", algorithm, err)
	}
	if _, err := manager.Generate(context.Background()); err == nil {
		t.Fatal("PGP key generation accepted a missing identity")
	}
}

func TestProjectKeyGenerationEncryptsAndDecryptsReports(t *testing.T) {
	manager := newTestPGPManager(t, filepath.Join(t.TempDir(), "security"))
	fingerprint, err := manager.Generate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(fingerprint) != 40 || !manager.Available() {
		t.Fatalf("generated key fingerprint=%q available=%t", fingerprint, manager.Available())
	}
	info, err := os.Stat(filepath.Join(manager.directory, pgpPrivateFilename))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("private key permissions=%v", info.Mode().Perm())
	}
	plaintext := []byte("encrypted security report")
	ciphertext, algorithm, err := manager.EncryptSecurityReport(context.Background(), plaintext, "")
	if err != nil || algorithm != "pgp" {
		t.Fatalf("project encryption algorithm=%q err=%v", algorithm, err)
	}
	decrypted, err := manager.DecryptSecurityReport(context.Background(), ciphertext, algorithm)
	if err != nil || !bytes.Equal(decrypted, plaintext) {
		t.Fatalf("project decrypt=%q err=%v", decrypted, err)
	}
	if _, err := manager.ExportPublicKey(); err != nil {
		t.Fatalf("export public key: %v", err)
	}
	if _, err := manager.ExportPrivateKey(); err != nil {
		t.Fatalf("export private key: %v", err)
	}
}

func TestResearcherKeyEncryptsOnlyResearcherAcknowledgment(t *testing.T) {
	manager := newTestPGPManager(t, filepath.Join(t.TempDir(), "security"))
	if _, err := manager.Generate(context.Background()); err != nil {
		t.Fatal(err)
	}
	researcher, err := openpgp.NewEntity("Researcher", "", "researcher@example.test", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA, Curve: packet.Curve25519})
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := serializePublicPGP(researcher)
	if err != nil {
		t.Fatal(err)
	}
	plaintext := []byte("tracking ID and status URL only")
	ciphertext, algorithm, err := manager.EncryptSecurityReport(context.Background(), plaintext, string(publicKey))
	if err != nil || algorithm != "pgp" {
		t.Fatalf("researcher encryption algorithm=%q err=%v", algorithm, err)
	}
	if _, err := manager.DecryptSecurityReport(context.Background(), ciphertext, algorithm); err == nil {
		t.Fatal("researcher acknowledgment was encrypted to the project key")
	}
	armored, err := armorDecodeMessage(ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	message, err := openpgp.ReadMessage(bytes.NewReader(armored), openpgp.EntityList{researcher}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	decrypted, err := io.ReadAll(message.UnverifiedBody)
	if err != nil || !bytes.Equal(decrypted, plaintext) {
		t.Fatalf("researcher decrypt=%q err=%v", decrypted, err)
	}
}

func TestInvalidResearcherKeyDoesNotFallBackToProjectOrAES(t *testing.T) {
	manager := newTestPGPManager(t, filepath.Join(t.TempDir(), "security"))
	ciphertext, algorithm, err := manager.EncryptSecurityReport(context.Background(), []byte("payload"), "not an armored key")
	if err == nil || ciphertext != nil || algorithm != "" || !errors.Is(err, ErrPGPKeyInvalid) {
		t.Fatalf("invalid researcher key returned ciphertext=%t algorithm=%q err=%v", ciphertext != nil, algorithm, err)
	}
}

func TestInvalidProjectKeyDoesNotSilentlyUseAESFallback(t *testing.T) {
	manager := newTestPGPManager(t, filepath.Join(t.TempDir(), "security"))
	if err := os.MkdirAll(manager.directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manager.publicPath(), []byte("invalid key"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, algorithm, err := manager.EncryptSecurityReport(context.Background(), []byte("payload"), "")
	if err == nil || algorithm != "" || !errors.Is(err, ErrPGPKeyInvalid) {
		t.Fatalf("invalid project key result algorithm=%q err=%v", algorithm, err)
	}
}

func TestOrphanedPrivateKeyDoesNotSelectAESFallback(t *testing.T) {
	manager := newTestPGPManager(t, filepath.Join(t.TempDir(), "security"))
	if err := os.MkdirAll(manager.directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manager.privatePath(), []byte("private key envelope"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, algorithm, err := manager.EncryptSecurityReport(context.Background(), []byte("payload"), "")
	if err == nil || algorithm != "" || !errors.Is(err, ErrPGPKeyInvalid) {
		t.Fatalf("orphan key result algorithm=%q err=%v", algorithm, err)
	}
}

func TestMissingProjectPrivateKeyDoesNotCreateUnreadableReport(t *testing.T) {
	manager := newTestPGPManager(t, filepath.Join(t.TempDir(), "security"))
	if _, err := manager.Generate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(manager.privatePath()); err != nil {
		t.Fatal(err)
	}
	if ciphertext, algorithm, err := manager.EncryptSecurityReport(context.Background(), []byte("payload"), ""); err == nil || ciphertext != nil || algorithm != "" {
		t.Fatalf("missing private key returned ciphertext=%t algorithm=%q err=%v", ciphertext != nil, algorithm, err)
	}
}

func TestImportPrivateKeyRequiresMatchingConfiguredIdentity(t *testing.T) {
	original := newTestPGPManager(t, filepath.Join(t.TempDir(), "source"))
	if _, err := original.Generate(context.Background()); err != nil {
		t.Fatal(err)
	}
	privateKey, err := original.ExportPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	importer := newTestPGPManager(t, filepath.Join(t.TempDir(), "target"))
	fingerprint, err := importer.ImportPrivateKey(context.Background(), privateKey)
	if err != nil {
		t.Fatal(err)
	}
	originalFingerprint, err := original.Fingerprint()
	if err != nil || fingerprint != originalFingerprint {
		t.Fatalf("import fingerprint=%q original=%q err=%v", fingerprint, originalFingerprint, err)
	}
	wrongIdentity, err := NewPGPManager(PGPOptions{Directory: t.TempDir(), InstallationSecret: bytes.Repeat([]byte{1}, 32), EncryptionKey: bytes.Repeat([]byte{2}, 32), IdentityName: "Other", IdentityEmail: "other@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrongIdentity.ImportPrivateKey(context.Background(), privateKey); err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatalf("mismatched import error = %v", err)
	}
	if _, err := wrongIdentity.ImportPrivateKey(context.Background(), privateKey, true); err != nil {
		t.Fatalf("operator override of identity mismatch failed: %v", err)
	}
	sameEmailWrongName, err := NewPGPManager(PGPOptions{Directory: t.TempDir(), InstallationSecret: bytes.Repeat([]byte{1}, 32), EncryptionKey: bytes.Repeat([]byte{2}, 32), IdentityName: "Different Security", IdentityEmail: "security@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sameEmailWrongName.ImportPrivateKey(context.Background(), privateKey); err == nil {
		t.Fatal("import with a mismatched identity name was accepted")
	}
}

func armorDecodeMessage(ciphertext []byte) ([]byte, error) {
	block, err := armor.Decode(bytes.NewReader(ciphertext))
	if err != nil {
		return nil, err
	}
	if block.Type != openpgp.MessageType {
		return nil, ErrPGPKeyInvalid
	}
	return io.ReadAll(block.Body)
}

type memoryPGPMetadataStore struct {
	metadata *PGPKeyMetadata
	reports  [][]byte
	fail     bool
}

func (store *memoryPGPMetadataStore) GetPGPMetadata(context.Context) (*PGPKeyMetadata, error) {
	if store.metadata == nil {
		return nil, ErrPGPMetadataNotFound
	}
	copy := *store.metadata
	return &copy, nil
}

func (store *memoryPGPMetadataStore) PutPGPMetadata(_ context.Context, metadata PGPKeyMetadata) error {
	copy := metadata
	store.metadata = &copy
	return nil
}

func (store *memoryPGPMetadataStore) RotatePGPKey(_ context.Context, metadata PGPKeyMetadata, reencrypt func([]byte) ([]byte, error)) error {
	if store.fail {
		return errors.New("simulated transaction failure")
	}
	updated := make([][]byte, len(store.reports))
	for index, report := range store.reports {
		ciphertext, err := reencrypt(report)
		if err != nil {
			return err
		}
		updated[index] = ciphertext
	}
	copy := metadata
	store.metadata = &copy
	store.reports = updated
	return nil
}

func (store *memoryPGPMetadataStore) RevokePGPKey(_ context.Context, fingerprint string) error {
	if store.metadata == nil || store.metadata.Fingerprint != fingerprint {
		return ErrPGPMetadataNotFound
	}
	store.metadata.Revoked = true
	return nil
}

func TestPGPLifecycleGenerateRotateAndReencryptsStoredBodies(t *testing.T) {
	manager := newTestPGPManager(t, filepath.Join(t.TempDir(), "security"))
	store := &memoryPGPMetadataStore{}
	lifecycle, err := NewPGPLifecycle(manager, store)
	if err != nil {
		t.Fatal(err)
	}
	generated, err := lifecycle.Generate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if generated.Fingerprint == "" || generated.ExpiresAt == nil || !generated.ExpiresAt.After(generated.CreatedAt) {
		t.Fatalf("generated metadata = %+v", generated)
	}
	plaintext := []byte("stored vulnerability body")
	ciphertext, algorithm, err := manager.EncryptSecurityReport(context.Background(), plaintext, "")
	if err != nil || algorithm != "pgp" {
		t.Fatalf("initial encryption algorithm=%q error=%v", algorithm, err)
	}
	store.reports = [][]byte{ciphertext}
	rotated, err := lifecycle.Rotate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rotated.Fingerprint == generated.Fingerprint || rotated.LastRotatedAt == nil || store.metadata == nil || store.metadata.Fingerprint != rotated.Fingerprint {
		t.Fatalf("rotated metadata=%+v stored=%+v", rotated, store.metadata)
	}
	decrypted, err := manager.DecryptSecurityReport(context.Background(), store.reports[0], "pgp")
	if err != nil || !bytes.Equal(decrypted, plaintext) {
		t.Fatalf("rotated report decrypt=%q error=%v", decrypted, err)
	}
	if _, err := os.Stat(manager.oldPrivatePath()); err != nil {
		t.Fatalf("retired private key was not retained: %v", err)
	}
}

func TestPGPLifecycleRollsBackRotationAndRemovesUncommittedStage(t *testing.T) {
	manager := newTestPGPManager(t, filepath.Join(t.TempDir(), "security"))
	store := &memoryPGPMetadataStore{}
	lifecycle, err := NewPGPLifecycle(manager, store)
	if err != nil {
		t.Fatal(err)
	}
	generated, err := lifecycle.Generate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	store.reports = [][]byte{[]byte("invalid armored body")}
	if _, err := lifecycle.Rotate(context.Background()); err == nil {
		t.Fatal("rotation accepted an unreadable retained PGP body")
	}
	current, err := manager.Fingerprint()
	if err != nil || current != generated.Fingerprint || store.metadata.Fingerprint != generated.Fingerprint {
		t.Fatalf("failed rotation changed current=%q metadata=%+v error=%v", current, store.metadata, err)
	}
	for _, path := range []string{manager.stagedPublicPath(), manager.stagedPrivatePath()} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("uncommitted stage remains at %s: %v", path, err)
		}
	}
}

func TestPGPLifecycleRecoversCommittedAndDiscardsUncommittedStages(t *testing.T) {
	manager := newTestPGPManager(t, filepath.Join(t.TempDir(), "security"))
	store := &memoryPGPMetadataStore{}
	lifecycle, err := NewPGPLifecycle(manager, store)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := lifecycle.Generate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	stage, err := manager.stageGeneratedKey(time.Now().UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.writeStage(stage); err != nil {
		t.Fatal(err)
	}
	rotatedAt := time.Now().UTC()
	committed := stage.metadata(&rotatedAt)
	store.metadata = &committed
	if err := lifecycle.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if current, err := manager.Fingerprint(); err != nil || current != stage.Fingerprint || current == initial.Fingerprint {
		t.Fatalf("committed recovery fingerprint=%q initial=%q error=%v", current, initial.Fingerprint, err)
	}
	precommit, err := manager.stageGeneratedKey(time.Now().UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.writeStage(precommit); err != nil {
		t.Fatal(err)
	}
	if err := lifecycle.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(manager.stagedPublicPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("uncommitted stage was not discarded: %v", err)
	}
}

func TestPGPLifecycleRecoveryPreservesRetiredKeyAfterPartialActivation(t *testing.T) {
	manager := newTestPGPManager(t, filepath.Join(t.TempDir(), "security"))
	store := &memoryPGPMetadataStore{}
	lifecycle, err := NewPGPLifecycle(manager, store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lifecycle.Generate(context.Background()); err != nil {
		t.Fatal(err)
	}
	oldPrivate, err := os.ReadFile(manager.privatePath())
	if err != nil {
		t.Fatal(err)
	}
	stage, err := manager.stageGeneratedKey(time.Now().UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.writeStage(stage); err != nil {
		t.Fatal(err)
	}
	rotatedAt := time.Now().UTC()
	metadata := stage.metadata(&rotatedAt)
	store.metadata = &metadata
	if err := writePGPFile(manager.oldPrivatePath(), oldPrivate); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(manager.stagedPrivatePath(), manager.privatePath()); err != nil {
		t.Fatal(err)
	}
	if err := lifecycle.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	retiredPrivate, err := os.ReadFile(manager.oldPrivatePath())
	if err != nil || !bytes.Equal(retiredPrivate, oldPrivate) {
		t.Fatalf("retired key was overwritten during recovery: equal=%t error=%v", bytes.Equal(retiredPrivate, oldPrivate), err)
	}
	if current, err := manager.Fingerprint(); err != nil || current != stage.Fingerprint {
		t.Fatalf("recovered fingerprint=%q target=%q error=%v", current, stage.Fingerprint, err)
	}
}

func TestPGPLifecycleAdoptsAndRevokesMetadataAndFiles(t *testing.T) {
	manager := newTestPGPManager(t, filepath.Join(t.TempDir(), "security"))
	if _, err := manager.Generate(context.Background()); err != nil {
		t.Fatal(err)
	}
	store := &memoryPGPMetadataStore{}
	lifecycle, err := NewPGPLifecycle(manager, store)
	if err != nil {
		t.Fatal(err)
	}
	if err := lifecycle.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.metadata == nil || store.metadata.Fingerprint == "" {
		t.Fatalf("startup adoption did not create metadata: %+v", store.metadata)
	}
	if err := lifecycle.Delete(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.metadata == nil || !store.metadata.Revoked || manager.Available() {
		t.Fatalf("delete state metadata=%+v available=%t", store.metadata, manager.Available())
	}
	if err := lifecycle.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPGPPrivateKeyRetentionExpiresAfterThirtyDays(t *testing.T) {
	manager := newTestPGPManager(t, filepath.Join(t.TempDir(), "security"))
	if err := os.MkdirAll(manager.directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manager.oldPrivatePath(), []byte("wrapped retired key"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-31 * 24 * time.Hour)
	if err := os.Chtimes(manager.oldPrivatePath(), old, old); err != nil {
		t.Fatal(err)
	}
	removed, err := manager.RemoveExpiredOldPrivateKey(time.Now())
	if err != nil || !removed {
		t.Fatalf("expired key removed=%t error=%v", removed, err)
	}
}
