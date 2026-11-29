// Package dnsconfig reads and watches the macOS resolver configuration.
package dnsconfig

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	coreFoundationPath      = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation"
	systemConfigurationPath = "/System/Library/Frameworks/SystemConfiguration.framework/SystemConfiguration"
	globalDNSKey            = "State:/Network/Global/DNS"
	serviceDNSPattern       = "State:/Network/Service/[^/]+/DNS"
	storeName               = "com.github.albertsko.sbxr.dnsconfig"
	cfStringEncodingUTF8    = uint32(0x08000100)
	cfNumberSInt32Type      = int64(3)
	dnsPort                 = 53
	resolverPollInterval    = 500 * time.Millisecond
)

// Scope maps domain suffixes to DNS servers. Lower Order wins for equal suffixes.
type Scope struct {
	Domains []string
	Servers []netip.AddrPort
	Order   int32
}

// Config is the physical host's DNS server configuration.
type Config struct {
	Default []netip.AddrPort
	Scoped  []Scope
}

// Read reads DNS state from SCDynamicStore.
func Read(ctx context.Context) (Config, error) {
	if err := ctx.Err(); err != nil {
		return Config{}, fmt.Errorf("read DNS configuration: %w", err)
	}

	return readDynamicStore()
}

// Watch calls onChange when effective DNS state or read availability changes.
// The callback must return promptly.
func Watch(ctx context.Context, onChange func()) error {
	if onChange == nil {
		return errors.New("DNS configuration change callback is nil")
	}

	previous, err := Read(ctx)
	if err != nil && ctx.Err() != nil {
		return err
	}

	ticker := time.NewTicker(resolverPollInterval)
	defer ticker.Stop()

	available := err == nil
	if !available {
		onChange()
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			current, err := Read(ctx)
			if err != nil {
				if available {
					available = false

					onChange()
				}

				continue
			}

			if !available {
				available = true
				previous = current

				onChange()

				continue
			}

			if configsEqual(previous, current) {
				continue
			}

			previous = current

			onChange()
		}
	}
}

// ServersFor returns servers for the longest matching domain scope.
func (c Config) ServersFor(name string) []netip.AddrPort {
	name = normalizeName(name)
	best := -1
	bestOrder := int32(math.MaxInt32)

	var servers []netip.AddrPort

	for _, scope := range c.Scoped {
		for _, domain := range scope.Domains {
			domain = normalizeName(domain)
			if !domainMatches(name, domain) {
				continue
			}

			if len(domain) < best {
				continue
			}

			if len(domain) > best {
				best = len(domain)
				bestOrder = scope.Order
				servers = servers[:0]
			}

			if scope.Order > bestOrder {
				continue
			}

			if scope.Order < bestOrder {
				bestOrder = scope.Order
				servers = servers[:0]
			}

			servers = appendUnique(servers, scope.Servers...)
		}
	}

	if best >= 0 {
		return slices.Clone(servers)
	}

	return slices.Clone(c.Default)
}

type nativeAPI struct {
	coreFoundation      uintptr
	systemConfiguration uintptr

	cfRelease                         func(uintptr)
	cfGetTypeID                       func(uintptr) uintptr
	cfStringGetTypeID                 func() uintptr
	cfArrayGetTypeID                  func() uintptr
	cfDictionaryGetTypeID             func() uintptr
	cfNumberGetTypeID                 func() uintptr
	cfStringCreateWithCString         func(uintptr, string, uint32) uintptr
	cfStringGetLength                 func(uintptr) int64
	cfStringGetMaximumSizeForEncoding func(int64, uint32) int64
	cfStringGetCString                func(uintptr, *byte, int64, uint32) bool
	cfArrayGetCount                   func(uintptr) int64
	cfArrayGetValueAtIndex            func(uintptr, int64) uintptr
	cfDictionaryGetValue              func(uintptr, uintptr) uintptr
	cfNumberGetValue                  func(uintptr, int64, unsafe.Pointer) bool

	scDynamicStoreCreate      func(uintptr, uintptr, uintptr, uintptr) uintptr
	scDynamicStoreCopyValue   func(uintptr, uintptr) uintptr
	scDynamicStoreCopyKeyList func(uintptr, uintptr) uintptr
}

