// Package trust prepares and tracks public CA bundles mounted into Docker containers.
package trust

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"
)

const (
	containerMountPath = "/run/sbxr"
	stateFileName      = "state.json"

	// Public trust directories and files must be usable by non-root container processes.
	publicDirectoryMode fs.FileMode = 0o755
	publicFileMode      fs.FileMode = 0o444
)

var publicFileNames = []string{"ca.pem", "ca-bundle.pem"}

var imageRootCandidates = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ssl/ca-bundle.pem",
	"/etc/pki/tls/cacert.pem",
	"/etc/ssl/cert.pem",
}

// ErrStaleSnapshot reports a trust generation older than the manager's durable state.
var ErrStaleSnapshot = errors.New("trust snapshot generation is stale")

// Snapshot is one public CA generation and its effective default injection preference.
type Snapshot struct {
	Generation uint64
	CAPEM      []byte
	Inject     bool
}

// Image is immutable Docker image metadata needed for request rewriting.
type Image struct {
	ID  string
	Env []string
}

// Options configures public trust preparation.
type Options struct {
	StateDir   string
	MozillaPEM []byte
	Inspect    func(context.Context, string) (Image, error)
	Roots      func(context.Context, string, []string) ([]byte, bool, error)
}

// Prepared is a rewritten ContainerCreate request and its pending transaction token.
type Prepared struct {
	Token string
	Body  []byte
}

// Report describes public trust injected into one container.
type Report struct {
	ContainerID string
	Generation  uint64
	Injected    []string
	Skipped     map[string]string
}

// Manager serializes ContainerCreate preparation with public CA updates.
type Manager struct {
	lifecycle chan struct{}
	mu        sync.Mutex

	stateDir   string
	mozillaPEM []byte
	inspect    func(context.Context, string) (Image, error)
	roots      func(context.Context, string, []string) ([]byte, bool, error)

	generation  uint64
	caHash      string
	snapshot    Snapshot
	hasSnapshot bool
	pending     map[string]bundleRecord
	containers  map[string]bundleRecord
	closed      bool
}

type bundleRecord struct {
	Token      string            `json:"token"`
	Generation uint64            `json:"generation"`
	Injected   []string          `json:"injected"`
	Skipped    map[string]string `json:"skipped"`
}

type diskState struct {
	Generation uint64                  `json:"generation"`
	CAHash     string                  `json:"ca_hash"`
	Pending    map[string]bundleRecord `json:"pending"`
	Containers map[string]bundleRecord `json:"containers"`
}

// New opens or creates public trust state.
func New(options Options) (*Manager, error) {
	if options.StateDir == "" {
		return nil, errors.New("trust manager needs a state directory")
	}

	if options.Inspect == nil {
		return nil, errors.New("trust manager needs image inspection")
	}

	if options.Roots == nil {
		return nil, errors.New("trust manager needs image-root extraction")
	}

	if err := validateCertificateBundle(options.MozillaPEM); err != nil {
		return nil, fmt.Errorf("validate Mozilla roots: %w", err)
	}

	stateDir, err := filepath.Abs(options.StateDir)
	if err != nil {
		return nil, fmt.Errorf("resolve trust state directory: %w", err)
	}

	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, fmt.Errorf("create trust state directory: %w", err)
	}

	manager := &Manager{
		mu:          sync.Mutex{},
		lifecycle:   make(chan struct{}, 1),
		stateDir:    stateDir,
		mozillaPEM:  slices.Clone(options.MozillaPEM),
		inspect:     options.Inspect,
		roots:       options.Roots,
		generation:  0,
		caHash:      "",
		snapshot:    Snapshot{},
		hasSnapshot: false,
		pending:     make(map[string]bundleRecord),
		containers:  make(map[string]bundleRecord),
		closed:      false,
	}
	if err := manager.load(); err != nil {
		return nil, err
	}

	if err := manager.removeOrphanBundles(); err != nil {
		return nil, err
	}

	return manager, nil
}

