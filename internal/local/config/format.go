package config

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v4"
)

// FileKind identifies a config repository and schema.
type FileKind string

const (
	GlobalKind FileKind = "global" // GlobalKind identifies config.yaml.
	HostKind   FileKind = "host"   // HostKind identifies a hosts/<name>.yaml file.
	PresetKind FileKind = "preset" // PresetKind identifies a presets/<name>.yaml file.
)

const schemaBaseURL = "https://schemas.sbxr.dev/v1/"

// FormatGlobal returns the canonical YAML representation of a global config document.
func FormatGlobal(document *Document[GlobalConfig]) ([]byte, error) {
	return formatDocument(GlobalKind, document.Node, reflect.TypeFor[GlobalConfig]())
}

// FormatHost returns the canonical YAML representation of a host config document.
func FormatHost(document *Document[HostConfig]) ([]byte, error) {
	return formatDocument(HostKind, document.Node, reflect.TypeFor[HostConfig]())
}

// FormatPreset returns the canonical YAML representation of a preset document.
func FormatPreset(document *Document[PresetConfig]) ([]byte, error) {
	return formatDocument(PresetKind, document.Node, reflect.TypeFor[PresetConfig]())
}

func formatDocument(kind FileKind, document *yaml.Node, valueType reflect.Type) ([]byte, error) {
	if document == nil || document.Kind != yaml.DocumentNode || len(document.Content) != 1 {
		return nil, fmt.Errorf("format %s config: expected one YAML document", kind)
	}

	removeModelines(document)
	canonicalizeNode(document.Content[0], valueType, "")

	data, err := yaml.Dump(document, yaml.WithIndent(2))
	if err != nil {
		return nil, fmt.Errorf("format %s config: %w", kind, err)
	}

	data = bytes.TrimPrefix(data, []byte("---\n"))
	modeline := []byte("# yaml-language-server: $schema=" + schemaBaseURL + string(kind) + ".json\n")

	return append(modeline, data...), nil
}

func canonicalizeNode(node *yaml.Node, expected reflect.Type, path string) {
	node.Style &^= yaml.FlowStyle | yaml.TaggedStyle

	if expected == nil {
		for _, child := range node.Content {
			canonicalizeNode(child, nil, path)
		}

		return
	}

	for expected.Kind() == reflect.Pointer {
		expected = expected.Elem()
	}

	switch {
	case node.Kind == yaml.MappingNode && expected.Kind() == reflect.Struct:
		reorderMapping(node, expected)
		fields := yamlFields(expected)

		for index := 0; index < len(node.Content); index += 2 {
			name := node.Content[index].Value
			canonicalizeNode(node.Content[index], reflect.TypeFor[string](), path+"/"+name)
			canonicalizeNode(node.Content[index+1], fields[name], path+"/"+name)
		}
	case node.Kind == yaml.SequenceNode && expected.Kind() == reflect.Slice:
		sortSequence(node, path)

		for index, child := range node.Content {
			canonicalizeNode(child, expected.Elem(), path+"/"+fmt.Sprint(index))
		}
	default:
		for _, child := range node.Content {
			canonicalizeNode(child, expected, path)
		}
	}

	if node.Kind == yaml.ScalarNode && !strings.Contains(node.Value, "\n") {
		node.Style &^= yaml.DoubleQuotedStyle | yaml.SingleQuotedStyle | yaml.LiteralStyle | yaml.FoldedStyle
	}
}

func reorderMapping(node *yaml.Node, structType reflect.Type) {
	pairs := make(map[string][]*yaml.Node, len(node.Content)/2)
	for index := 0; index < len(node.Content); index += 2 {
		pairs[node.Content[index].Value] = node.Content[index : index+2]
	}

	content := make([]*yaml.Node, 0, len(node.Content))

	for field := range structType.Fields() {
		if !field.IsExported() {
			continue
		}

		name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if name == "" {
			name = strings.ToLower(field.Name)
		}

		if pair, ok := pairs[name]; ok {
			content = append(content, pair...)

			delete(pairs, name)
		}
	}

	names := make([]string, 0, len(pairs))
	for name := range pairs {
		names = append(names, name)
	}

	slices.Sort(names)

	for _, name := range names {
		content = append(content, pairs[name]...)
	}

	node.Content = content
}

func sortSequence(node *yaml.Node, path string) {
	switch lastPathPart(path) {
	case "allow", "deny", "presets":
		sort.SliceStable(node.Content, func(left, right int) bool {
			return node.Content[left].Value < node.Content[right].Value
		})
	case "shares":
		sort.SliceStable(node.Content, func(left, right int) bool {
			return mappingScalar(node.Content[left], "path") < mappingScalar(node.Content[right], "path")
		})
	case "credentials":
		sort.SliceStable(node.Content, func(left, right int) bool {
			return mappingScalar(node.Content[left], "name") < mappingScalar(node.Content[right], "name")
		})
	}
}

func mappingScalar(node *yaml.Node, name string) string {
	if node.Kind != yaml.MappingNode {
		return ""
	}

	for index := 0; index < len(node.Content); index += 2 {
		if node.Content[index].Value == name {
			return node.Content[index+1].Value
		}
	}

	return ""
}

func lastPathPart(path string) string {
	_, part, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if _, after, ok := strings.CutLast(path, "/"); ok {
		part = after
	}

	return part
}

func removeModelines(node *yaml.Node) {
	node.HeadComment = withoutModeline(node.HeadComment)
	node.LineComment = withoutModeline(node.LineComment)
	node.FootComment = withoutModeline(node.FootComment)

	for _, child := range node.Content {
		removeModelines(child)
	}
}

func withoutModeline(comment string) string {
	lines := strings.Split(comment, "\n")
	lines = slices.DeleteFunc(lines, func(line string) bool {
		return strings.Contains(line, "yaml-language-server:") && strings.Contains(line, "$schema=")
	})

	return strings.Trim(strings.Join(lines, "\n"), "\n")
}
