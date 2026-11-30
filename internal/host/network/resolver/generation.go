package resolver

import (
	"errors"
	"math"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/miekg/dns"
)

var (
	// ErrResolverUnavailable indicates that no fresh resolver configuration is available.
	ErrResolverUnavailable = errors.New("resolver configuration is unavailable")
	// ErrGenerationExhausted indicates that resolver generation IDs cannot advance.
	ErrGenerationExhausted = errors.New("resolver generation is exhausted")
	// ErrGenerationChanged indicates that resolver state changed during a query.
	ErrGenerationChanged = errors.New("resolver generation changed during query")
)

// Generation identifies one effective physical-host resolver configuration.
//
// Generation zero is reserved for legacy selectors without generation checks.
type Generation uint64

// Selection is one name-specific upstream selection and its generation.
type Selection struct {
	Servers    []netip.AddrPort
	Generation Generation
	tracker    *Tracker
	available  bool
}

// Scope maps domain suffixes to DNS servers. Lower Order wins for equal suffixes.
type Scope struct {
	Domains []string
	Servers []netip.AddrPort
	Order   int32
}

// Configuration is one effective physical-host resolver configuration.
type Configuration struct {
	Default     []netip.AddrPort
	Scoped      []Scope
	Override    []netip.AddrPort
	OverrideSet bool
}

// Tracker owns the daemon-wide effective resolver generation.
type Tracker struct {
	mu sync.RWMutex

	generation Generation
	config     Configuration
	known      bool
	available  bool
}

// NewTracker returns an unavailable resolver generation tracker.
func NewTracker() *Tracker {
	return new(Tracker)
}

// Update publishes a fresh effective configuration.
//
// Update advances the generation on the first configuration, after an
// unavailable interval, or when any effective default, scope, or override
// changes.
func (tracker *Tracker) Update(config Configuration) (Generation, bool, error) {
	normalized, err := normalizeConfiguration(config)
	if err != nil {
		generation, changed, unavailableErr := tracker.MarkUnavailable()

		return generation, changed, errors.Join(err, unavailableErr)
	}

	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	if tracker.known && tracker.available && configurationsEqual(tracker.config, normalized) {
		return tracker.generation, false, nil
	}

	if err := tracker.advanceLocked(); err != nil {
		return tracker.generation, false, err
	}

	tracker.config = normalized
	tracker.known = true
	tracker.available = true

	return tracker.generation, true, nil
}

// MarkUnavailable fails closed and advances the generation once per outage.
func (tracker *Tracker) MarkUnavailable() (Generation, bool, error) {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	if tracker.known && !tracker.available {
		return tracker.generation, false, nil
	}

	if err := tracker.advanceLocked(); err != nil {
		return tracker.generation, false, err
	}

	tracker.known = true
	tracker.available = false

	return tracker.generation, true, nil
}

// Select returns the current name-specific upstreams and generation.
func (tracker *Tracker) Select(name string) (Selection, error) {
	tracker.mu.RLock()
	defer tracker.mu.RUnlock()

	if !tracker.known || !tracker.available {
		return Selection{
			Servers:    nil,
			Generation: tracker.generation,
			tracker:    tracker,
			available:  false,
		}, ErrResolverUnavailable
	}

	return Selection{
		Servers:    tracker.config.serversFor(name),
		Generation: tracker.generation,
		tracker:    tracker,
		available:  true,
	}, nil
}

// Snapshot returns an immutable copy of the current resolver state.
func (tracker *Tracker) Snapshot() (Configuration, Generation, bool) {
	tracker.mu.RLock()
	defer tracker.mu.RUnlock()

	return cloneConfiguration(tracker.config), tracker.generation, tracker.available
}

func (tracker *Tracker) advanceLocked() error {
	if tracker.generation == Generation(math.MaxUint64) {
		tracker.available = false

		return ErrGenerationExhausted
	}

	tracker.generation++

	return nil
}

func (tracker *Tracker) useExpected(generation Generation, use func() bool) bool {
	return tracker.useExpectedState(generation, true, use)
}

func (tracker *Tracker) useExpectedState(
	generation Generation,
	available bool,
	use func() bool,
) bool {
	tracker.mu.RLock()
	defer tracker.mu.RUnlock()

	if available && !tracker.known ||
		tracker.available != available ||
		tracker.generation != generation {
		return false
	}

	return use()
}

