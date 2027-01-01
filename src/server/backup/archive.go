package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	archiveMagic      = "BKUP1"
	archiveMemoryKiB  = 65536
	archiveIterations = 3
	archiveParallel   = 4
	archiveMaxFiles   = 1_000_000
	archiveMaxPath    = 4096
)

type FileSource struct {
	Path string
	Name string
}

type FileEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	MTime  int64  `json:"mtime"`
	SHA256 string `json:"sha256"`
}

type Manifest struct {
	Version      string      `json:"version"`
	CreatedAt    string      `json:"created_at"`
	CreatedBy    string      `json:"created_by"`
	AppVersion   string      `json:"app_version"`
	Contents     []string    `json:"contents"`
	SourceDriver string      `json:"source_driver"`
	Encrypted    bool        `json:"encrypted"`
	Encryption   string      `json:"encryption_method,omitempty"`
	Type         string      `json:"type"`
	SnapshotAt   string      `json:"snapshot_at"`
	Files        []FileEntry `json:"files"`
	SHA256       string      `json:"sha256"`
	BaseBackup   string      `json:"base_backup,omitempty"`
	BaseSHA256   string      `json:"base_sha256,omitempty"`
	Deleted      []string    `json:"deleted,omitempty"`
}

type VerifyLimits struct {
	MaxArchiveSize  int64
	MaxExpandedSize int64
	MaxFiles        int
	MaxPathLength   int
}

func CreateFull(directory *Directory, filename, appVersion, sourceDriver string, snapshot time.Time, files []FileSource, password []byte) (Manifest, error) {
	return createArchive(directory, filename, appVersion, sourceDriver, snapshot, "full", "", "", nil, files, password)
}

func CreateIncremental(directory *Directory, filename, appVersion, sourceDriver string, snapshot time.Time, baseName string, baseArchive []byte, files []FileSource, password []byte) (Manifest, error) {
	baseManifest, err := VerifyArchive(bytes.NewReader(baseArchive), password, VerifyLimits{})
	if err != nil {
		return Manifest{}, fmt.Errorf("verify incremental base: %w", err)
	}
	if baseManifest.Type != "full" || filepath.Base(baseName) != baseName || baseName == "" {
		return Manifest{}, errors.New("incremental backup requires a valid full base archive")
	}
	baseFiles := make(map[string]FileEntry, len(baseManifest.Files))
	for _, file := range baseManifest.Files {
		baseFiles[file.Path] = file
	}
	changed := make([]FileSource, 0, len(files))
	current := make(map[string]bool, len(files))
	for _, source := range files {
		name, err := cleanArchivePath(source.Name)
		if err != nil {
			return Manifest{}, err
		}
		info, err := os.Lstat(source.Path)
		if err != nil {
			return Manifest{}, fmt.Errorf("stat incremental source %s: %w", source.Path, err)
		}
		if !info.Mode().IsRegular() {
			return Manifest{}, fmt.Errorf("incremental source %s is not a regular file", source.Path)
		}
		content, err := os.ReadFile(source.Path)
		if err != nil {
			return Manifest{}, fmt.Errorf("read incremental source %s: %w", source.Path, err)
		}
		digest := sha256.Sum256(content)
		current[name] = true
		base, exists := baseFiles[name]
		if !exists || base.Size != int64(len(content)) || base.MTime != info.ModTime().Unix() || base.SHA256 != hex.EncodeToString(digest[:]) {
			changed = append(changed, source)
		}
	}
	deleted := make([]string, 0)
	for name := range baseFiles {
		if !current[name] {
			deleted = append(deleted, name)
		}
	}
	sort.Strings(deleted)
	return createArchive(directory, filename, appVersion, sourceDriver, snapshot, "incremental", baseName, baseManifest.SHA256, deleted, changed, password)
}