func openNativeAPI() (*nativeAPI, error) {
	coreFoundation, err := purego.Dlopen(
		coreFoundationPath,
		purego.RTLD_NOW|purego.RTLD_LOCAL,
	)
	if err != nil {
		return nil, fmt.Errorf("load CoreFoundation at %s: %w", coreFoundationPath, err)
	}

	systemConfiguration, err := purego.Dlopen(
		systemConfigurationPath,
		purego.RTLD_NOW|purego.RTLD_LOCAL,
	)
	if err != nil {
		return nil, errors.Join(
			fmt.Errorf(
				"load SystemConfiguration at %s: %w",
				systemConfigurationPath,
				err,
			),
			purego.Dlclose(coreFoundation),
		)
	}

	api := new(nativeAPI)
	api.coreFoundation = coreFoundation
	api.systemConfiguration = systemConfiguration

	bindings := []struct {
		handle uintptr
		name   string
		target any
	}{
		{coreFoundation, "CFRelease", &api.cfRelease},
		{coreFoundation, "CFGetTypeID", &api.cfGetTypeID},
		{coreFoundation, "CFStringGetTypeID", &api.cfStringGetTypeID},
		{coreFoundation, "CFArrayGetTypeID", &api.cfArrayGetTypeID},
		{coreFoundation, "CFDictionaryGetTypeID", &api.cfDictionaryGetTypeID},
		{coreFoundation, "CFNumberGetTypeID", &api.cfNumberGetTypeID},
		{coreFoundation, "CFStringCreateWithCString", &api.cfStringCreateWithCString},
		{coreFoundation, "CFStringGetLength", &api.cfStringGetLength},
		{
			coreFoundation,
			"CFStringGetMaximumSizeForEncoding",
			&api.cfStringGetMaximumSizeForEncoding,
		},
		{coreFoundation, "CFStringGetCString", &api.cfStringGetCString},
		{coreFoundation, "CFArrayGetCount", &api.cfArrayGetCount},
		{coreFoundation, "CFArrayGetValueAtIndex", &api.cfArrayGetValueAtIndex},
		{coreFoundation, "CFDictionaryGetValue", &api.cfDictionaryGetValue},
		{coreFoundation, "CFNumberGetValue", &api.cfNumberGetValue},
		{systemConfiguration, "SCDynamicStoreCreate", &api.scDynamicStoreCreate},
		{systemConfiguration, "SCDynamicStoreCopyValue", &api.scDynamicStoreCopyValue},
		{
			systemConfiguration,
			"SCDynamicStoreCopyKeyList",
			&api.scDynamicStoreCopyKeyList,
		},
	}

	for _, binding := range bindings {
		address, err := purego.Dlsym(binding.handle, binding.name)
		if err != nil {
			return nil, errors.Join(
				fmt.Errorf("load native DNS symbol %s: %w", binding.name, err),
				api.close(),
			)
		}

		purego.RegisterFunc(binding.target, address)
	}

	return api, nil
}

func (api *nativeAPI) close() error {
	return errors.Join(
		purego.Dlclose(api.systemConfiguration),
		purego.Dlclose(api.coreFoundation),
	)
}

func readDynamicStore() (config Config, err error) {
	api, err := openNativeAPI()
	if err != nil {
		return Config{}, err
	}
	defer func() {
		err = errors.Join(err, api.close())
	}()

	name, err := api.makeString(storeName)
	if err != nil {
		return Config{}, err
	}
	defer api.cfRelease(name)

	store := api.scDynamicStoreCreate(0, name, 0, 0)
	if store == 0 {
		return Config{}, errors.New("create SCDynamicStore")
	}
	defer api.cfRelease(store)

	global, found, err := api.copyDictionary(store, globalDNSKey)
	if err != nil {
		return Config{}, err
	}

	if found {
		defer api.cfRelease(global)

		config.Default, err = api.servers(global)
		if err != nil {
			return Config{}, fmt.Errorf("read global DNS servers: %w", err)
		}
	}

	config.Scoped, err = api.scopes(store)
	if err != nil {
		return Config{}, err
	}

	return config, nil
}

func (api *nativeAPI) scopes(store uintptr) ([]Scope, error) {
	pattern, err := api.makeString(serviceDNSPattern)
	if err != nil {
		return nil, err
	}
	defer api.cfRelease(pattern)

	keys := api.scDynamicStoreCopyKeyList(store, pattern)
	if keys == 0 {
		return nil, nil
	}
	defer api.cfRelease(keys)

	if api.cfGetTypeID(keys) != api.cfArrayGetTypeID() {
		return nil, errors.New("SCDynamicStore DNS keys are not an array")
	}

	var scopes []Scope

	for index := range api.cfArrayGetCount(keys) {
		key := api.cfArrayGetValueAtIndex(keys, index)

		dictionary, found, err := api.copyDictionaryValue(store, key)
		if err != nil {
			return nil, err
		}

		if !found {
			continue
		}

		dictionaryScopes, parseErr := api.scopesFromDictionary(dictionary)
		api.cfRelease(dictionary)

		if parseErr != nil {
			return nil, parseErr
		}

		scopes = append(scopes, dictionaryScopes...)
	}

	slices.SortFunc(scopes, func(left, right Scope) int {
		if order := strings.Compare(
			strings.Join(left.Domains, "\x00"),
			strings.Join(right.Domains, "\x00"),
		); order != 0 {
			return order
		}

		return cmp.Compare(left.Order, right.Order)
	})

	return scopes, nil
}

