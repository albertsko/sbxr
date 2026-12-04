package config

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

const maxConfigBytes = 1 << 20

var (
	yamlErrorLinePattern = regexp.MustCompile(`line ([0-9]+)(?::([0-9]+))?`)
	// credentialTemplatePath matches the YAML path of a credential rule template.
	credentialTemplatePath = regexp.MustCompile(`(^|/)credentials/[0-9]+/template$`)
	yaml11BoolPattern      = regexp.MustCompile(`(?i)^(y|yes|n|no|on|off)$`)
	yaml11NumberPattern    = regexp.MustCompile(`^[+-]?(0[0-9]+|[0-9]+\.[0-9]*0)$`)
	tokenPrefixes          = []string{"sk-", "ghp_", "xoxb-"}
)

// ParseGlobal parses and validates config.yaml.
func ParseGlobal(file string, data []byte) (*Document[GlobalConfig], error) {
	return parseDocument(file, data, ValidateGlobal)
}

// ParseHost parses and validates a hosts/<name>.yaml file.
func ParseHost(file string, data []byte) (*Document[HostConfig], error) {
	return parseDocument(file, data, ValidateHost)
}

// ParsePreset parses and validates a presets/<name>.yaml file.
func ParsePreset(file string, data []byte) (*Document[PresetConfig], error) {
	return parseDocument(file, data, ValidatePreset)
}

func parseDocument[T any](file string, data []byte, validate func(*T) error) (*Document[T], error) {
	if len(data) > maxConfigBytes {
		return nil, configError(file, data, 1, 1, fmt.Sprintf("config exceeds the %d-byte limit", maxConfigBytes), "")
	}

	var node yaml.Node
	if err := yaml.Load(data, &node); err != nil {
		return nil, yamlConfigError(file, data, err)
	}

	if node.Kind != yaml.DocumentNode || len(node.Content) != 1 {
		return nil, configError(file, data, 1, 1, "config must contain exactly one YAML document", "")
	}

	var value T

	locations := make(map[string]Position)
	warnings := make([]Warning, 0)

	rootType := reflect.TypeOf(value)
	if err := inspectNode(file, data, node.Content[0], rootType, "", locations, &warnings); err != nil {
		return nil, err
	}

	if err := node.Load(&value, yaml.WithKnownFields()); err != nil {
		return nil, yamlConfigError(file, data, err)
	}

	normalizeValue(&value)

	if err := validate(&value); err != nil {
		root := node.Content[0]
		return nil, configError(file, data, root.Line, root.Column, err.Error(), "")
	}

	return &Document[T]{
		Path:      file,
		Node:      &node,
		Value:     value,
		Warnings:  warnings,
		raw:       bytes.Clone(data),
		locations: locations,
		snapshot:  nil,
	}, nil
}

func normalizeValue(value any) {
	switch typed := value.(type) {
	case *HostConfig:
		slices.Sort(typed.Presets)
		slices.SortFunc(typed.Shares, func(left, right Share) int {
			return strings.Compare(left.Path, right.Path)
		})
		slices.SortFunc(typed.Credentials, func(left, right Credential) int {
			return strings.Compare(string(left.Name), string(right.Name))
		})

		for index := range typed.Credentials {
			if domain, err := canonicalCredentialDomain(typed.Credentials[index].Domain); err == nil {
				typed.Credentials[index].Domain = domain
			}

			if header, err := canonicalCredentialHeader(typed.Credentials[index].Header); err == nil {
				typed.Credentials[index].Header = header
			}
		}

		if typed.Egress != nil {
			slices.Sort(typed.Egress.Allow)
			slices.Sort(typed.Egress.Deny)
		}

		if typed.Ports != nil {
			slices.Sort(typed.Ports.Allow)
			slices.Sort(typed.Ports.Deny)
		}
	case *PresetConfig:
		if typed.Egress != nil {
			slices.Sort(typed.Egress.Allow)
			slices.Sort(typed.Egress.Deny)
		}
	}
}