func createArchive(directory *Directory, filename, appVersion, sourceDriver string, snapshot time.Time, archiveType, baseName, baseSHA string, deleted []string, files []FileSource, password []byte) (Manifest, error) {
	manifest := Manifest{
		Version: "1.0.0", CreatedAt: snapshot.UTC().Format(time.RFC3339), CreatedBy: "casai",
		AppVersion: appVersion, SourceDriver: sourceDriver, Type: archiveType, BaseBackup: baseName, BaseSHA256: baseSHA, Deleted: deleted,
		SnapshotAt: snapshot.UTC().Format(time.RFC3339), Contents: make([]string, 0, len(files)),
	}
	var payload bytes.Buffer
	gzipWriter := gzip.NewWriter(&payload)
	tarWriter := tar.NewWriter(gzipWriter)
	seen := make(map[string]struct{}, len(files))
	for _, source := range files {
		name, err := cleanArchivePath(source.Name)
		if err != nil {
			_ = tarWriter.Close()
			_ = gzipWriter.Close()
			return Manifest{}, err
		}
		if name == "manifest.json" {
			return Manifest{}, errors.New("manifest.json is reserved")
		}
		if _, exists := seen[name]; exists {
			return Manifest{}, fmt.Errorf("duplicate backup path %q", name)
		}
		seen[name] = struct{}{}
		info, err := os.Lstat(source.Path)
		if err != nil {
			return Manifest{}, fmt.Errorf("stat backup source %s: %w", source.Path, err)
		}
		if !info.Mode().IsRegular() {
			return Manifest{}, fmt.Errorf("backup source %s is not a regular file", source.Path)
		}
		input, err := os.Open(source.Path)
		if err != nil {
			return Manifest{}, fmt.Errorf("open backup source %s: %w", source.Path, err)
		}
		content, readErr := io.ReadAll(input)
		closeErr := input.Close()
		if readErr != nil {
			return Manifest{}, fmt.Errorf("read backup source %s: %w", source.Path, readErr)
		}
		if closeErr != nil {
			return Manifest{}, fmt.Errorf("close backup source %s: %w", source.Path, closeErr)
		}
		digest := sha256.Sum256(content)
		entry := FileEntry{Path: name, Size: int64(len(content)), MTime: info.ModTime().Unix(), SHA256: hex.EncodeToString(digest[:])}
		manifest.Files = append(manifest.Files, entry)
		manifest.Contents = append(manifest.Contents, name)
		header := &tar.Header{Name: name, Mode: int64(info.Mode().Perm()), Size: int64(len(content)), ModTime: info.ModTime().UTC(), Typeflag: tar.TypeReg, Format: tar.FormatPAX}
		if err := tarWriter.WriteHeader(header); err != nil {
			return Manifest{}, fmt.Errorf("write backup header %s: %w", name, err)
		}
		if _, err := tarWriter.Write(content); err != nil {
			return Manifest{}, fmt.Errorf("write backup content %s: %w", name, err)
		}
	}
	sort.Slice(manifest.Files, func(i, j int) bool { return manifest.Files[i].Path < manifest.Files[j].Path })
	sort.Strings(manifest.Contents)
	manifest.SHA256 = checksumManifestFiles(manifest.Files)
	manifest.Encrypted = len(password) > 0
	if manifest.Encrypted {
		manifest.Encryption = "AES-256-GCM"
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return Manifest{}, fmt.Errorf("encode backup manifest: %w", err)
	}
	if err := tarWriter.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0600, Size: int64(len(manifestBytes)), Typeflag: tar.TypeReg, Format: tar.FormatPAX}); err != nil {
		return Manifest{}, fmt.Errorf("write backup manifest header: %w", err)
	}
	if _, err := tarWriter.Write(manifestBytes); err != nil {
		return Manifest{}, fmt.Errorf("write backup manifest: %w", err)
	}
	if err := tarWriter.Close(); err != nil {
		return Manifest{}, fmt.Errorf("finish backup tar: %w", err)
	}
	if err := gzipWriter.Close(); err != nil {
		return Manifest{}, fmt.Errorf("finish backup gzip: %w", err)
	}
	archive := payload.Bytes()
	if manifest.Encrypted {
		archive, err = encryptArchiveWithBase(archive, password, baseName)
		if err != nil {
			return Manifest{}, err
		}
	}
	if directory == nil {
		return Manifest{}, ErrDirectoryUnavailable
	}
	writeArchive := func(writer io.Writer) error {
		_, err := writer.Write(archive)
		return err
	}
	verifyArchive := func(reader io.Reader) error {
		verified, err := VerifyArchive(reader, password, VerifyLimits{})
		if err != nil {
			return err
		}
		if verified.SHA256 != manifest.SHA256 {
			return errors.New("manifest checksum changed")
		}
		return nil
	}
	var writeErr error
	if archiveType == "incremental" {
		writeErr = directory.ReplaceVerifiedAtomic(filename, writeArchive, verifyArchive)
	} else {
		writeErr = directory.WriteVerifiedAtomic(filename, writeArchive, verifyArchive)
	}
	if writeErr != nil {
		return Manifest{}, writeErr
	}
	return manifest, nil
}

