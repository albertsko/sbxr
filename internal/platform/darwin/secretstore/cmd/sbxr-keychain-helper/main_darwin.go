package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	coreFoundationPath = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation"
	securityPath       = "/System/Library/Frameworks/Security.framework/Security"
	cfStringUTF8       = uint32(0x08000100)
	maxRequestBytes    = 1 << 20

	errSecSuccess               = int32(0)
	errSecAuthFailed            = int32(-25293)
	errSecNoAccessForItem       = int32(-25243)
	errSecInvalidOwnerEdit      = int32(-25244)
	errSecDuplicateItem         = int32(-25299)
	errSecItemNotFound          = int32(-25300)
	errSecInteractionNotAllowed = int32(-25308)
	errSecInteractionRequired   = int32(-25315)
	secUnlockStateStatus        = uint32(1)

	codeMissing          = "missing"
	codeLocked           = "locked"
	codeApprovalRequired = "approval_required"
	codeUnavailable      = "unavailable"
	codeExists           = "exists"
)

var helperBuildMarker = "source-v1"

type request struct {
	Operation    string `json:"operation"`
	KeychainPath string `json:"keychain_path,omitempty"`
	Service      string `json:"service"`
	Account      string `json:"account"`
	Value        []byte `json:"value,omitempty"`
}

type response struct {
	Code  string `json:"code,omitempty"`
	Value []byte `json:"value,omitempty"`
}

type nativeAPI struct {
	coreFoundation uintptr
	security       uintptr

	cfArrayCreate                func(uintptr, *uintptr, int64, uintptr) uintptr
	cfDataCreate                 func(uintptr, *byte, int64) uintptr
	cfDataGetBytePtr             func(uintptr) *byte
	cfDataGetLength              func(uintptr) int64
	cfDictionaryCreateMutable    func(uintptr, int64, uintptr, uintptr) uintptr
	cfDictionaryGetValue         func(uintptr, uintptr) uintptr
	cfDictionarySetValue         func(uintptr, uintptr, uintptr)
	cfRelease                    func(uintptr)
	cfStringCreateWithCString    func(uintptr, string, uint32) uintptr
	copyMemory                   func(*uintptr, uintptr, uintptr) uintptr
	secItemAdd                   func(uintptr, *uintptr) int32
	secItemCopyMatching          func(uintptr, *uintptr) int32
	secItemDelete                func(uintptr) int32
	secKeychainCopyDefault       func(*uintptr) int32
	secKeychainGetStatus         func(uintptr, *uint32) int32
	secKeychainOpen              func(string, *uintptr) int32
	secSetUserInteractionAllowed func(uint8) int32
}

func main() {
	result := run()
	encoder := json.NewEncoder(os.Stdout)
	_ = encoder.Encode(result)
}

func run() response {
	if helperBuildMarker == "" {
		return failureResponse(codeUnavailable)
	}

	data, err := io.ReadAll(io.LimitReader(os.Stdin, maxRequestBytes+1))
	if err != nil || len(data) > maxRequestBytes {
		return failureResponse(codeUnavailable)
	}

	var command request
	if err := json.Unmarshal(data, &command); err != nil {
		return failureResponse(codeUnavailable)
	}

	if command.Service == "" || command.Account == "" {
		return failureResponse(codeUnavailable)
	}

	api, err := openNativeAPI()
	if err != nil {
		return failureResponse(codeUnavailable)
	}
	defer func() {
		_ = api.close()
	}()

	if status := api.secSetUserInteractionAllowed(0); status != errSecSuccess {
		return failureResponse(codeUnavailable)
	}

	keychain, unlocked, code := api.openKeychain(command.KeychainPath)
	if code != "" {
		return failureResponse(code)
	}
	defer api.cfRelease(keychain)

	switch command.Operation {
	case "read":
		value, code := api.read(keychain, unlocked, command.Service, command.Account)
		return response{Code: code, Value: value}
	case "check":
		_, code := api.read(keychain, unlocked, command.Service, command.Account)
		return failureResponse(code)
	case "create":
		code := api.create(
			keychain,
			unlocked,
			command.Service,
			command.Account,
			command.Value,
		)

		return failureResponse(code)
	case "delete":
		code := api.delete(keychain, unlocked, command.Service, command.Account)
		return failureResponse(code)
	default:
		return failureResponse(codeUnavailable)
	}
}