// Update publishes one public generation to every stable container mount directory.
func (manager *Manager) Update(ctx context.Context, snapshot Snapshot) ([]string, error) {
	if snapshot.Generation == 0 {
		return nil, errors.New("trust snapshot generation must be positive")
	}

	if err := validateCertificateBundle(snapshot.CAPEM); err != nil {
		return nil, fmt.Errorf("validate VM CA: %w", err)
	}

	snapshot.CAPEM = slices.Clone(snapshot.CAPEM)
	hash := certificateHash(snapshot.CAPEM)

	manager.mu.Lock()
	defer manager.mu.Unlock()

	if manager.closed {
		return nil, errors.New("trust manager is closed")
	}

	if snapshot.Generation < manager.generation {
		return nil, ErrStaleSnapshot
	}

	if snapshot.Generation == manager.generation && manager.caHash != "" && hash != manager.caHash {
		return nil, errors.New("trust snapshot changed CA without changing generation")
	}

	if snapshot.Generation > manager.generation {
		if err := manager.stageGeneration(ctx, snapshot); err != nil {
			return nil, err
		}

		if err := manager.activateGeneration(snapshot.Generation); err != nil {
			return nil, err
		}

		for token, record := range manager.pending {
			record.Generation = snapshot.Generation
			manager.pending[token] = record
		}

		for containerID, record := range manager.containers {
			record.Generation = snapshot.Generation
			manager.containers[containerID] = record
		}
	}

	manager.generation = snapshot.Generation
	manager.caHash = hash
	manager.snapshot = snapshot
	manager.hasSnapshot = true

	if err := manager.persist(); err != nil {
		return nil, err
	}

	affected := make([]string, 0, len(manager.containers))
	for containerID := range manager.containers {
		affected = append(affected, containerID)
	}

	slices.Sort(affected)

	return affected, nil
}

// HasSnapshot reports whether container creation has an active trust snapshot.
func (manager *Manager) HasSnapshot() bool {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	return !manager.closed && manager.hasSnapshot
}

// Prepare rewrites one ContainerCreate request and prepares its public bundle.
func (manager *Manager) Prepare(ctx context.Context, createJSON []byte) (Prepared, error) {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	if manager.closed {
		return Prepared{}, errors.New("trust manager is closed")
	}

	if !manager.hasSnapshot {
		return Prepared{}, errors.New("trust snapshot is unavailable")
	}

	document, err := decodeCreateDocument(createJSON)
	if err != nil {
		return Prepared{}, err
	}

	image, err := manager.inspect(ctx, document.imageReference())
	if err != nil {
		return Prepared{}, fmt.Errorf("inspect ContainerCreate image: %w", err)
	}

	if image.ID == "" {
		return Prepared{}, errors.New("docker image inspection returned no immutable ID")
	}

	document.pinImage(image.ID)

	inject, err := document.injectEnabled(manager.snapshot.Inject)
	if err != nil {
		return Prepared{}, err
	}

	if !inject {
		body, err := document.marshal()
		if err != nil {
			return Prepared{}, err
		}

		return Prepared{Token: "", Body: body}, nil
	}

	roots, found, err := manager.roots(ctx, image.ID, slices.Clone(imageRootCandidates))
	if err != nil {
		return Prepared{}, fmt.Errorf("extract image trust roots: %w", err)
	}

	if !found {
		roots = slices.Clone(manager.mozillaPEM)
	}

	if err := validateCertificateBundle(roots); err != nil {
		return Prepared{}, fmt.Errorf("validate image trust roots: %w", err)
	}

	token, err := newToken()
	if err != nil {
		return Prepared{}, err
	}

	bundlePath := manager.bundlePath(token)

	record, err := document.injectTrust(bundlePath, image.Env, manager.snapshot.Generation)
	if err != nil {
		return Prepared{}, err
	}

	record.Token = token

	body, err := document.marshal()
	if err != nil {
		return Prepared{}, err
	}

	if err := manager.createBundle(token, roots, manager.snapshot); err != nil {
		return Prepared{}, err
	}

	manager.pending[token] = record
	if err := manager.persist(); err != nil {
		delete(manager.pending, token)

		_ = os.RemoveAll(bundlePath)

		return Prepared{}, err
	}

	return Prepared{Token: token, Body: body}, nil
}

// Commit assigns a prepared bundle to the returned Docker container ID.
func (manager *Manager) Commit(_ context.Context, token, containerID string) error {
	if token == "" {
		return nil
	}

	if containerID == "" {
		return errors.New("commit trust bundle needs a container ID")
	}

	manager.mu.Lock()
	defer manager.mu.Unlock()

	if manager.closed {
		return errors.New("trust manager is closed")
	}

	record, ok := manager.pending[token]
	if !ok {
		return errors.New("prepared trust bundle does not exist")
	}

	if _, exists := manager.containers[containerID]; exists {
		return errors.New("container already has a trust bundle")
	}

	delete(manager.pending, token)
	manager.containers[containerID] = record

	return manager.persist()
}