func inspectNode(
	file string,
	data []byte,
	node *yaml.Node,
	expected reflect.Type,
	path string,
	locations map[string]Position,
	warnings *[]Warning,
) error {
	if node.Anchor != "" {
		return nodeError(file, data, node, "YAML anchors are not allowed", "")
	}

	if node.Kind == yaml.AliasNode || node.Alias != nil {
		return nodeError(file, data, node, "YAML aliases are not allowed", "")
	}

	if node.Style&yaml.TaggedStyle != 0 && !isStandardTag(node.Tag) {
		return nodeError(file, data, node, fmt.Sprintf("custom YAML tag %q is not allowed", node.Tag), "")
	}

	if node.ShortTag() == "!!null" {
		return nodeError(file, data, node, "null values are not allowed; remove the key instead", "")
	}

	if node.Kind == yaml.ScalarNode {
		if err := inspectScalar(file, data, node, path, warnings); err != nil {
			return err
		}
	}

	for expected.Kind() == reflect.Pointer {
		expected = expected.Elem()
	}

	switch {
	case node.Kind == yaml.MappingNode && expected.Kind() == reflect.Struct:
		return inspectMapping(file, data, node, expected, path, locations, warnings)
	case node.Kind == yaml.SequenceNode && expected.Kind() == reflect.Slice:
		for index, child := range node.Content {
			childPath := path + "/" + strconv.Itoa(index)

			locations[childPath] = position(file, child)
			if err := inspectNode(file, data, child, expected.Elem(), childPath, locations, warnings); err != nil {
				return err
			}
		}
	default:
		for _, child := range node.Content {
			if err := inspectNode(file, data, child, expected, path, locations, warnings); err != nil {
				return err
			}
		}
	}

	return nil
}

func inspectMapping(
	file string,
	data []byte,
	node *yaml.Node,
	expected reflect.Type,
	path string,
	locations map[string]Position,
	warnings *[]Warning,
) error {
	if len(node.Content)%2 != 0 {
		return nodeError(file, data, node, "mapping has a key without a value", "")
	}

	fields := yamlFields(expected)

	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}

	seen := make(map[string]struct{}, len(node.Content)/2)
	for index := 0; index < len(node.Content); index += 2 {
		key := node.Content[index]
		value := node.Content[index+1]

		if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" {
			return nodeError(file, data, key, "mapping keys must be strings", "")
		}

		if key.Value == "<<" {
			return nodeError(file, data, key, "YAML merge keys are not allowed", "")
		}

		if _, ok := seen[key.Value]; ok {
			return nodeError(file, data, key, fmt.Sprintf("duplicate key %q", key.Value), "")
		}

		seen[key.Value] = struct{}{}

		fieldType, ok := fields[key.Value]
		if !ok {
			suggestion := nearestName(key.Value, names)
			if suggestion != "" {
				suggestion = strconv.Quote(suggestion)
			}

			return nodeError(file, data, key, fmt.Sprintf("unknown key %q", key.Value), suggestion)
		}

		childPath := path + "/" + key.Value

		locations[childPath] = position(file, value)
		if err := inspectNode(file, data, value, fieldType, childPath, locations, warnings); err != nil {
			return err
		}
	}

	return nil
}

func inspectScalar(file string, data []byte, node *yaml.Node, path string, warnings *[]Warning) error {
	plain := node.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) == 0
	if plain && (yaml11BoolPattern.MatchString(node.Value) || yaml11NumberPattern.MatchString(node.Value)) {
		*warnings = append(*warnings, Warning{
			Position: position(file, node),
			Message:  fmt.Sprintf("plain value %q may be read differently by YAML 1.1 tools; quote it", node.Value),
		})
	}

	if credentialTemplatePath.MatchString(path) && HasBracedSecret(node.Value) {
		*warnings = append(*warnings, Warning{
			Position: position(file, node),
			Message:  "credential template " + BracedSecretMessage + "; re-add the credential",
		})
	}

	if containsTokenLike([]byte(node.Value)) {
		return nodeError(
			file,
			data,
			node,
			"config values must not contain secret tokens",
			"use `sbxr cred add` to store the secret outside config",
		)
	}

	return nil
}