func failureResponse(code string) response {
	return response{Code: code, Value: nil}
}

func openNativeAPI() (*nativeAPI, error) {
	coreFoundation, err := purego.Dlopen(
		coreFoundationPath,
		purego.RTLD_NOW|purego.RTLD_LOCAL,
	)
	if err != nil {
		return nil, fmt.Errorf("load CoreFoundation: %w", err)
	}

	security, err := purego.Dlopen(securityPath, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		_ = purego.Dlclose(coreFoundation)
		return nil, fmt.Errorf("load Security framework: %w", err)
	}

	api := new(nativeAPI)
	api.coreFoundation = coreFoundation
	api.security = security

	bindings := []struct {
		handle uintptr
		name   string
		target any
	}{
		{coreFoundation, "CFArrayCreate", &api.cfArrayCreate},
		{coreFoundation, "CFDataCreate", &api.cfDataCreate},
		{coreFoundation, "CFDataGetBytePtr", &api.cfDataGetBytePtr},
		{coreFoundation, "CFDataGetLength", &api.cfDataGetLength},
		{
			coreFoundation,
			"CFDictionaryCreateMutable",
			&api.cfDictionaryCreateMutable,
		},
		{coreFoundation, "CFDictionarySetValue", &api.cfDictionarySetValue},
		{coreFoundation, "CFDictionaryGetValue", &api.cfDictionaryGetValue},
		{coreFoundation, "CFRelease", &api.cfRelease},
		{
			coreFoundation,
			"CFStringCreateWithCString",
			&api.cfStringCreateWithCString,
		},
		{purego.RTLD_DEFAULT, "memcpy", &api.copyMemory},
		{security, "SecItemAdd", &api.secItemAdd},
		{security, "SecItemCopyMatching", &api.secItemCopyMatching},
		{security, "SecItemDelete", &api.secItemDelete},
		{security, "SecKeychainCopyDefault", &api.secKeychainCopyDefault},
		{security, "SecKeychainGetStatus", &api.secKeychainGetStatus},
		{security, "SecKeychainOpen", &api.secKeychainOpen},
		{
			security,
			"SecKeychainSetUserInteractionAllowed",
			&api.secSetUserInteractionAllowed,
		},
	}
	for _, binding := range bindings {
		address, err := purego.Dlsym(binding.handle, binding.name)
		if err != nil {
			_ = api.close()
			return nil, fmt.Errorf("load native symbol %s: %w", binding.name, err)
		}

		purego.RegisterFunc(binding.target, address)
	}

	return api, nil
}

func (api *nativeAPI) close() error {
	return errors.Join(
		purego.Dlclose(api.security),
		purego.Dlclose(api.coreFoundation),
	)
}

func (api *nativeAPI) openKeychain(path string) (uintptr, bool, string) {
	var keychain uintptr

	var status int32
	if path == "" {
		status = api.secKeychainCopyDefault(&keychain)
	} else {
		status = api.secKeychainOpen(path, &keychain)
	}

	if status != errSecSuccess || keychain == 0 {
		return 0, false, codeUnavailable
	}

	var keychainStatus uint32

	status = api.secKeychainGetStatus(keychain, &keychainStatus)
	if status != errSecSuccess {
		api.cfRelease(keychain)
		return 0, false, codeUnavailable
	}

	return keychain, keychainStatus&secUnlockStateStatus != 0, ""
}

