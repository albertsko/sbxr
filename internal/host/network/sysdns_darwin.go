package network

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

const (
	resolverSearchOrder     = "search_order"
	coreFoundationPath      = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation"
	systemConfigurationPath = "/System/Library/Frameworks/SystemConfiguration.framework/SystemConfiguration"
	globalDNSKey            = "State:/Network/Global/DNS"
	serviceDNSPattern       = "State:/Network/Service/[^/]+/DNS"
	storeName               = "com.github.albertsko.sbxr.dnsconfig"
	cfStringEncodingUTF8    = uint32(0x08000100)
	cfNumberSInt32Type      = int64(3)
	dnsPort                 = 53
)

type nativeAPI struct {
	scError             func() int32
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
		{systemConfiguration, "SCError", &api.scError},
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

func readDynamicStore() (dnsSnapshot, error) { return readDynamicStoreScopes(true) }

func readDynamicStoreScopes(scoped bool) (config dnsSnapshot, err error) {
	api, err := openNativeAPI()
	if err != nil {
		return dnsSnapshot{}, err
	}
	defer func() {
		err = errors.Join(err, api.close())
	}()

	name, err := api.makeString(storeName)
	if err != nil {
		return dnsSnapshot{}, err
	}
	defer api.cfRelease(name)

	store := api.scDynamicStoreCreate(0, name, 0, 0)
	if store == 0 {
		return dnsSnapshot{}, errors.New("create SCDynamicStore")
	}
	defer api.cfRelease(store)

	global, found, err := api.copyDictionary(store, globalDNSKey)
	if err != nil {
		return dnsSnapshot{}, err
	}

	if found {
		defer api.cfRelease(global)

		err = api.addDictionary(&config, global, true)
		if err != nil {
			return dnsSnapshot{}, fmt.Errorf("read global DNS servers: %w", err)
		}
	}

	if !scoped {
		return config, nil
	}

	err = api.readServices(store, &config)
	if err != nil {
		return dnsSnapshot{}, err
	}

	return config, nil
}

func (api *nativeAPI) readServices(store uintptr, config *dnsSnapshot) error {
	runtime.LockOSThread()

	defer runtime.UnlockOSThread()

	pattern, err := api.makeString(serviceDNSPattern)
	if err != nil {
		return err
	}
	defer api.cfRelease(pattern)

	keys := api.scDynamicStoreCopyKeyList(store, pattern)
	if keys == 0 {
		return fmt.Errorf("list native DNS services: SCError %d", api.scError())
	}
	defer api.cfRelease(keys)

	if api.cfGetTypeID(keys) != api.cfArrayGetTypeID() {
		return errors.New("SCDynamicStore DNS keys are not an array")
	}

	for index := range api.cfArrayGetCount(keys) {
		key := api.cfArrayGetValueAtIndex(keys, index)

		dictionary, found, err := api.copyDictionaryValue(store, key)
		if err != nil {
			return err
		}

		if !found {
			continue
		}

		first := len(config.Split)
		parseErr := api.addDictionary(config, dictionary, false)
		api.cfRelease(dictionary)

		if parseErr != nil {
			return parseErr
		}

		if first == len(config.Split) {
			continue
		}

		index, err := api.serviceInterface(store, key)
		if err != nil {
			return err
		}

		for i := first; i < len(config.Split); i++ {
			if config.Split[i].IfIndex == 0 {
				config.Split[i].IfIndex = index
			}
		}
	}

	return nil
}

func (api *nativeAPI) scopesFromDictionary(dictionary uintptr) ([]dnsScope, error) {
	domains, err := api.stringArrayValue(dictionary, "SupplementalMatchDomains")
	if err != nil {
		return nil, fmt.Errorf("read supplemental match domains: %w", err)
	}

	servers, err := api.servers(dictionary)
	if err != nil {
		return nil, fmt.Errorf("read scoped DNS servers: %w", err)
	}

	if len(servers) == 0 {
		return nil, nil
	}

	order, err := api.numberValue(dictionary, "SearchOrder", math.MaxInt32)
	if err != nil {
		return nil, fmt.Errorf("read scoped DNS search order: %w", err)
	}

	var orders []int32
	if len(domains) > 0 {
		orders, err = api.numberArrayValue(dictionary, "SupplementalMatchOrders")
		if err != nil {
			return nil, fmt.Errorf("read supplemental match orders: %w", err)
		}
	}

	scopes, err := makeScopes(domains, orders, order, servers)
	if err != nil {
		return nil, err
	}

	index, err := api.interfaceIndex(dictionary)
	if err != nil {
		return nil, err
	}

	for i := range scopes {
		scopes[i].IfIndex = index
	}

	return scopes, nil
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
	runtime.LockOSThread()

	defer runtime.UnlockOSThread()

	dictionary := api.scDynamicStoreCopyValue(store, key)
	if dictionary == 0 {
		code := api.scError()
		if code == 1004 {
			return 0, false, nil
		} // Missing optional keys are successful empty snapshots.

		return 0, false, fmt.Errorf("read native DNS dictionary: SCError %d", code)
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
) ([]dnsScope, error) {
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

		return []dnsScope{{
			Domains: normalized,
			IfIndex: 0,
			Servers: slices.Clone(servers),
			Order:   fallbackOrder,
		}}, nil
	}

	scopes := make([]dnsScope, 0, len(domains))
	for index, domain := range domains {
		if orders[index] < 0 {
			return nil, errors.New("supplemental DNS search order is negative")
		}

		scopes = append(scopes, dnsScope{
			Domains: []string{normalizeName(domain)},
			IfIndex: 0,
			Servers: slices.Clone(servers),
			Order:   orders[index],
		})
	}

	return scopes, nil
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

func readResolverFiles(directory string) ([]dnsScope, error) {
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("read resolver directory: %w", err)
	}

	var scopes []dnsScope

	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}

		data, err := readResolverFile(filepath.Join(directory, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("read resolver %s: %w", entry.Name(), err)
		}

		scope, err := parseResolver(entry.Name(), string(data))
		if err != nil {
			return nil, fmt.Errorf("parse resolver %s: %w", entry.Name(), err)
		}

		scopes = append(scopes, scope)
	}

	return scopes, nil
}

