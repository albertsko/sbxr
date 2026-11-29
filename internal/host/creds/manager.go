package creds

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultMaxConcurrent  = 8
	defaultResolveTimeout = 5 * time.Second
)

var ruleNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

type compiledRule struct {
	name     string
	domain   string
	header   string
	template string
	revision string
	ttl      time.Duration
	source   Source
	ctx      context.Context
	cancel   context.CancelFunc
}

type preparedRule struct {
	name     string
	domain   string
	header   string
	template string
	revision string
	ttl      time.Duration
	source   Source
}

type flight struct {
	rule  *compiledRule
	done  chan struct{}
	value []byte
	err   error
}

// Manager resolves and caches credentials for one durable host VM identity.
type Manager struct {
	mu             sync.Mutex
	ctx            context.Context
	cancel         context.CancelFunc
	maxValueBytes  int
	resolveTimeout time.Duration
	workers        chan struct{}
	wg             sync.WaitGroup
	generation     uint64
	rules          map[string]*compiledRule
	byDomain       map[string][]*compiledRule
	cache          cacheState
	flights        map[string]*flight
	closed         bool
}

// New creates an empty credential manager for one host VM.
func New(opts Options) (*Manager, error) {
	if opts.HostID == "" || strings.IndexByte(opts.HostID, 0) >= 0 {
		return nil, errors.New("credential manager host ID is required")
	}

	if opts.MaxConcurrent == 0 {
		opts.MaxConcurrent = defaultMaxConcurrent
	}

	if opts.MaxConcurrent < 0 || opts.MaxConcurrent > defaultMaxConcurrent {
		return nil, fmt.Errorf("credential manager concurrency must be from 1 through %d", defaultMaxConcurrent)
	}

	if opts.MaxValueBytes == 0 {
		opts.MaxValueBytes = defaultMaxValueBytes
	}

	if opts.MaxValueBytes < 0 || opts.MaxValueBytes > defaultMaxValueBytes {
		return nil, fmt.Errorf("credential value limit must be from 1 through %d bytes", defaultMaxValueBytes)
	}

	if opts.ResolveTimeout == 0 {
		opts.ResolveTimeout = defaultResolveTimeout
	}

	if opts.ResolveTimeout < 0 || opts.ResolveTimeout > defaultResolveTimeout {
		return nil, fmt.Errorf("credential resolution timeout must be from 1ns through %s", defaultResolveTimeout)
	}

	ctx, cancel := context.WithCancel(context.Background())

	return &Manager{
		mu:             sync.Mutex{},
		ctx:            ctx,
		cancel:         cancel,
		maxValueBytes:  opts.MaxValueBytes,
		resolveTimeout: opts.ResolveTimeout,
		workers:        make(chan struct{}, opts.MaxConcurrent),
		wg:             sync.WaitGroup{},
		generation:     0,
		rules:          make(map[string]*compiledRule),
		byDomain:       make(map[string][]*compiledRule),
		cache:          make(cacheState),
		flights:        make(map[string]*flight),
		closed:         false,
	}, nil
}

// Replace atomically installs one newer generation of immutable rules.
func (m *Manager) Replace(generation uint64, rules []Rule) error {
	prepared, revisions, err := m.prepareRules(generation, rules)
	if err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return newFailure(codeClosed)
	}

	if generation < m.generation {
		return newFailure(codeStaleGeneration)
	}

	if generation == m.generation {
		if sameRevisions(m.rules, revisions) {
			return nil
		}

		return errors.New("credential generation cannot change rules without advancing")
	}

	nextRules := make(map[string]*compiledRule, len(prepared))
	for _, rule := range prepared {
		if current, ok := m.rules[rule.name]; ok && current.revision == rule.revision {
			nextRules[rule.name] = current
			continue
		}

		ctx, cancel := context.WithCancel(m.ctx)
		nextRules[rule.name] = &compiledRule{
			name:     rule.name,
			domain:   rule.domain,
			header:   rule.header,
			template: rule.template,
			revision: rule.revision,
			ttl:      rule.ttl,
			source:   rule.source,
			ctx:      ctx,
			cancel:   cancel,
		}
	}

	nextByDomain := indexRules(nextRules)
	nextCache := cacheAfterReplace(m.cache, revisions, time.Now())

	for name, rule := range m.rules {
		if nextRules[name] != rule {
			rule.cancel()
		}
	}

	oldCache := m.cache
	m.generation = generation
	m.rules = nextRules
	m.byDomain = nextByDomain
	m.cache = nextCache

	wipeCache(oldCache)

	return nil
}

// Match returns the current generation and sorted rule names for an exact domain.
func (m *Manager) Match(domain string) (generation uint64, names []string, ok bool) {
	canonical, err := canonicalDomain(domain)
	if err != nil {
		return 0, nil, false
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return 0, nil, false
	}

	rules := m.byDomain[canonical]
	if len(rules) == 0 {
		return 0, nil, false
	}

	names = make([]string, len(rules))
	for index, rule := range rules {
		names[index] = rule.name
	}

	return m.generation, names, true
}

