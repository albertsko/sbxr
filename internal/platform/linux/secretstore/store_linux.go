// Package secretstore accesses Secret Service without unlocking or prompting.
package secretstore

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	defaultTimeout = 5 * time.Second
	maxSecretBytes = 1 << 20

	serviceName        = "org.freedesktop.secrets"
	servicePath        = dbus.ObjectPath("/org/freedesktop/secrets")
	serviceInterface   = "org.freedesktop.Secret.Service"
	collectionIface    = "org.freedesktop.Secret.Collection"
	itemInterface      = "org.freedesktop.Secret.Item"
	sessionInterface   = "org.freedesktop.Secret.Session"
	propertiesIface    = "org.freedesktop.DBus.Properties"
	noPromptPath       = dbus.ObjectPath("/")
	encryptedAlgorithm = "dh-ietf1024-sha256-aes128-cbc-pkcs7"

	failureMissing          = "missing"
	failureLocked           = "locked"
	failureApprovalRequired = "approval_required"
	failureUnavailable      = "unavailable"
	failureTimeout          = "timeout"
	failureExists           = "exists"
	failureAmbiguous        = "ambiguous"
	failureClosed           = "closed"
)

var oakleyGroup2Prime = mustBigInt(
	"FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD1" +
		"29024E088A67CC74020BBEA63B139B22514A08798E3404DD" +
		"EF9519B3CD3A431B302B0A6DF25F14374FE1356D6D51C245" +
		"E485B576625E7EC6F44C42E9A637ED6B0BFF5CB6F406B7ED" +
		"EE386BFB5A899FA5AE9F24117C4B1FE649286651ECE65381" +
		"FFFFFFFFFFFFFFFF",
)

// Options configures a native secret store.
type Options struct {
	Namespace string
	Timeout   time.Duration
}

// Failure is a safe secret-store failure.
type Failure struct { //nolint:errname // The frozen Stage 4 API names this safe error Failure.
	Code string
}

// Error returns a static error that contains no provider data.
func (failure *Failure) Error() string {
	switch failure.Code {
	case failureMissing, failureLocked, failureApprovalRequired, failureUnavailable,
		failureTimeout, failureExists, failureAmbiguous, failureClosed:
		return "secret store: " + failure.Code
	default:
		return "secret store failure"
	}
}

// ReasonCode returns the static provider-independent reason.
func (failure *Failure) ReasonCode() string {
	return failure.Code
}

// Store accesses exact Secret Service items over an encrypted session.
type Store struct {
	mu sync.RWMutex

	namespace        string
	timeout          time.Duration
	connection       *dbus.Conn
	cancelConnection context.CancelFunc
	session          dbus.ObjectPath
	key              []byte
	closed           bool
}

type secret struct {
	Session     dbus.ObjectPath
	Parameters  []byte
	Value       []byte
	ContentType string
}

// Open connects to the authenticated user session and negotiates encryption.
func Open(ctx context.Context, opts Options) (*Store, error) {
	if err := validateOptions(opts); err != nil {
		return nil, err
	}

	timeout := opts.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}

	openCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	connectionCtx, cancelConnection := context.WithCancel(context.WithoutCancel(ctx))

	stopTimeout := context.AfterFunc(openCtx, cancelConnection)
	defer stopTimeout()

	connection, err := dbus.ConnectSessionBus(dbus.WithContext(connectionCtx))
	if err != nil {
		cancelConnection()
		return nil, contextOrFailure(openCtx, failureUnavailable)
	}

	session, key, err := openEncryptedSession(openCtx, connection)
	if err != nil {
		cancelConnection()

		_ = connection.Close()

		return nil, err
	}

	if !stopTimeout() || openCtx.Err() != nil {
		cancelConnection()

		_ = connection.Close()

		clear(key)

		return nil, contextOrFailure(openCtx, failureTimeout)
	}

	return &Store{
		mu:               sync.RWMutex{},
		namespace:        opts.Namespace,
		timeout:          timeout,
		connection:       connection,
		cancelConnection: cancelConnection,
		session:          session,
		key:              key,
		closed:           false,
	}, nil
}