func parseResolver(name, text string) (dnsScope, error) {
	scope := dnsScope{Domains: []string{normalizeName(name)}, Order: 200000, Servers: nil, IfIndex: 0}
	port := uint16(dnsPort)

	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		line, _, _ := strings.Cut(scanner.Text(), "#")

		fields := strings.Fields(line)
		if len(fields) < 2 {
			if len(fields) == 1 &&
				slices.Contains([]string{"nameserver", "domain", "port", resolverSearchOrder}, fields[0]) {
				return dnsScope{}, fmt.Errorf("missing operand for %s", fields[0])
			}

			continue
		}

		switch fields[0] {
		case "domain":
			scope.Domains = []string{normalizeName(fields[1])}
		case "nameserver":
			addr, err := netip.ParseAddr(fields[1])
			if err != nil {
				return dnsScope{}, fmt.Errorf("nameserver: %w", err)
			}

			scope.Servers = append(scope.Servers, netip.AddrPortFrom(addr.Unmap(), dnsPort))
		case "port", resolverSearchOrder:
			number, err := strconv.ParseUint(fields[1], 10, 31)
			if err != nil {
				return dnsScope{}, fmt.Errorf("%s: %w", fields[0], err)
			}

			if fields[0] == resolverSearchOrder {
				scope.Order = int32(number)
				continue
			}

			if number == 0 || number > 65535 {
				return dnsScope{}, fmt.Errorf("invalid resolver port %d", number)
			}

			port = uint16(number)
		}
	}

	if err := scanner.Err(); err != nil {
		return dnsScope{}, fmt.Errorf("scan resolver: %w", err)
	}

	if len(scope.Servers) == 0 {
		return dnsScope{}, errors.New("resolver has no nameservers")
	}

	for i, server := range scope.Servers {
		scope.Servers[i] = netip.AddrPortFrom(server.Addr(), port)
	}

	return scope, nil
}

func (api *nativeAPI) addDictionary(state *dnsSnapshot, dict uintptr, global bool) error {
	search, err := api.stringArrayValue(dict, "SearchDomains")
	if err != nil {
		return err
	}

	for _, domain := range search {
		if !slices.Contains(state.Search, domain) {
			state.Search = append(state.Search, domain)
		}
	}

	if global {
		servers, err := api.servers(dict)
		if err != nil {
			return err
		}

		state.Default.Servers = servers
	}

	scopes, err := api.scopesFromDictionary(dict)
	state.Split = append(state.Split, scopes...)

	return err
}

func readSysDNS(ctx context.Context) (dnsSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return dnsSnapshot{}, fmt.Errorf("read DNS: %w", err)
	}

	state, err := readDynamicStore()
	if err != nil {
		return dnsSnapshot{}, err
	}

	scopes, err := readResolverFiles("/etc/resolver")
	if err != nil {
		return dnsSnapshot{}, err
	}

	state.Split = append(state.Split, scopes...)
	if err := completeDNSRoutes(&state, func(address netip.Addr) (*net.Interface, error) {
		return resolverInterface(ctx, address)
	}); err != nil {
		return dnsSnapshot{}, err
	}

	if err := ctx.Err(); err != nil {
		return dnsSnapshot{}, fmt.Errorf("read DNS: %w", err)
	}

	return state, nil
}

func (api *nativeAPI) interfaceIndex(dictionary uintptr) (int, error) {
	index, err := api.numberValue(dictionary, "InterfaceIndex", 0)
	if err != nil {
		return 0, err
	}

	if index < 0 {
		return 0, errors.New("negative DNS interface index")
	}

	if index > 0 {
		return int(index), nil
	}

	value, err := api.dictionaryValue(dictionary, "InterfaceName")
	if err != nil || value == 0 {
		return 0, err
	}

	name, err := api.goString(value)
	if err != nil {
		return 0, err
	}

	iface, err := net.InterfaceByName(name)
	if err != nil {
		return 0, fmt.Errorf("find DNS interface %s: %w", name, err)
	}

	return iface.Index, nil
}

func (api *nativeAPI) serviceInterface(store, key uintptr) (int, error) {
	name, err := api.goString(key)
	if err != nil {
		return 0, err
	}

	for _, family := range []string{"IPv4", "IPv6"} {
		dict, found, err := api.copyDictionary(store, strings.TrimSuffix(name, "DNS")+family)
		if err != nil {
			return 0, err
		}

		if !found {
			continue
		}

		index, err := api.interfaceIndex(dict)
		api.cfRelease(dict)

		if err != nil || index != 0 {
			return index, err
		}
	}

	return 0, nil
}

func readResolverFile(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open resolver: %w", err)
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat resolver: %w", err)
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("resolver %s is not a regular file", path)
	}

	data, err := io.ReadAll(file)
	if err != nil {
		return nil, fmt.Errorf("read resolver: %w", err)
	}

	return data, nil
}

func readHostDNS(ctx context.Context) (dnsScope, error) {
	if err := ctx.Err(); err != nil {
		return dnsScope{}, fmt.Errorf("read current host DNS: %w", err)
	}

	state, err := readDynamicStoreScopes(false)

	return state.Default, err
}