// ResolveOrigin returns fresh rendered header values for all rules on one origin.
func (m *Manager) ResolveOrigin(
	ctx context.Context,
	domain string,
	generation uint64,
) (map[string]string, error) {
	canonical, err := canonicalDomain(domain)
	if err != nil {
		return nil, newFailure(codeInvalidValue)
	}

	rules, err := m.rulesForOrigin(canonical, generation)
	if err != nil {
		return nil, err
	}

	secrets := make([][]byte, len(rules))
	defer wipeValues(secrets)

	for index, rule := range rules {
		secret, resolveErr := m.resolveRule(ctx, rule)
		if resolveErr != nil {
			if stateErr := m.stateFailure(generation, rule); stateErr != nil {
				return nil, stateErr
			}

			return nil, resolveErr
		}

		secrets[index] = secret
	}

	rendered := make(map[string]string, len(rules))
	for index, rule := range rules {
		value, renderErr := renderValue(rule.template, secrets[index], m.maxValueBytes)
		if renderErr != nil {
			return nil, renderErr
		}

		rendered[rule.header] = value
	}

	if err := m.stateFailure(generation, rules...); err != nil {
		return nil, err
	}

	return rendered, nil
}

// Test resolves and validates one rule without reading or filling the cache.
func (m *Manager) Test(ctx context.Context, name string) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return newFailure(codeClosed)
	}

	rule, ok := m.rules[name]
	if !ok {
		m.mu.Unlock()
		return newFailure(codeMissing)
	}

	generation := m.generation
	m.mu.Unlock()

	secret, err := m.resolveDirect(ctx, rule)
	if err != nil {
		if stateErr := m.stateFailure(generation, rule); stateErr != nil {
			return stateErr
		}

		return err
	}
	defer clear(secret)

	if _, err := renderValue(rule.template, secret, m.maxValueBytes); err != nil {
		return err
	}

	return m.stateFailure(generation, rule)
}

// Close cancels active resolutions, clears cached values, and waits for owned work.
func (m *Manager) Close() error {
	m.mu.Lock()
	if !m.closed {
		m.closed = true
		for _, rule := range m.rules {
			rule.cancel()
		}

		m.cancel()
	}
	m.mu.Unlock()

	m.wg.Wait()

	m.mu.Lock()
	wipeCache(m.cache)
	m.cache = make(cacheState)
	m.rules = make(map[string]*compiledRule)
	m.byDomain = make(map[string][]*compiledRule)
	m.mu.Unlock()

	return nil
}

func (m *Manager) prepareRules(
	generation uint64,
	rules []Rule,
) ([]preparedRule, map[string]string, error) {
	if generation == 0 {
		return nil, nil, errors.New("credential generation must be positive")
	}

	prepared := make([]preparedRule, len(rules))
	revisions := make(map[string]string, len(rules))
	pairs := make(map[string]struct{}, len(rules))

	for index, rule := range rules {
		if !ruleNamePattern.MatchString(rule.Name) {
			return nil, nil, invalidRule(index, "name must use lowercase letters, digits, and hyphens")
		}

		if _, duplicate := revisions[rule.Name]; duplicate {
			return nil, nil, invalidRule(index, "name is duplicated")
		}

		domain, err := canonicalDomain(rule.Domain)
		if err != nil {
			return nil, nil, invalidRule(index, "domain is invalid")
		}

		header, err := canonicalHeader(rule.Header)
		if err != nil {
			return nil, nil, invalidRule(index, "header is invalid or reserved")
		}

		if err := validateTemplate(rule.Template, m.maxValueBytes); err != nil {
			return nil, nil, invalidRule(index, "template is invalid")
		}

		if rule.Revision == "" {
			return nil, nil, invalidRule(index, "revision is required")
		}

		if rule.TTL < 0 {
			return nil, nil, invalidRule(index, "TTL must not be negative")
		}

		if sourceIsNil(rule.Source) {
			return nil, nil, invalidRule(index, "source is required")
		}

		pair := domain + "\x00" + strings.ToLower(header)
		if _, duplicate := pairs[pair]; duplicate {
			return nil, nil, invalidRule(index, "domain and header pair is duplicated")
		}

		pairs[pair] = struct{}{}
		revisions[rule.Name] = rule.Revision
		prepared[index] = preparedRule{
			name:     rule.Name,
			domain:   domain,
			header:   header,
			template: rule.Template,
			revision: rule.Revision,
			ttl:      rule.TTL,
			source:   rule.Source,
		}
	}

	return prepared, revisions, nil
}

func sourceIsNil(source Source) bool {
	if source == nil {
		return true
	}

	value := reflect.ValueOf(source)
	kind := value.Kind()
	nilable := kind == reflect.Chan ||
		kind == reflect.Func ||
		kind == reflect.Interface ||
		kind == reflect.Map ||
		kind == reflect.Pointer ||
		kind == reflect.Slice

	return nilable && value.IsNil()
}