// Read returns the value of one exact service and account pair.
func (store *Store) Read(
	ctx context.Context,
	service string,
	account string,
) ([]byte, error) {
	if err := validatePair(service, account); err != nil {
		return nil, err
	}

	callCtx, connection, sessionPath, key, err := store.operation(ctx)
	if err != nil {
		return nil, err
	}
	defer callCtx.cancel()
	defer clear(key)

	item, err := searchOne(callCtx.context, connection, service, account)
	if err != nil {
		return nil, err
	}

	var encoded secret

	call := connection.Object(serviceName, item).CallWithContext(
		callCtx.context,
		itemInterface+".GetSecret",
		0,
		sessionPath,
	)
	if err := call.Store(&encoded); err != nil {
		return nil, mapDBusError(callCtx.context, err)
	}

	if encoded.Session != sessionPath {
		return nil, &Failure{Code: failureUnavailable}
	}

	value, err := decryptSecret(key, encoded.Parameters, encoded.Value)
	if err != nil {
		return nil, &Failure{Code: failureUnavailable}
	}

	return value, nil
}

// Create exclusively creates one daemon-owned item.
func (store *Store) Create(
	ctx context.Context,
	service string,
	account string,
	value []byte,
) error {
	if err := store.validateOwnedPair(service, account); err != nil {
		return err
	}

	if len(value) == 0 || len(value) > maxSecretBytes {
		return errors.New("secret store value size is invalid")
	}

	callCtx, connection, sessionPath, key, err := store.operation(ctx)
	if err != nil {
		return err
	}
	defer callCtx.cancel()
	defer clear(key)

	unlocked, locked, err := search(
		callCtx.context,
		connection,
		service,
		account,
	)
	if err != nil {
		return err
	}

	if len(unlocked)+len(locked) > 1 {
		return &Failure{Code: failureAmbiguous}
	}

	if len(unlocked)+len(locked) == 1 {
		return &Failure{Code: failureExists}
	}

	collection, err := defaultCollection(callCtx.context, connection)
	if err != nil {
		return err
	}

	isLocked, err := objectLocked(
		callCtx.context,
		connection,
		collection,
		collectionIface,
	)
	if err != nil {
		return err
	}

	if isLocked {
		return &Failure{Code: failureLocked}
	}

	encoded, err := encryptSecret(sessionPath, key, value)
	if err != nil {
		return &Failure{Code: failureUnavailable}
	}

	properties := map[string]dbus.Variant{
		itemInterface + ".Label":      dbus.MakeVariant(service + " (" + account + ")"),
		itemInterface + ".Attributes": dbus.MakeVariant(attributes(service, account)),
	}

	var (
		item   dbus.ObjectPath
		prompt dbus.ObjectPath
	)

	call := connection.Object(serviceName, collection).CallWithContext(
		callCtx.context,
		collectionIface+".CreateItem",
		0,
		properties,
		encoded,
		false,
	)
	if err := call.Store(&item, &prompt); err != nil {
		return mapDBusError(callCtx.context, err)
	}

	if prompt != noPromptPath || item == noPromptPath {
		return &Failure{Code: failureApprovalRequired}
	}

	if !item.IsValid() {
		return &Failure{Code: failureUnavailable}
	}

	return nil
}

// Delete deletes one daemon-owned exact item.
func (store *Store) Delete(
	ctx context.Context,
	service string,
	account string,
) error {
	if err := store.validateOwnedPair(service, account); err != nil {
		return err
	}

	callCtx, connection, _, key, err := store.operation(ctx)
	if err != nil {
		return err
	}
	defer callCtx.cancel()
	defer clear(key)

	item, err := searchOne(callCtx.context, connection, service, account)
	if err != nil {
		return err
	}

	var prompt dbus.ObjectPath

	call := connection.Object(serviceName, item).CallWithContext(
		callCtx.context,
		itemInterface+".Delete",
		0,
	)
	if err := call.Store(&prompt); err != nil {
		return mapDBusError(callCtx.context, err)
	}

	if prompt != noPromptPath {
		return &Failure{Code: failureApprovalRequired}
	}

	return nil
}

// Check verifies that one exact item is currently readable without prompting.
func (store *Store) Check(
	ctx context.Context,
	service string,
	account string,
) error {
	value, err := store.Read(ctx, service, account)
	clear(value)

	return err
}

// Close closes the encrypted session and D-Bus connection.
func (store *Store) Close() error {
	store.mu.Lock()
	defer store.mu.Unlock()

	if store.closed {
		return nil
	}

	store.closed = true

	clear(store.key)
	defer store.cancelConnection()

	if err := store.connection.Close(); err != nil {
		return fmt.Errorf("close secret store connection: %w", err)
	}

	return nil
}

type operationContext struct {
	context context.Context
	cancel  context.CancelFunc
}