func yamlFields(structType reflect.Type) map[string]reflect.Type {
	fields := make(map[string]reflect.Type, structType.NumField())

	for field := range structType.Fields() {
		if !field.IsExported() {
			continue
		}

		tag := field.Tag.Get("yaml")

		name, _, _ := strings.Cut(tag, ",")
		if name == "" {
			name = strings.ToLower(field.Name)
		}

		if name == "-" {
			continue
		}

		fields[name] = field.Type
	}

	return fields
}

func isStandardTag(tag string) bool {
	switch tag {
	case "!!map", "!!seq", "!!str", "!!int", "!!float", "!!bool", "!!null", "!!timestamp",
		"tag:yaml.org,2002:map", "tag:yaml.org,2002:seq", "tag:yaml.org,2002:str",
		"tag:yaml.org,2002:int", "tag:yaml.org,2002:float", "tag:yaml.org,2002:bool",
		"tag:yaml.org,2002:null", "tag:yaml.org,2002:timestamp":
		return true
	default:
		return false
	}
}

func nearestName(value string, candidates []string) string {
	best := ""
	bestDistance := 4

	for _, candidate := range candidates {
		distance := editDistance(value, candidate)
		if distance < bestDistance {
			best = candidate
			bestDistance = distance
		}
	}

	return best
}

func editDistance(left, right string) int {
	previous := make([]int, len(right)+1)
	current := make([]int, len(right)+1)

	for index := range previous {
		previous[index] = index
	}

	for leftIndex, leftRune := range left {
		current[0] = leftIndex + 1

		for rightIndex, rightRune := range right {
			cost := 0
			if leftRune != rightRune {
				cost = 1
			}

			current[rightIndex+1] = min(
				current[rightIndex]+1,
				previous[rightIndex+1]+1,
				previous[rightIndex]+cost,
			)
		}

		previous, current = current, previous
	}

	return previous[len(right)]
}

func yamlConfigError(file string, data []byte, err error) error {
	line := 1
	column := 1

	match := yamlErrorLinePattern.FindStringSubmatch(err.Error())
	if len(match) > 1 {
		if parsed, parseErr := strconv.Atoi(match[1]); parseErr == nil {
			line = parsed
		}
	}

	if len(match) > 2 && match[2] != "" {
		if parsed, parseErr := strconv.Atoi(match[2]); parseErr == nil {
			column = parsed
		}
	} else {
		column = firstColumn(data, line)
	}

	message := err.Error()
	if containsTokenLike(data) {
		message = "config contains a credential-like value that cannot be shown"
	}

	return configError(file, data, line, column, message, "")
}

func nodeError(file string, data []byte, node *yaml.Node, message, suggestion string) error {
	return configError(file, data, node.Line, node.Column, message, suggestion)
}

func configError(file string, data []byte, line, column int, message, suggestion string) error {
	return &Error{
		Position:   Position{File: file, Line: max(line, 1), Column: max(column, 1)},
		Message:    message,
		Snippet:    lineSnippet(data, line),
		Suggestion: suggestion,
	}
}

func position(file string, node *yaml.Node) Position {
	return Position{File: file, Line: node.Line, Column: node.Column}
}

func lineSnippet(data []byte, line int) string {
	lines := bytes.Split(data, []byte("\n"))
	if line < 1 || line > len(lines) {
		return ""
	}

	snippet := string(lines[line-1])
	if containsTokenLike(lines[line-1]) {
		return "<redacted>"
	}

	return snippet
}

func containsTokenLike(value []byte) bool {
	lower := strings.ToLower(string(value))

	for _, prefix := range tokenPrefixes {
		offset := 0
		for {
			index := strings.Index(lower[offset:], prefix)
			if index < 0 {
				break
			}

			index += offset
			if index == 0 || !isTokenWordByte(lower[index-1]) {
				return true
			}

			offset = index + len(prefix)
		}
	}

	return false
}

func isTokenWordByte(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= '0' && value <= '9' || value == '_'
}

func firstColumn(data []byte, line int) int {
	snippet := lineSnippet(data, line)
	return len(snippet) - len(strings.TrimLeft(snippet, " \t")) + 1
}

// IsConfigError reports whether err contains a source-positioned config error.
func IsConfigError(err error) bool {
	var target *Error
	return errors.As(err, &target)
}