func sameRevisions(rules map[string]*compiledRule, revisions map[string]string) bool {
	if len(rules) != len(revisions) {
		return false
	}

	for name, revision := range revisions {
		rule, ok := rules[name]
		if !ok || rule.revision != revision {
			return false
		}
	}

	return true
}

func indexRules(rules map[string]*compiledRule) map[string][]*compiledRule {
	byDomain := make(map[string][]*compiledRule)
	for _, rule := range rules {
		byDomain[rule.domain] = append(byDomain[rule.domain], rule)
	}

	for domain := range byDomain {
		slices.SortFunc(byDomain[domain], func(left, right *compiledRule) int {
			return strings.Compare(left.name, right.name)
		})
	}

	return byDomain
}

func (m *Manager) rulesForOrigin(domain string, generation uint64) ([]*compiledRule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	switch {
	case m.closed:
		return nil, newFailure(codeClosed)
	case generation != m.generation:
		return nil, newFailure(codeStaleGeneration)
	case len(m.byDomain[domain]) == 0:
		return nil, newFailure(codeStaleGeneration)
	default:
		return slices.Clone(m.byDomain[domain]), nil
	}
}

func (m *Manager) resolveRule(ctx context.Context, rule *compiledRule) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, newFailure(codeTimeout)
	}

	if rule.ttl == 0 {
		return m.resolveDirect(ctx, rule)
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, newFailure(codeClosed)
	}

	if current := m.rules[rule.name]; current != rule {
		m.mu.Unlock()
		return nil, newFailure(codeStaleGeneration)
	}

	if value, ok := cacheLookup(m.cache, rule.name, rule.revision, time.Now()); ok {
		m.mu.Unlock()
		return value, nil
	}

	currentFlight, ok := m.flights[rule.name]
	if !ok || currentFlight.rule != rule {
		currentFlight = &flight{
			rule:  rule,
			done:  make(chan struct{}),
			value: nil,
			err:   nil,
		}
		m.flights[rule.name] = currentFlight
		m.wg.Go(func() {
			m.runFlight(rule, currentFlight)
		})
	}
	m.mu.Unlock()

	select {
	case <-ctx.Done():
		return nil, newFailure(codeTimeout)
	case <-currentFlight.done:
		if currentFlight.err != nil {
			return nil, currentFlight.err
		}

		return bytes.Clone(currentFlight.value), nil
	}
}

func (m *Manager) runFlight(rule *compiledRule, currentFlight *flight) {
	ctx, cancel := context.WithTimeout(rule.ctx, m.resolveTimeout)
	defer cancel()

	value, err := m.resolveSource(ctx, rule.source)

	m.mu.Lock()
	defer m.mu.Unlock()

	switch {
	case m.closed:
		clear(value)
		value = nil
		err = newFailure(codeClosed)
	case m.rules[rule.name] != rule:
		clear(value)
		value = nil
		err = newFailure(codeStaleGeneration)
	case err == nil:
		next := cacheAfterSuccess(m.cache, rule.name, rule.revision, value, time.Now(), rule.ttl)
		old := m.cache
		m.cache = next

		wipeCache(old)
	}

	currentFlight.value = bytes.Clone(value)
	currentFlight.err = err

	clear(value)

	if m.flights[rule.name] == currentFlight {
		delete(m.flights, rule.name)
	}

	close(currentFlight.done)
}

func (m *Manager) resolveDirect(ctx context.Context, rule *compiledRule) ([]byte, error) {
	m.mu.Lock()
	switch {
	case m.closed:
		m.mu.Unlock()
		return nil, newFailure(codeClosed)
	case m.rules[rule.name] != rule:
		m.mu.Unlock()
		return nil, newFailure(codeStaleGeneration)
	default:
		m.wg.Add(1)
		m.mu.Unlock()
	}

	defer m.wg.Done()

	ctx, cancel := context.WithTimeout(ctx, m.resolveTimeout)
	defer cancel()

	stop := context.AfterFunc(rule.ctx, cancel)
	defer stop()

	return m.resolveSource(ctx, rule.source)
}

func (m *Manager) resolveSource(ctx context.Context, source Source) ([]byte, error) {
	select {
	case m.workers <- struct{}{}:
		defer func() {
			<-m.workers
		}()
	case <-ctx.Done():
		return nil, newFailure(codeTimeout)
	}

	value, err := source.Resolve(ctx)
	if ctx.Err() != nil {
		clear(value)
		return nil, newFailure(codeTimeout)
	}

	if err != nil {
		clear(value)
		return nil, sourceFailure(err)
	}

	validated, err := validateSourceValue(value, m.maxValueBytes)
	clear(value)

	return validated, err
}

func (m *Manager) stateFailure(generation uint64, rules ...*compiledRule) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return newFailure(codeClosed)
	}

	if m.generation != generation {
		return newFailure(codeStaleGeneration)
	}

	for _, rule := range rules {
		if m.rules[rule.name] != rule {
			return newFailure(codeStaleGeneration)
		}
	}

	return nil
}

func wipeValues(values [][]byte) {
	for _, value := range values {
		clear(value)
	}
}