func (store *Store) operation(
	ctx context.Context,
) (
	operationContext,
	*dbus.Conn,
	dbus.ObjectPath,
	[]byte,
	error,
) {
	store.mu.RLock()
	defer store.mu.RUnlock()

	if store.closed {
		return operationContext{}, nil, "", nil, &Failure{Code: failureClosed}
	}

	callCtx, cancel := context.WithTimeout(ctx, store.timeout)

	return operationContext{context: callCtx, cancel: cancel},
		store.connection,
		store.session,
		bytes.Clone(store.key),
		nil
}

func openEncryptedSession(
	ctx context.Context,
	connection *dbus.Conn,
) (dbus.ObjectPath, []byte, error) {
	privateBytes := make([]byte, 128)
	if _, err := rand.Read(privateBytes); err != nil {
		return "", nil, &Failure{Code: failureUnavailable}
	}

	private := new(big.Int).SetBytes(privateBytes)
	private.Mod(private, new(big.Int).Sub(oakleyGroup2Prime, big.NewInt(3)))
	private.Add(private, big.NewInt(2))

	public := new(big.Int).Exp(big.NewInt(2), private, oakleyGroup2Prime)

	var (
		output      dbus.Variant
		sessionPath dbus.ObjectPath
	)

	call := connection.Object(serviceName, servicePath).CallWithContext(
		ctx,
		serviceInterface+".OpenSession",
		0,
		encryptedAlgorithm,
		dbus.MakeVariant(public.Bytes()),
	)
	if err := call.Store(&output, &sessionPath); err != nil {
		return "", nil, mapDBusError(ctx, err)
	}

	if !sessionPath.IsValid() || sessionPath == noPromptPath {
		return "", nil, &Failure{Code: failureUnavailable}
	}

	serverBytes, ok := output.Value().([]byte)
	if !ok {
		return "", nil, &Failure{Code: failureUnavailable}
	}

	serverPublic := new(big.Int).SetBytes(serverBytes)

	maximum := new(big.Int).Sub(oakleyGroup2Prime, big.NewInt(2))
	if serverPublic.Cmp(big.NewInt(2)) < 0 || serverPublic.Cmp(maximum) > 0 {
		return "", nil, &Failure{Code: failureUnavailable}
	}

	shared := new(big.Int).Exp(serverPublic, private, oakleyGroup2Prime)

	// RFC 2631 retains leading zeroes in the field-sized shared secret.
	secretBytes := shared.FillBytes(make([]byte, 128))
	defer clear(secretBytes)

	key, err := hkdf.Key(sha256.New, secretBytes, nil, "", 16)
	if err != nil {
		return "", nil, &Failure{Code: failureUnavailable}
	}

	clear(privateBytes)

	return sessionPath, key, nil
}

func searchOne(
	ctx context.Context,
	connection *dbus.Conn,
	service string,
	account string,
) (dbus.ObjectPath, error) {
	unlocked, locked, err := search(ctx, connection, service, account)
	if err != nil {
		return "", err
	}

	if len(unlocked)+len(locked) == 0 {
		return "", &Failure{Code: failureMissing}
	}

	if len(unlocked)+len(locked) > 1 {
		return "", &Failure{Code: failureAmbiguous}
	}

	if len(locked) == 1 {
		return "", &Failure{Code: failureLocked}
	}

	return unlocked[0], nil
}

func search(
	ctx context.Context,
	connection *dbus.Conn,
	service string,
	account string,
) ([]dbus.ObjectPath, []dbus.ObjectPath, error) {
	var (
		unlocked []dbus.ObjectPath
		locked   []dbus.ObjectPath
	)

	call := connection.Object(serviceName, servicePath).CallWithContext(
		ctx,
		serviceInterface+".SearchItems",
		0,
		attributes(service, account),
	)
	if err := call.Store(&unlocked, &locked); err != nil {
		return nil, nil, mapDBusError(ctx, err)
	}

	return unlocked, locked, nil
}

func defaultCollection(
	ctx context.Context,
	connection *dbus.Conn,
) (dbus.ObjectPath, error) {
	var collection dbus.ObjectPath

	call := connection.Object(serviceName, servicePath).CallWithContext(
		ctx,
		serviceInterface+".ReadAlias",
		0,
		"default",
	)
	if err := call.Store(&collection); err != nil {
		return "", mapDBusError(ctx, err)
	}

	if !collection.IsValid() || collection == noPromptPath {
		return "", &Failure{Code: failureUnavailable}
	}

	return collection, nil
}