func VerifyArchive(reader io.Reader, password []byte, limits VerifyLimits) (Manifest, error) {
	archiveLimit := limits.MaxArchiveSize
	if archiveLimit <= 0 {
		archiveLimit = 20 << 30
	}
	archive, err := io.ReadAll(io.LimitReader(reader, archiveLimit+1))
	if err != nil {
		return Manifest{}, fmt.Errorf("read backup archive: %w", err)
	}
	if int64(len(archive)) > archiveLimit {
		return Manifest{}, errors.New("ERR_RESTORE_LIMIT: archive size exceeds limit")
	}
	encrypted := bytes.HasPrefix(archive, []byte(archiveMagic))
	baseName := ""
	if encrypted {
		baseName, err = EncryptedBaseName(archive)
		if err != nil {
			return Manifest{}, err
		}
		archive, err = decryptArchive(archive, password)
		if err != nil {
			return Manifest{}, err
		}
	} else if len(password) > 0 {
		return Manifest{}, errors.New("backup is not encrypted")
	}
	compressed, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return Manifest{}, fmt.Errorf("invalid backup format: %w", err)
	}
	defer func() { _ = compressed.Close() }()
	tarReader := tar.NewReader(compressed)
	maxFiles := limits.MaxFiles
	if maxFiles <= 0 {
		maxFiles = archiveMaxFiles
	}
	maxPath := limits.MaxPathLength
	if maxPath <= 0 {
		maxPath = archiveMaxPath
	}
	maxExpanded := limits.MaxExpandedSize
	if maxExpanded <= 0 {
		maxExpanded = 50 << 30
	}
	entries := make(map[string][]byte)
	var expanded int64
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Manifest{}, fmt.Errorf("invalid backup format: %w", err)
		}
		name, err := cleanArchivePath(header.Name)
		if err != nil || len(name) > maxPath || header.Typeflag != tar.TypeReg {
			return Manifest{}, errors.New("ERR_RESTORE_LIMIT: invalid or unsafe archive entry")
		}
		if len(entries) >= maxFiles {
			return Manifest{}, errors.New("ERR_RESTORE_LIMIT: archive file count exceeds limit")
		}
		if _, exists := entries[name]; exists {
			return Manifest{}, fmt.Errorf("invalid manifest: duplicate archive path %q", name)
		}
		if header.Size < 0 || expanded > maxExpanded-header.Size {
			return Manifest{}, errors.New("ERR_RESTORE_LIMIT: expanded archive size exceeds limit")
		}
		content, err := io.ReadAll(io.LimitReader(tarReader, header.Size+1))
		if err != nil || int64(len(content)) != header.Size {
			return Manifest{}, fmt.Errorf("read archive entry %s: invalid size", name)
		}
		expanded += header.Size
		entries[name] = content
	}
	manifestBytes, exists := entries["manifest.json"]
	if !exists {
		return Manifest{}, errors.New("invalid manifest: manifest.json is missing")
	}
	var manifest Manifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("invalid manifest: %w", err)
	}
	if manifest.Type != "full" && manifest.Type != "incremental" || manifest.SnapshotAt == "" || manifest.Version == "" {
		return Manifest{}, errors.New("invalid manifest: required fields are missing")
	}
	if manifest.Type == "incremental" && (manifest.BaseBackup == "" || manifest.BaseSHA256 == "") || manifest.Type == "full" && (manifest.BaseBackup != "" || manifest.BaseSHA256 != "") {
		return Manifest{}, errors.New("invalid manifest: base metadata does not match archive type")
	}
	if encrypted && baseName != manifest.BaseBackup {
		return Manifest{}, errors.New("invalid manifest: encrypted header base does not match manifest")
	}
	if manifest.Encrypted != encrypted || manifest.Encrypted && manifest.Encryption != "AES-256-GCM" {
		return Manifest{}, errors.New("invalid manifest: encryption metadata does not match archive")
	}
	if manifest.SHA256 != checksumManifestFiles(manifest.Files) {
		return Manifest{}, errors.New("backup corrupted: manifest checksum mismatch")
	}
	if len(manifest.Files)+1 != len(entries) {
		return Manifest{}, errors.New("invalid manifest: file list does not match archive")
	}
	contents := append([]string(nil), manifest.Contents...)
	sort.Strings(contents)
	if len(contents) != len(manifest.Files) {
		return Manifest{}, errors.New("invalid manifest: contents do not match file list")
	}
	for _, entry := range manifest.Files {
		if _, err := cleanArchivePath(entry.Path); err != nil {
			return Manifest{}, errors.New("invalid manifest: unsafe file path")
		}
		content, exists := entries[entry.Path]
		if !exists || int64(len(content)) != entry.Size {
			return Manifest{}, fmt.Errorf("backup corrupted: missing or wrong-sized file %s", entry.Path)
		}
		digest := sha256.Sum256(content)
		if hex.EncodeToString(digest[:]) != entry.SHA256 {
			return Manifest{}, fmt.Errorf("backup corrupted: checksum mismatch for %s", entry.Path)
		}
	}
	for index, entry := range manifest.Files {
		if contents[index] != entry.Path {
			return Manifest{}, errors.New("invalid manifest: contents do not match file list")
		}
	}
	return manifest, nil
}