func (tracker *Tracker) useCurrent(use func(Generation)) bool {
	tracker.mu.RLock()
	defer tracker.mu.RUnlock()

	if !tracker.known || !tracker.available {
		return false
	}

	use(tracker.generation)

	return true
}

func (config Configuration) serversFor(name string) []netip.AddrPort {
	if config.OverrideSet {
		return slices.Clone(config.Override)
	}

	name = canonicalName(name)
	best := -1
	bestOrder := int32(math.MaxInt32)

	var servers []netip.AddrPort

	for _, scope := range config.Scoped {
		for _, domain := range scope.Domains {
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

			servers = appendUniqueServers(servers, scope.Servers...)
		}
	}

	if best >= 0 {
		return slices.Clone(servers)
	}

	return slices.Clone(config.Default)
}

func normalizeConfiguration(config Configuration) (Configuration, error) {
	if config.OverrideSet {
		overrideServers, err := normalizeServers(config.Override)
		if err != nil {
			return Configuration{}, err
		}

		return Configuration{
			Default:     nil,
			Scoped:      nil,
			Override:    overrideServers,
			OverrideSet: true,
		}, nil
	}

	defaultServers, err := normalizeServers(config.Default)
	if err != nil {
		return Configuration{}, err
	}

	scopes := make([]Scope, len(config.Scoped))
	for index, scope := range config.Scoped {
		if scope.Order < 0 {
			return Configuration{}, errors.New("resolver scope order is negative")
		}

		domains, err := normalizeDomains(scope.Domains)
		if err != nil {
			return Configuration{}, err
		}

		servers, err := normalizeServers(scope.Servers)
		if err != nil {
			return Configuration{}, err
		}

		scopes[index] = Scope{
			Domains: domains,
			Servers: servers,
			Order:   scope.Order,
		}
	}

	return Configuration{
		Default:     defaultServers,
		Scoped:      scopes,
		Override:    nil,
		OverrideSet: false,
	}, nil
}

func normalizeDomains(domains []string) ([]string, error) {
	normalized := make([]string, 0, len(domains))

	for _, domain := range domains {
		if strings.ContainsAny(domain, " \t\r\n") {
			return nil, errors.New("resolver scope contains an invalid domain")
		}

		domain = canonicalName(domain)
		if _, valid := dns.IsDomainName(dns.Fqdn(domain)); !valid {
			return nil, errors.New("resolver scope contains an invalid domain")
		}

		if slices.Contains(normalized, domain) {
			continue
		}

		normalized = append(normalized, domain)
	}

	return normalized, nil
}

func normalizeServers(servers []netip.AddrPort) ([]netip.AddrPort, error) {
	normalized := make([]netip.AddrPort, 0, len(servers))

	for _, server := range servers {
		if !server.IsValid() || server.Port() == 0 {
			return nil, errors.New("resolver configuration contains an invalid server")
		}

		server = netip.AddrPortFrom(server.Addr().Unmap(), server.Port())
		if slices.Contains(normalized, server) {
			continue
		}

		normalized = append(normalized, server)
	}

	return normalized, nil
}

func cloneConfiguration(config Configuration) Configuration {
	scopes := make([]Scope, len(config.Scoped))
	for index, scope := range config.Scoped {
		scopes[index] = Scope{
			Domains: slices.Clone(scope.Domains),
			Servers: slices.Clone(scope.Servers),
			Order:   scope.Order,
		}
	}

	return Configuration{
		Default:     slices.Clone(config.Default),
		Scoped:      scopes,
		Override:    slices.Clone(config.Override),
		OverrideSet: config.OverrideSet,
	}
}

func configurationsEqual(left, right Configuration) bool {
	return left.OverrideSet == right.OverrideSet &&
		slices.Equal(left.Default, right.Default) &&
		slices.Equal(left.Override, right.Override) &&
		slices.EqualFunc(left.Scoped, right.Scoped, func(left, right Scope) bool {
			return slices.Equal(left.Domains, right.Domains) &&
				slices.Equal(left.Servers, right.Servers) &&
				left.Order == right.Order
		})
}

func appendUniqueServers(
	servers []netip.AddrPort,
	additions ...netip.AddrPort,
) []netip.AddrPort {
	for _, addition := range additions {
		if slices.Contains(servers, addition) {
			continue
		}

		servers = append(servers, addition)
	}

	return servers
}

func domainMatches(name, domain string) bool {
	if domain == "" {
		return true
	}

	return name == domain || len(name) > len(domain) &&
		name[len(name)-len(domain)-1] == '.' &&
		name[len(name)-len(domain):] == domain
}