// Abort removes a prepared bundle that definitely did not create a container.
func (manager *Manager) Abort(_ context.Context, token string) error {
	if token == "" {
		return nil
	}

	manager.mu.Lock()
	defer manager.mu.Unlock()

	if manager.closed {
		return errors.New("trust manager is closed")
	}

	if _, ok := manager.pending[token]; !ok {
		return nil
	}

	delete(manager.pending, token)

	if err := manager.persist(); err != nil {
		return err
	}

	return removeBundle(manager.bundlePath(token))
}

// Remove deletes one container's public bundle and metadata.
func (manager *Manager) Remove(_ context.Context, containerID string) error {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	if manager.closed {
		return errors.New("trust manager is closed")
	}

	record, ok := manager.containers[containerID]
	if !ok {
		return nil
	}

	delete(manager.containers, containerID)

	if err := manager.persist(); err != nil {
		return err
	}

	return removeBundle(manager.bundlePath(record.Token))
}

// LockContainerLifecycle excludes mount reconciliation and other container mutations through commit or abort.
// Keep it separate from mu: Prepare, Commit, and CA rotation take the state lock themselves.
func (manager *Manager) LockContainerLifecycle(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("start container lifecycle: %w", err)
	}

	select {
	case manager.lifecycle <- struct{}{}:
		return func() { <-manager.lifecycle }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for container lifecycle: %w", ctx.Err())
	}
}

// Reconcile locks before obtaining the engine inventory, not just before applying it.
func (manager *Manager) Reconcile(
	ctx context.Context,
	inventory func(context.Context) (map[string][]string, error),
) error {
	unlock, err := manager.LockContainerLifecycle(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	mounts, err := inventory(ctx)
	if err != nil {
		return err
	}

	manager.mu.Lock()
	defer manager.mu.Unlock()

	if manager.closed {
		return errors.New("trust manager is closed")
	}

	liveBundles := make(map[string][]string)

	for containerID, sources := range mounts {
		for _, source := range sources {
			liveBundles[filepath.Clean(source)] = append(liveBundles[filepath.Clean(source)], containerID)
		}
	}

	var removeTokens []string

	for token, record := range manager.pending {
		containerIDs := liveBundles[manager.bundlePath(token)]
		switch len(containerIDs) {
		case 0:
			delete(manager.pending, token)
			removeTokens = append(removeTokens, token)
		case 1:
			delete(manager.pending, token)
			manager.containers[containerIDs[0]] = record
		default:
			return errors.New("prepared trust bundle is mounted by multiple containers")
		}
	}

	for containerID, record := range manager.containers {
		if slices.Contains(liveBundles[manager.bundlePath(record.Token)], containerID) {
			continue
		}

		delete(manager.containers, containerID)

		removeTokens = append(removeTokens, record.Token)
	}

	if err := manager.persist(); err != nil {
		return err
	}

	for _, token := range removeTokens {
		if err := removeBundle(manager.bundlePath(token)); err != nil {
			return err
		}
	}

	return nil
}

// Report returns public trust metadata for one container.
func (manager *Manager) Report(containerID string) (Report, error) {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	if manager.closed {
		return Report{}, errors.New("trust manager is closed")
	}

	record, ok := manager.containers[containerID]
	if !ok {
		return Report{}, errors.New("container trust report does not exist")
	}

	return Report{
		ContainerID: containerID,
		Generation:  record.Generation,
		Injected:    slices.Clone(record.Injected),
		Skipped:     maps.Clone(record.Skipped),
	}, nil
}

// Close prevents new trust operations while leaving persistent bundles intact.
func (manager *Manager) Close() error {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	manager.closed = true

	return nil
}

func (manager *Manager) bundlePath(token string) string {
	return filepath.Join(manager.stateDir, "bundles", token)
}

func (manager *Manager) createBundle(token string, roots []byte, snapshot Snapshot) error {
	bundlePath := manager.bundlePath(token)

	// Public trust files must be traversable by non-root container processes.
	if err := os.MkdirAll(filepath.Join(bundlePath, "generations"), 0o755); err != nil { // #nosec G301
		return fmt.Errorf("create container trust directory: %w", err)
	}

	// The guest proxy umask must not narrow the modes of the public mount.
	for _, path := range []string{bundlePath, filepath.Join(bundlePath, "generations")} {
		if err := setPublicMode(path, publicDirectoryMode); err != nil {
			_ = os.RemoveAll(bundlePath)

			return err
		}
	}

	if err := os.WriteFile(filepath.Join(bundlePath, "roots.pem"), roots, 0o600); err != nil {
		_ = os.RemoveAll(bundlePath)

		return fmt.Errorf("write image trust roots: %w", err)
	}

	if err := writeGeneration(bundlePath, roots, snapshot); err != nil {
		_ = os.RemoveAll(bundlePath)

		return err
	}

	for _, name := range publicFileNames {
		if err := os.Symlink(filepath.Join("current", name), filepath.Join(bundlePath, name)); err != nil {
			_ = os.RemoveAll(bundlePath)

			return fmt.Errorf("link container trust file: %w", err)
		}
	}

	return switchGeneration(bundlePath, snapshot.Generation)
}

func (manager *Manager) stageGeneration(ctx context.Context, snapshot Snapshot) error {
	for _, record := range manager.allRecords() {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("stage trust generation: %w", err)
		}

		bundlePath := manager.bundlePath(record.Token)

		roots, err := os.ReadFile(filepath.Join(bundlePath, "roots.pem"))
		if err != nil {
			return fmt.Errorf("read stored image roots: %w", err)
		}

		if err := writeGeneration(bundlePath, roots, snapshot); err != nil {
			return err
		}
	}

	return nil
}