func cleanArchivePath(name string) (string, error) {
	if name == "" || strings.Contains(name, "\\") || strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("invalid backup path %q", name)
	}
	for _, component := range strings.Split(name, "/") {
		if component == ".." || component == "" {
			return "", fmt.Errorf("invalid backup path %q", name)
		}
	}
	clean := path.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.ContainsRune(clean, 0) {
		return "", fmt.Errorf("invalid backup path %q", name)
	}
	return clean, nil
}

func checksumManifestFiles(files []FileEntry) string {
	ordered := append([]FileEntry(nil), files...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Path < ordered[j].Path })
	hash := sha256.New()
	for _, file := range ordered {
		_, _ = fmt.Fprintf(hash, "%s  %s\n", file.SHA256, file.Path)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func encryptArchive(plain, password []byte) ([]byte, error) {
	return encryptArchiveWithBase(plain, password, "")
}

func encryptArchiveWithBase(plain, password []byte, baseName string) ([]byte, error) {
	if len(baseName) > 255 || strings.ContainsAny(baseName, `/\\`) {
		return nil, errors.New("invalid incremental base filename")
	}
	salt := make([]byte, 16)
	nonce := make([]byte, 12)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("generate backup salt: %w", err)
	}
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generate backup nonce: %w", err)
	}
	key := argon2.IDKey(password, salt, archiveIterations, archiveMemoryKiB, archiveParallel, 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	keyIDHash := hmac.New(sha256.New, key)
	_, _ = keyIDHash.Write([]byte("key-id"))
	keyID := hex.EncodeToString(keyIDHash.Sum(nil)[:4])
	header := make([]byte, 55+len(baseName))
	copy(header, archiveMagic)
	copy(header[5:21], salt)
	binary.BigEndian.PutUint32(header[21:25], archiveMemoryKiB)
	binary.BigEndian.PutUint32(header[25:29], archiveIterations)
	binary.BigEndian.PutUint32(header[29:33], archiveParallel)
	copy(header[33:45], nonce)
	copy(header[45:53], keyID)
	binary.BigEndian.PutUint16(header[53:55], uint16(len(baseName)))
	copy(header[55:], baseName)
	return append(header, gcm.Seal(nil, nonce, plain, header)...), nil
}