func (api *nativeAPI) scopesFromDictionary(dictionary uintptr) ([]Scope, error) {
	domains, err := api.stringArrayValue(dictionary, "SupplementalMatchDomains")
	if err != nil {
		return nil, fmt.Errorf("read supplemental match domains: %w", err)
	}

	supplemental := len(domains) > 0
	if len(domains) == 0 {
		domains, err = api.stringArrayValue(dictionary, "SearchDomains")
		if err != nil {
			return nil, fmt.Errorf("read scoped search domains: %w", err)
		}
	}

	servers, err := api.servers(dictionary)
	if err != nil {
		return nil, fmt.Errorf("read scoped DNS servers: %w", err)
	}

	order, err := api.numberValue(dictionary, "SearchOrder", math.MaxInt32)
	if err != nil {
		return nil, fmt.Errorf("read scoped DNS search order: %w", err)
	}

	var orders []int32
	if supplemental {
		orders, err = api.numberArrayValue(dictionary, "SupplementalMatchOrders")
		if err != nil {
			return nil, fmt.Errorf("read supplemental match orders: %w", err)
		}
	}

	return makeScopes(domains, orders, order, servers)
}

func (api *nativeAPI) servers(dictionary uintptr) ([]netip.AddrPort, error) {
	addresses, err := api.stringArrayValue(dictionary, "ServerAddresses")
	if err != nil {
		return nil, err
	}

	port, err := api.numberValue(dictionary, "ServerPort", dnsPort)
	if err != nil {
		return nil, err
	}

	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("DNS server port %d is outside 1-65535", port)
	}

	servers := make([]netip.AddrPort, 0, len(addresses))
	for _, address := range addresses {
		addr, err := netip.ParseAddr(address)
		if err != nil {
			return nil, fmt.Errorf("parse DNS server address %q: %w", address, err)
		}

		servers = appendUnique(
			servers,
			netip.AddrPortFrom(addr.Unmap(), uint16(port)),
		)
	}

	return servers, nil
}

func (api *nativeAPI) copyDictionary(store uintptr, key string) (uintptr, bool, error) {
	keyRef, err := api.makeString(key)
	if err != nil {
		return 0, false, err
	}
	defer api.cfRelease(keyRef)

	return api.copyDictionaryValue(store, keyRef)
}

func (api *nativeAPI) copyDictionaryValue(store, key uintptr) (uintptr, bool, error) {
	dictionary := api.scDynamicStoreCopyValue(store, key)
	if dictionary == 0 {
		return 0, false, nil
	}

	if api.cfGetTypeID(dictionary) != api.cfDictionaryGetTypeID() {
		api.cfRelease(dictionary)
		return 0, false, errors.New("SCDynamicStore DNS value is not a dictionary")
	}

	return dictionary, true, nil
}

func (api *nativeAPI) stringArrayValue(dictionary uintptr, key string) ([]string, error) {
	value, err := api.dictionaryValue(dictionary, key)
	if err != nil || value == 0 {
		return nil, err
	}

	if api.cfGetTypeID(value) != api.cfArrayGetTypeID() {
		return nil, fmt.Errorf("%s is not an array", key)
	}

	values := make([]string, 0, api.cfArrayGetCount(value))
	for index := range api.cfArrayGetCount(value) {
		item := api.cfArrayGetValueAtIndex(value, index)

		text, err := api.goString(item)
		if err != nil {
			return nil, fmt.Errorf("%s[%d]: %w", key, index, err)
		}

		values = append(values, text)
	}

	return values, nil
}

func (api *nativeAPI) numberValue(dictionary uintptr, key string, fallback int32) (int32, error) {
	value, err := api.dictionaryValue(dictionary, key)
	if err != nil || value == 0 {
		return fallback, err
	}

	if api.cfGetTypeID(value) != api.cfNumberGetTypeID() {
		return 0, fmt.Errorf("%s is not a number", key)
	}

	var number int32
	if !api.cfNumberGetValue(value, cfNumberSInt32Type, unsafe.Pointer(&number)) {
		return 0, fmt.Errorf("convert %s to an integer", key)
	}

	return number, nil
}