func (manager *Manager) activateGeneration(generation uint64) error {
	for _, record := range manager.allRecords() {
		if err := switchGeneration(manager.bundlePath(record.Token), generation); err != nil {
			return err
		}
	}

	return nil
}

func (manager *Manager) allRecords() []bundleRecord {
	records := make([]bundleRecord, 0, len(manager.pending)+len(manager.containers))
	for _, record := range manager.pending {
		records = append(records, record)
	}

	for _, record := range manager.containers {
		records = append(records, record)
	}

	return records
}

func writeGeneration(bundlePath string, roots []byte, snapshot Snapshot) error {
	generationPath := filepath.Join(bundlePath, "generations", strconv.FormatUint(snapshot.Generation, 10))
	if err := os.RemoveAll(generationPath); err != nil {
		return fmt.Errorf("replace staged trust generation: %w", err)
	}

	// Public trust files must be traversable by non-root container processes.
	if err := os.MkdirAll(generationPath, 0o755); err != nil { // #nosec G301
		return fmt.Errorf("create staged trust generation: %w", err)
	}

	caPEM := withTrailingNewline(snapshot.CAPEM)
	bundle := append(withTrailingNewline(roots), caPEM...)

	// These files contain only public certificates and must be readable by non-root processes.
	if err := os.WriteFile(filepath.Join(generationPath, "ca.pem"), caPEM, 0o444); err != nil { // #nosec G306
		return fmt.Errorf("write container CA: %w", err)
	}

	// generationPath contains only a decimal generation under a manager-generated token.
	// #nosec G306,G703
	if err := os.WriteFile(
		filepath.Join(generationPath, "ca-bundle.pem"),
		bundle,
		0o444,
	); err != nil {
		return fmt.Errorf("write container CA bundle: %w", err)
	}

	return setGenerationModes(generationPath)
}

// setGenerationModes sets the modes of one generation directory and its public files.
func setGenerationModes(generationPath string) error {
	return setGenerationModesAllowMissing(generationPath, false)
}

// setGenerationModesAllowMissing optionally skips missing files of a generation that an interrupted rotation left
// incomplete. The next rotation to that generation removes and rewrites it.
func setGenerationModesAllowMissing(generationPath string, allowMissing bool) error {
	if err := setPublicMode(generationPath, publicDirectoryMode); err != nil {
		return err
	}

	for _, name := range publicFileNames {
		err := setPublicMode(filepath.Join(generationPath, name), publicFileMode)
		if allowMissing && errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return err
		}
	}

	return nil
}

// repairBundleModes restores public modes on a bundle created under a narrowing umask.
func repairBundleModes(bundlePath string) error {
	generationsPath := filepath.Join(bundlePath, "generations")
	for _, path := range []string{bundlePath, generationsPath} {
		if err := setPublicMode(path, publicDirectoryMode); err != nil {
			return err
		}
	}

	entries, err := os.ReadDir(generationsPath)
	if err != nil {
		return fmt.Errorf("list trust generations: %w", err)
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		if err := setGenerationModesAllowMissing(filepath.Join(generationsPath, entry.Name()), true); err != nil {
			return err
		}
	}

	return nil
}