func EncryptedBaseName(archive []byte) (string, error) {
	if len(archive) < 55 || string(archive[:5]) != archiveMagic {
		return "", errors.New("invalid encrypted archive header")
	}
	baseLength := int(binary.BigEndian.Uint16(archive[53:55]))
	if baseLength > 255 || len(archive) < 55+baseLength {
		return "", errors.New("invalid encrypted archive header")
	}
	name := string(archive[55 : 55+baseLength])
	if baseLength > 0 && (filepath.Base(name) != name || strings.ContainsAny(name, `/\\`)) {
		return "", errors.New("invalid encrypted base filename")
	}
	return name, nil
}

// PasswordMatches reports whether password derives the key identified by an
// encrypted archive header, without decrypting or trusting its manifest.
func PasswordMatches(archive, password []byte) (bool, error) {
	if len(archive) < 55 || string(archive[:5]) != archiveMagic {
		return false, errors.New("invalid encrypted archive header")
	}
	memory := binary.BigEndian.Uint32(archive[21:25])
	iterations := binary.BigEndian.Uint32(archive[25:29])
	parallel := binary.BigEndian.Uint32(archive[29:33])
	baseLength := int(binary.BigEndian.Uint16(archive[53:55]))
	if memory < 8192 || memory > 1048576 || iterations < 1 || iterations > 10 || parallel < 1 || parallel > 16 || memory < 8*parallel || baseLength > 255 || len(archive) < 55+baseLength {
		return false, errors.New("invalid encrypted archive parameters")
	}
	key := argon2.IDKey(password, archive[5:21], iterations, memory, uint8(parallel), 32)
	keyIDHash := hmac.New(sha256.New, key)
	_, _ = keyIDHash.Write([]byte("key-id"))
	return hmac.Equal([]byte(hex.EncodeToString(keyIDHash.Sum(nil)[:4])), archive[45:53]), nil
}

func decryptArchive(archive, password []byte) ([]byte, error) {
	if len(archive) < 55 || string(archive[:5]) != archiveMagic {
		return nil, errors.New("invalid encrypted archive header")
	}
	baseLength := int(binary.BigEndian.Uint16(archive[53:55]))
	if baseLength > 255 || len(archive) < 55+baseLength {
		return nil, errors.New("invalid encrypted archive header")
	}
	memory := binary.BigEndian.Uint32(archive[21:25])
	iterations := binary.BigEndian.Uint32(archive[25:29])
	parallel := binary.BigEndian.Uint32(archive[29:33])
	if memory < 8192 || memory > 1048576 || iterations < 1 || iterations > 10 || parallel < 1 || parallel > 16 || memory < 8*parallel {
		return nil, errors.New("invalid encrypted archive parameters")
	}
	key := argon2.IDKey(password, archive[5:21], iterations, memory, uint8(parallel), 32)
	keyIDHash := hmac.New(sha256.New, key)
	_, _ = keyIDHash.Write([]byte("key-id"))
	if !hmac.Equal([]byte(hex.EncodeToString(keyIDHash.Sum(nil)[:4])), archive[45:53]) {
		return nil, errors.New("invalid backup password")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, archive[33:45], archive[55+baseLength:], archive[:55+baseLength])
	if err != nil {
		return nil, errors.New("invalid backup password or corrupted encrypted archive")
	}
	return plain, nil
}