func (api *nativeAPI) read(
	keychain uintptr,
	unlocked bool,
	service string,
	account string,
) ([]byte, string) {
	if !unlocked {
		return nil, codeLocked
	}

	query, release, ok := api.query(keychain, service, account)
	if !ok {
		return nil, codeUnavailable
	}
	defer release()

	api.cfDictionarySetValue(
		query,
		api.constant(api.security, "kSecReturnData"),
		api.constant(api.coreFoundation, "kCFBooleanTrue"),
	)
	api.cfDictionarySetValue(
		query,
		api.constant(api.security, "kSecMatchLimit"),
		api.constant(api.security, "kSecMatchLimitOne"),
	)

	var result uintptr

	status := api.secItemCopyMatching(query, &result)
	if status != errSecSuccess {
		return nil, mapStatus(status, unlocked)
	}

	if result == 0 {
		return nil, codeUnavailable
	}
	defer api.cfRelease(result)

	length := api.cfDataGetLength(result)
	if length < 0 || length > maxRequestBytes {
		return nil, codeUnavailable
	}

	if length == 0 {
		return []byte{}, ""
	}

	value := unsafe.Slice(api.cfDataGetBytePtr(result), length)

	return bytes.Clone(value), ""
}

func (api *nativeAPI) create(
	keychain uintptr,
	unlocked bool,
	service string,
	account string,
	value []byte,
) string {
	if !unlocked {
		return codeLocked
	}

	if len(value) == 0 || len(value) > maxRequestBytes {
		return codeUnavailable
	}

	serviceRef := api.makeString(service)

	accountRef := api.makeString(account)
	if serviceRef == 0 || accountRef == 0 {
		releaseNonzero(api, serviceRef, accountRef)
		return codeUnavailable
	}
	defer releaseNonzero(api, serviceRef, accountRef)

	dataRef := api.cfDataCreate(0, &value[0], int64(len(value)))
	if dataRef == 0 {
		return codeUnavailable
	}
	defer api.cfRelease(dataRef)

	attributes := api.cfDictionaryCreateMutable(0, 0, 0, 0)
	if attributes == 0 {
		return codeUnavailable
	}
	defer api.cfRelease(attributes)

	api.cfDictionarySetValue(
		attributes,
		api.constant(api.security, "kSecClass"),
		api.constant(api.security, "kSecClassGenericPassword"),
	)
	api.cfDictionarySetValue(
		attributes,
		api.constant(api.security, "kSecAttrService"),
		serviceRef,
	)
	api.cfDictionarySetValue(
		attributes,
		api.constant(api.security, "kSecAttrAccount"),
		accountRef,
	)
	api.cfDictionarySetValue(
		attributes,
		api.constant(api.security, "kSecValueData"),
		dataRef,
	)
	api.cfDictionarySetValue(
		attributes,
		api.constant(api.security, "kSecUseKeychain"),
		keychain,
	)
	api.cfDictionarySetValue(
		attributes,
		api.constant(api.security, "kSecUseAuthenticationUI"),
		api.constant(api.security, "kSecUseAuthenticationUIFail"),
	)
	api.cfDictionarySetValue(
		attributes,
		api.constant(api.security, "kSecAttrSynchronizable"),
		api.constant(api.coreFoundation, "kCFBooleanFalse"),
	)

	status := api.secItemAdd(attributes, nil)

	return mapStatus(status, unlocked)
}

func (api *nativeAPI) delete(
	keychain uintptr,
	unlocked bool,
	service string,
	account string,
) string {
	if !unlocked {
		return codeLocked
	}

	query, release, ok := api.query(keychain, service, account)
	if !ok {
		return codeUnavailable
	}
	defer release()

	// A legacy keychain can allow deletion even when the helper cannot read the item.
	// Authorize a data read, then restrict deletion to that exact item reference.
	result, code := api.authorizedItem(keychain, unlocked, service, account)
	if code != "" {
		return code
	}
	defer api.cfRelease(result)

	item := api.cfDictionaryGetValue(result, api.constant(api.security, "kSecValueRef"))

	data := api.cfDictionaryGetValue(result, api.constant(api.security, "kSecValueData"))
	if item == 0 || data == 0 {
		return codeUnavailable
	}

	items := api.cfArrayCreate(0, &item, 1, 0)
	if items == 0 {
		return codeUnavailable
	}
	defer api.cfRelease(items)

	api.cfDictionarySetValue(query, api.constant(api.security, "kSecMatchItemList"), items)

	status := api.secItemDelete(query)

	return mapStatus(status, unlocked)
}

