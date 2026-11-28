package config

import (
	"fmt"
	"strings"

	"go.yaml.in/yaml/v4"
)

// Edit sets or deletes one slash-separated mapping path.
type Edit struct {
	Path   string
	Value  any
	Delete bool
}

// EditGlobal applies edits to a global config document and validates the result.
func EditGlobal(document *Document[GlobalConfig], edits ...Edit) (*Document[GlobalConfig], error) {
	working := *document
	working.Node = cloneNode(document.Node)

	if err := applyEdits(working.Node, edits); err != nil {
		return nil, err
	}

	data, err := FormatGlobal(&working)
	if err != nil {
		return nil, err
	}

	edited, err := ParseGlobal(document.Path, data)
	if err != nil {
		return nil, err
	}

	inheritReadState(edited, document)

	return edited, nil
}

// EditHost applies edits to a host config document and validates the result.
func EditHost(document *Document[HostConfig], edits ...Edit) (*Document[HostConfig], error) {
	working := *document
	working.Node = cloneNode(document.Node)

	if err := applyEdits(working.Node, edits); err != nil {
		return nil, err
	}

	data, err := FormatHost(&working)
	if err != nil {
		return nil, err
	}

	edited, err := ParseHost(document.Path, data)
	if err != nil {
		return nil, err
	}

	inheritReadState(edited, document)

	return edited, nil
}

// EditPreset applies edits to a preset document and validates the result.
func EditPreset(document *Document[PresetConfig], edits ...Edit) (*Document[PresetConfig], error) {
	working := *document
	working.Node = cloneNode(document.Node)

	if err := applyEdits(working.Node, edits); err != nil {
		return nil, err
	}

	data, err := FormatPreset(&working)
	if err != nil {
		return nil, err
	}

	edited, err := ParsePreset(document.Path, data)
	if err != nil {
		return nil, err
	}

	inheritReadState(edited, document)

	return edited, nil
}

func applyEdits(document *yaml.Node, edits []Edit) error {
	if document == nil || document.Kind != yaml.DocumentNode || len(document.Content) != 1 {
		return fmt.Errorf("edit config: expected one YAML document")
	}

	for _, edit := range edits {
		parts := strings.Split(strings.Trim(edit.Path, "/"), "/")
		if len(parts) == 0 || parts[0] == "" {
			return fmt.Errorf("edit config: path %q is invalid", edit.Path)
		}

		if err := editMapping(document.Content[0], parts, edit); err != nil {
			return err
		}
	}

	return nil
}

func editMapping(mapping *yaml.Node, parts []string, edit Edit) error {
	if mapping.Kind != yaml.MappingNode {
		return fmt.Errorf("edit config path %q: %q is not a mapping", edit.Path, parts[0])
	}

	index := mappingIndex(mapping, parts[0])
	if len(parts) > 1 {
		if index < 0 {
			key, child := newMappingPair(parts[0])
			mapping.Content = append(mapping.Content, key, child)
			index = len(mapping.Content) - 2
		}

		return editMapping(mapping.Content[index+1], parts[1:], edit)
	}

	if edit.Delete {
		if index >= 0 {
			mapping.Content = append(mapping.Content[:index], mapping.Content[index+2:]...)
		}

		return nil
	}

	var replacement yaml.Node
	if err := replacement.Encode(edit.Value); err != nil {
		return fmt.Errorf("edit config path %q: encode value: %w", edit.Path, err)
	}

	if index < 0 {
		key := &yaml.Node{}
		key.SetString(parts[0])
		mapping.Content = append(mapping.Content, key, &replacement)

		return nil
	}

	current := mapping.Content[index+1]
	replacement.HeadComment = current.HeadComment
	replacement.LineComment = current.LineComment
	replacement.FootComment = current.FootComment
	mapping.Content[index+1] = &replacement

	return nil
}

func mappingIndex(mapping *yaml.Node, name string) int {
	for index := 0; index < len(mapping.Content); index += 2 {
		if mapping.Content[index].Value == name {
			return index
		}
	}

	return -1
}

func newMappingPair(name string) (*yaml.Node, *yaml.Node) {
	key := &yaml.Node{}
	key.SetString(name)

	value := &yaml.Node{}
	value.Kind = yaml.MappingNode
	value.Tag = "!!map"

	return key, value
}

func inheritReadState[T any](edited, original *Document[T]) {
	edited.raw = original.raw
	edited.snapshot = original.snapshot
}

func cloneNode(node *yaml.Node) *yaml.Node {
	if node == nil {
		return nil
	}

	cloned := *node
	cloned.Alias = nil
	cloned.Content = make([]*yaml.Node, len(node.Content))

	for index, child := range node.Content {
		cloned.Content[index] = cloneNode(child)
	}

	return &cloned
}

func parseNode[T any](
	path string,
	node *yaml.Node,
	parse func(string, []byte) (*Document[T], error),
) (*Document[T], error) {
	data, err := yaml.Dump(cloneNode(node), yaml.WithIndent(2))
	if err != nil {
		return nil, fmt.Errorf("encode edited config %s: %w", path, err)
	}

	return parse(path, data)
}