func (api *nativeAPI) numberArrayValue(dictionary uintptr, key string) ([]int32, error) {
	value, err := api.dictionaryValue(dictionary, key)
	if err != nil || value == 0 {
		return nil, err
	}

	if api.cfGetTypeID(value) != api.cfArrayGetTypeID() {
		return nil, fmt.Errorf("%s is not an array", key)
	}

	values := make([]int32, 0, api.cfArrayGetCount(value))
	for index := range api.cfArrayGetCount(value) {
		item := api.cfArrayGetValueAtIndex(value, index)
		if api.cfGetTypeID(item) != api.cfNumberGetTypeID() {
			return nil, fmt.Errorf("%s[%d] is not a number", key, index)
		}

		var number int32
		if !api.cfNumberGetValue(item, cfNumberSInt32Type, unsafe.Pointer(&number)) {
			return nil, fmt.Errorf("convert %s[%d] to an integer", key, index)
		}

		values = append(values, number)
	}

	return values, nil
}

func (api *nativeAPI) dictionaryValue(dictionary uintptr, key string) (uintptr, error) {
	keyRef, err := api.makeString(key)
	if err != nil {
		return 0, err
	}
	defer api.cfRelease(keyRef)

	return api.cfDictionaryGetValue(dictionary, keyRef), nil
}

func (api *nativeAPI) makeString(value string) (uintptr, error) {
	ref := api.cfStringCreateWithCString(0, value, cfStringEncodingUTF8)
	if ref == 0 {
		return 0, fmt.Errorf("create CFString for %q", value)
	}

	return ref, nil
}

func (api *nativeAPI) goString(ref uintptr) (string, error) {
	if ref == 0 || api.cfGetTypeID(ref) != api.cfStringGetTypeID() {
		return "", errors.New("value is not a CFString")
	}

	length := api.cfStringGetLength(ref)

	size := api.cfStringGetMaximumSizeForEncoding(length, cfStringEncodingUTF8) + 1
	if size <= 0 {
		return "", errors.New("CFString UTF-8 size is invalid")
	}

	buffer := make([]byte, size)
	if !api.cfStringGetCString(
		ref,
		&buffer[0],
		int64(len(buffer)),
		cfStringEncodingUTF8,
	) {
		return "", errors.New("convert CFString to UTF-8")
	}

	return strings.TrimRight(string(buffer), "\x00"), nil
}

func makeScopes(
	domains []string,
	orders []int32,
	fallbackOrder int32,
	servers []netip.AddrPort,
) ([]Scope, error) {
	if fallbackOrder < 0 {
		return nil, errors.New("scoped DNS search order is negative")
	}

	if len(orders) != 0 && len(orders) != len(domains) {
		return nil, errors.New("supplemental DNS domains and orders have different lengths")
	}

	if len(domains) == 0 {
		return nil, nil
	}

	if len(orders) == 0 {
		normalized := make([]string, 0, len(domains))
		for _, domain := range domains {
			domain = normalizeName(domain)
			if slices.Contains(normalized, domain) {
				continue
			}

			normalized = append(normalized, domain)
		}

		return []Scope{{
			Domains: normalized,
			Servers: slices.Clone(servers),
			Order:   fallbackOrder,
		}}, nil
	}

	scopes := make([]Scope, 0, len(domains))
	for index, domain := range domains {
		if orders[index] < 0 {
			return nil, errors.New("supplemental DNS search order is negative")
		}

		scopes = append(scopes, Scope{
			Domains: []string{normalizeName(domain)},
			Servers: slices.Clone(servers),
			Order:   orders[index],
		})
	}

	return scopes, nil
}

func configsEqual(left, right Config) bool {
	return slices.Equal(left.Default, right.Default) &&
		slices.EqualFunc(left.Scoped, right.Scoped, func(left, right Scope) bool {
			return slices.Equal(left.Domains, right.Domains) &&
				slices.Equal(left.Servers, right.Servers) &&
				left.Order == right.Order
		})
}

func appendUnique(servers []netip.AddrPort, additions ...netip.AddrPort) []netip.AddrPort {
	for _, addition := range additions {
		if slices.Contains(servers, addition) {
			continue
		}

		servers = append(servers, addition)
	}

	return servers
}

func normalizeName(name string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
}

func domainMatches(name, domain string) bool {
	if domain == "" {
		return true
	}

	return name == domain || strings.HasSuffix(name, "."+domain)
}