func objectLocked(
	ctx context.Context,
	connection *dbus.Conn,
	path dbus.ObjectPath,
	iface string,
) (bool, error) {
	var value dbus.Variant

	call := connection.Object(serviceName, path).CallWithContext(
		ctx,
		propertiesIface+".Get",
		0,
		iface,
		"Locked",
	)
	if err := call.Store(&value); err != nil {
		return false, mapDBusError(ctx, err)
	}

	locked, ok := value.Value().(bool)
	if !ok {
		return false, &Failure{Code: failureUnavailable}
	}

	return locked, nil
}

func attributes(service string, account string) map[string]string {
	return map[string]string{
		"xdg:schema": "org.freedesktop.Secret.Generic",
		"service":    service,
		"account":    account,
	}
}

func encryptSecret(
	sessionPath dbus.ObjectPath,
	key []byte,
	value []byte,
) (secret, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return secret{}, fmt.Errorf("create secret cipher: %w", err)
	}

	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		return secret{}, fmt.Errorf("generate secret initialization vector: %w", err)
	}

	padding := aes.BlockSize - len(value)%aes.BlockSize
	plain := make([]byte, len(value)+padding)
	copy(plain, value)

	for index := len(value); index < len(plain); index++ {
		plain[index] = byte(padding)
	}

	encrypted := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(encrypted, plain)
	clear(plain)

	return secret{
		Session:     sessionPath,
		Parameters:  iv,
		Value:       encrypted,
		ContentType: "application/octet-stream",
	}, nil
}

func decryptSecret(key []byte, iv []byte, encrypted []byte) ([]byte, error) {
	if len(iv) != aes.BlockSize ||
		len(encrypted) == 0 ||
		len(encrypted)%aes.BlockSize != 0 ||
		len(encrypted) > maxSecretBytes+aes.BlockSize {
		return nil, errors.New("invalid encrypted secret size")
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create secret cipher: %w", err)
	}

	plain := bytes.Clone(encrypted)
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, plain)

	padding := int(plain[len(plain)-1])
	if padding == 0 || padding > aes.BlockSize || padding > len(plain) {
		clear(plain)
		return nil, errors.New("invalid secret padding")
	}

	for _, value := range plain[len(plain)-padding:] {
		if int(value) != padding {
			clear(plain)
			return nil, errors.New("invalid secret padding")
		}
	}

	value := bytes.Clone(plain[:len(plain)-padding])
	clear(plain)

	return value, nil
}

func mapDBusError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return contextOrFailure(ctx, failureTimeout)
	}

	dbusError, ok := errors.AsType[dbus.Error](err)
	if ok {
		switch dbusError.Name {
		case "org.freedesktop.Secret.Error.IsLocked":
			return &Failure{Code: failureLocked}
		case "org.freedesktop.Secret.Error.NoSuchObject":
			return &Failure{Code: failureMissing}
		case "org.freedesktop.DBus.Error.NoReply":
			return &Failure{Code: failureTimeout}
		case "org.freedesktop.DBus.Error.NameHasNoOwner",
			"org.freedesktop.DBus.Error.ServiceUnknown":
			return &Failure{Code: failureUnavailable}
		default:
			return &Failure{Code: failureUnavailable}
		}
	}

	return &Failure{Code: failureUnavailable}
}

func contextOrFailure(ctx context.Context, fallback string) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &Failure{Code: failureTimeout}
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("secret store context ended: %w", err)
	}

	return &Failure{Code: fallback}
}

func (store *Store) validateOwnedPair(service string, account string) error {
	if err := validatePair(service, account); err != nil {
		return err
	}

	if service != store.namespace && !strings.HasPrefix(service, store.namespace+".") {
		return errors.New("secret store service is outside the owned namespace")
	}

	return nil
}

func validateOptions(opts Options) error {
	if opts.Namespace == "" || len(opts.Namespace) > 255 {
		return errors.New("secret store namespace is invalid")
	}

	for _, character := range opts.Namespace {
		if character >= 'a' && character <= 'z' ||
			character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' ||
			character == '.' || character == '_' || character == '-' {
			continue
		}

		return errors.New("secret store namespace is invalid")
	}

	if opts.Timeout < 0 {
		return errors.New("secret store timeout is negative")
	}

	return nil
}

func validatePair(service string, account string) error {
	if service == "" || account == "" {
		return errors.New("secret store service and account must be nonempty")
	}

	if strings.ContainsRune(service, '\x00') || strings.ContainsRune(account, '\x00') {
		return errors.New("secret store service or account contains NUL")
	}

	return nil
}

func mustBigInt(value string) *big.Int {
	result, ok := new(big.Int).SetString(value, 16)
	if !ok {
		panic("invalid Oakley group prime")
	}

	return result
}