func (api *nativeAPI) authorizedItem(keychain uintptr, unlocked bool, service, account string) (uintptr, string) {
	query, release, ok := api.query(keychain, service, account)
	if !ok {
		return 0, codeUnavailable
	}
	defer release()

	yes := api.constant(api.coreFoundation, "kCFBooleanTrue")
	api.cfDictionarySetValue(query, api.constant(api.security, "kSecReturnData"), yes)
	api.cfDictionarySetValue(query, api.constant(api.security, "kSecReturnRef"), yes)

	var result uintptr
	if status := api.secItemCopyMatching(query, &result); status != errSecSuccess {
		return 0, mapStatus(status, unlocked)
	}

	if result == 0 {
		return 0, codeUnavailable
	}

	return result, ""
}

func (api *nativeAPI) query(
	keychain uintptr,
	service string,
	account string,
) (uintptr, func(), bool) {
	serviceRef := api.makeString(service)

	accountRef := api.makeString(account)
	if serviceRef == 0 || accountRef == 0 {
		releaseNonzero(api, serviceRef, accountRef)
		return 0, func() {}, false
	}

	searchList := api.cfArrayCreate(0, &keychain, 1, 0)
	if searchList == 0 {
		releaseNonzero(api, serviceRef, accountRef)
		return 0, func() {}, false
	}

	query := api.cfDictionaryCreateMutable(0, 0, 0, 0)
	if query == 0 {
		releaseNonzero(api, serviceRef, accountRef, searchList)
		return 0, func() {}, false
	}

	api.cfDictionarySetValue(
		query,
		api.constant(api.security, "kSecClass"),
		api.constant(api.security, "kSecClassGenericPassword"),
	)
	api.cfDictionarySetValue(
		query,
		api.constant(api.security, "kSecAttrService"),
		serviceRef,
	)
	api.cfDictionarySetValue(
		query,
		api.constant(api.security, "kSecAttrAccount"),
		accountRef,
	)
	api.cfDictionarySetValue(
		query,
		api.constant(api.security, "kSecUseAuthenticationUI"),
		api.constant(api.security, "kSecUseAuthenticationUIFail"),
	)
	api.cfDictionarySetValue(
		query,
		api.constant(api.security, "kSecMatchSearchList"),
		searchList,
	)

	release := func() {
		releaseNonzero(api, query, searchList, accountRef, serviceRef)
	}

	return query, release, true
}

func (api *nativeAPI) makeString(value string) uintptr {
	return api.cfStringCreateWithCString(0, value, cfStringUTF8)
}

func (api *nativeAPI) constant(handle uintptr, name string) uintptr {
	address, err := purego.Dlsym(handle, name)
	if err != nil {
		return 0
	}

	var value uintptr
	api.copyMemory(&value, address, unsafe.Sizeof(value))

	return value
}

func releaseNonzero(api *nativeAPI, values ...uintptr) {
	for _, value := range values {
		if value != 0 {
			api.cfRelease(value)
		}
	}
}

func mapStatus(status int32, unlocked bool) string {
	switch status {
	case errSecSuccess:
		return ""
	case errSecItemNotFound:
		return codeMissing
	case errSecDuplicateItem:
		return codeExists
	case errSecAuthFailed, errSecNoAccessForItem, errSecInvalidOwnerEdit,
		errSecInteractionNotAllowed, errSecInteractionRequired:
		if !unlocked {
			return codeLocked
		}

		return codeApprovalRequired
	default:
		return codeUnavailable
	}
}