func IsArchivePathWithin(root, name string) bool {
	clean, err := cleanArchivePath(name)
	if err != nil {
		return false
	}
	joined := filepath.Join(root, filepath.FromSlash(clean))
	relative, err := filepath.Rel(root, joined)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func ArchiveBaseName(archive []byte) (string, error) {
	if bytes.HasPrefix(archive, []byte(archiveMagic)) {
		return EncryptedBaseName(archive)
	}
	compressed, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return "", fmt.Errorf("invalid backup format: %w", err)
	}
	defer func() { _ = compressed.Close() }()
	tarReader := tar.NewReader(compressed)
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if header.Name != "manifest.json" {
			continue
		}
		var manifest Manifest
		if err := json.NewDecoder(io.LimitReader(tarReader, header.Size)).Decode(&manifest); err != nil {
			return "", err
		}
		if manifest.BaseBackup != "" && filepath.Base(manifest.BaseBackup) != manifest.BaseBackup {
			return "", errors.New("invalid incremental base filename")
		}
		return manifest.BaseBackup, nil
	}
}

func ExtractVerified(reader io.Reader, password []byte, destination string, limits VerifyLimits) (Manifest, error) {
	archiveLimit := limits.MaxArchiveSize
	if archiveLimit <= 0 {
		archiveLimit = 20 << 30
	}
	archive, err := io.ReadAll(io.LimitReader(reader, archiveLimit+1))
	if err != nil {
		return Manifest{}, fmt.Errorf("read backup archive: %w", err)
	}
	manifest, err := VerifyArchive(bytes.NewReader(archive), password, limits)
	if err != nil {
		return Manifest{}, err
	}
	root, err := OpenDirectory(destination)
	if err != nil {
		return Manifest{}, fmt.Errorf("restore staging directory: %w", err)
	}
	entries, err := os.ReadDir(root.path)
	if err != nil {
		return Manifest{}, err
	}
	if len(entries) != 0 {
		return Manifest{}, errors.New("restore staging directory is not empty")
	}
	plain := archive
	if bytes.HasPrefix(archive, []byte(archiveMagic)) {
		plain, err = decryptArchive(archive, password)
		if err != nil {
			return Manifest{}, err
		}
	}
	compressed, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		return Manifest{}, fmt.Errorf("invalid backup format: %w", err)
	}
	defer func() { _ = compressed.Close() }()
	tarReader := tar.NewReader(compressed)
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Manifest{}, err
		}
		if header.Name == "manifest.json" {
			continue
		}
		name, err := cleanArchivePath(header.Name)
		if err != nil || !IsArchivePathWithin(root.path, name) {
			return Manifest{}, errors.New("unsafe archive path")
		}
		target := filepath.Join(root.path, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return Manifest{}, fmt.Errorf("create restore staging path: %w", err)
		}
		output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, os.FileMode(header.Mode)&0700|0600)
		if err != nil {
			return Manifest{}, fmt.Errorf("create restore staging file %s: %w", name, err)
		}
		_, copyErr := io.CopyN(output, tarReader, header.Size)
		closeErr := output.Close()
		if copyErr != nil {
			return Manifest{}, fmt.Errorf("write restore staging file %s: %w", name, copyErr)
		}
		if closeErr != nil {
			return Manifest{}, fmt.Errorf("close restore staging file %s: %w", name, closeErr)
		}
	}
	return manifest, nil
}