// setPublicMode sets mode on a manager-created regular file or directory. It opens the path with O_NOFOLLOW and
// changes the open descriptor, so a symlink in the final component is refused rather than followed.
func setPublicMode(path string, mode fs.FileMode) error {
	// The path is inside the root-only trust state directory and holds only public certificates.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // #nosec G304
	if err != nil {
		return fmt.Errorf("open container trust path: %w", err)
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect container trust path: %w", err)
	}

	if !info.Mode().IsRegular() && !info.IsDir() {
		return fmt.Errorf("container trust path %s is not a regular file or directory", filepath.Base(path))
	}

	if info.Mode().Perm() == mode {
		return nil
	}

	if err := file.Chmod(mode); err != nil {
		return fmt.Errorf("set container trust mode: %w", err)
	}

	return nil
}

func switchGeneration(bundlePath string, generation uint64) error {
	currentPath := filepath.Join(bundlePath, "current")
	temporaryPath := filepath.Join(bundlePath, ".current")
	_ = os.Remove(temporaryPath)

	target := filepath.Join("generations", strconv.FormatUint(generation, 10))
	if err := os.Symlink(target, temporaryPath); err != nil {
		return fmt.Errorf("stage active trust generation: %w", err)
	}

	if err := os.Rename(temporaryPath, currentPath); err != nil {
		_ = os.Remove(temporaryPath)

		return fmt.Errorf("publish active trust generation: %w", err)
	}

	return nil
}

func removeBundle(path string) error {
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("remove container trust bundle: %w", err)
	}

	return nil
}

func (manager *Manager) load() error {
	data, err := os.ReadFile(filepath.Join(manager.stateDir, stateFileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read trust state: %w", err)
	}

	var state diskState
	if err := json.Unmarshal(data, &state, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("decode trust state: %w", err)
	}

	if state.Pending == nil {
		state.Pending = make(map[string]bundleRecord)
	}

	if state.Containers == nil {
		state.Containers = make(map[string]bundleRecord)
	}

	manager.generation = state.Generation
	manager.caHash = state.CAHash
	manager.pending = state.Pending
	manager.containers = state.Containers

	return nil
}

func (manager *Manager) persist() error {
	state := diskState{
		Generation: manager.generation,
		CAHash:     manager.caHash,
		Pending:    manager.pending,
		Containers: manager.containers,
	}

	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode trust state: %w", err)
	}

	data = append(data, '\n')

	path := filepath.Join(manager.stateDir, stateFileName)

	temporary, err := os.CreateTemp(manager.stateDir, ".state-")
	if err != nil {
		return fmt.Errorf("create temporary trust state: %w", err)
	}

	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()

	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()

		return fmt.Errorf("secure temporary trust state: %w", err)
	}

	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()

		return fmt.Errorf("write temporary trust state: %w", err)
	}

	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()

		return fmt.Errorf("sync temporary trust state: %w", err)
	}

	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close temporary trust state: %w", err)
	}

	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("publish trust state: %w", err)
	}

	return nil
}

// removeOrphanBundles removes bundles without a record and repairs the modes of live bundles.
func (manager *Manager) removeOrphanBundles() error {
	bundlesPath := filepath.Join(manager.stateDir, "bundles")
	// Bundle directories become read-only mounts used by non-root container processes.
	if err := os.MkdirAll(bundlesPath, 0o755); err != nil { // #nosec G301
		return fmt.Errorf("create trust bundles directory: %w", err)
	}

	entries, err := os.ReadDir(bundlesPath)
	if err != nil {
		return fmt.Errorf("list trust bundles: %w", err)
	}

	live := make(map[string]struct{}, len(manager.pending)+len(manager.containers))
	for _, record := range manager.allRecords() {
		live[record.Token] = struct{}{}
	}

	for _, entry := range entries {
		if _, ok := live[entry.Name()]; ok {
			// Bundles persist across guest restarts, including bundles written before modes were explicit.
			if err := repairBundleModes(filepath.Join(bundlesPath, entry.Name())); err != nil {
				return fmt.Errorf("repair trust bundle modes: %w", err)
			}

			continue
		}

		if err := os.RemoveAll(filepath.Join(bundlesPath, entry.Name())); err != nil {
			return fmt.Errorf("remove orphan trust bundle: %w", err)
		}
	}

	return nil
}

func newToken() (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("create trust transaction token: %w", err)
	}

	return hex.EncodeToString(random[:]), nil
}

func certificateHash(certificate []byte) string {
	sum := sha256.Sum256(certificate)

	return hex.EncodeToString(sum[:])
}

func withTrailingNewline(data []byte) []byte {
	output := slices.Clone(data)
	if !bytes.HasSuffix(output, []byte("\n")) {
		output = append(output, '\n')
	}

	return output
}