func RestoreIncremental(baseReader, incrementalReader io.Reader, baseName string, password []byte, destination string, limits VerifyLimits) (Manifest, error) {
	baseBytes, err := readLimited(baseReader, limits.MaxArchiveSize)
	if err != nil {
		return Manifest{}, err
	}
	incrementalBytes, err := readLimited(incrementalReader, limits.MaxArchiveSize)
	if err != nil {
		return Manifest{}, err
	}
	baseManifest, err := VerifyArchive(bytes.NewReader(baseBytes), password, limits)
	if err != nil {
		return Manifest{}, err
	}
	incrementalManifest, err := VerifyArchive(bytes.NewReader(incrementalBytes), password, limits)
	if err != nil {
		return Manifest{}, err
	}
	if baseManifest.Type != "full" || incrementalManifest.Type != "incremental" || incrementalManifest.BaseBackup != baseName || incrementalManifest.BaseSHA256 != baseManifest.SHA256 {
		return Manifest{}, errors.New("ERR_BASE_CORRUPT: incremental base does not match manifest")
	}
	maxFiles := limits.MaxFiles
	if maxFiles <= 0 {
		maxFiles = archiveMaxFiles
	}
	maxExpanded := limits.MaxExpandedSize
	if maxExpanded <= 0 {
		maxExpanded = 50 << 30
	}
	_, expandedErr := totalExpandedSize(maxExpanded, baseManifest.Files, incrementalManifest.Files)
	tooManyFiles := len(baseManifest.Files) > maxFiles || len(incrementalManifest.Files) > maxFiles-len(baseManifest.Files)
	if expandedErr != nil || tooManyFiles {
		return Manifest{}, errors.New("ERR_RESTORE_LIMIT: combined incremental expansion exceeds limit")
	}
	root, err := OpenDirectory(destination)
	if err != nil {
		return Manifest{}, err
	}
	entries, err := os.ReadDir(root.path)
	if err != nil || len(entries) != 0 {
		return Manifest{}, errors.New("restore staging directory must exist and be empty")
	}
	if _, err := ExtractVerified(bytes.NewReader(baseBytes), password, root.path, limits); err != nil {
		return Manifest{}, err
	}
	if err := overlayArchive(incrementalBytes, password, root.path); err != nil {
		return Manifest{}, err
	}
	for _, deleted := range incrementalManifest.Deleted {
		name, err := cleanArchivePath(deleted)
		if err != nil || !IsArchivePathWithin(root.path, name) {
			return Manifest{}, errors.New("invalid incremental deleted path")
		}
		if err := os.Remove(filepath.Join(root.path, filepath.FromSlash(name))); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Manifest{}, fmt.Errorf("remove deleted restore path %s: %w", name, err)
		}
	}
	return incrementalManifest, nil
}

func totalExpandedSize(limit int64, files ...[]FileEntry) (int64, error) {
	var total int64
	for _, group := range files {
		for _, entry := range group {
			if entry.Size < 0 || entry.Size > limit || total > limit-entry.Size {
				return 0, errors.New("expanded size exceeds limit")
			}
			total += entry.Size
		}
	}
	return total, nil
}

func readLimited(reader io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		limit = 20 << 30
	}
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("ERR_RESTORE_LIMIT: archive size exceeds limit")
	}
	return data, nil
}

func overlayArchive(archive, password []byte, destination string) error {
	plain := archive
	var err error
	if bytes.HasPrefix(archive, []byte(archiveMagic)) {
		plain, err = decryptArchive(archive, password)
		if err != nil {
			return err
		}
	}
	compressed, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		return err
	}
	defer func() { _ = compressed.Close() }()
	tarReader := tar.NewReader(compressed)
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if header.Name == "manifest.json" {
			continue
		}
		name, err := cleanArchivePath(header.Name)
		if err != nil || !IsArchivePathWithin(destination, name) || header.Typeflag != tar.TypeReg {
			return errors.New("unsafe incremental archive path")
		}
		target := filepath.Join(destination, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		output, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(header.Mode)&0700|0600)
		if err != nil {
			return err
		}
		_, copyErr := io.CopyN(output, tarReader, header.Size)
		closeErr := output.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
}
