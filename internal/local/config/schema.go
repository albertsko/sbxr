package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/invopop/jsonschema"
)

type schemaSpec struct {
	kind  FileKind
	title string
	value any
}

var schemaSpecs = []schemaSpec{
	{kind: GlobalKind, title: "sbxr global config", value: GlobalConfig{}},
	{kind: HostKind, title: "sbxr host config", value: HostConfig{}},
	{kind: PresetKind, title: "sbxr egress preset", value: PresetConfig{}},
}

// GenerateSchemas writes the versioned JSON Schemas below root.
func GenerateSchemas(root string) error {
	versionDir := filepath.Join(root, fmt.Sprintf("v%d", CurrentVersion))
	if err := os.MkdirAll(versionDir, 0o750); err != nil {
		return fmt.Errorf("create schema directory %s: %w", versionDir, err)
	}

	for _, spec := range schemaSpecs {
		schema := reflectSchema(spec)

		data, err := json.MarshalIndent(schema, "", "  ")
		if err != nil {
			return fmt.Errorf("encode %s schema: %w", spec.kind, err)
		}

		data = append(data, '\n')

		path := filepath.Join(versionDir, string(spec.kind)+".json")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return fmt.Errorf("write %s schema: %w", spec.kind, err)
		}
	}

	return nil
}

func reflectSchema(spec schemaSpec) *jsonschema.Schema {
	reflector := &jsonschema.Reflector{
		BaseSchemaID:               jsonschema.ID(schemaBaseURL),
		Anonymous:                  false,
		AssignAnchor:               false,
		AllowAdditionalProperties:  false,
		RequiredFromJSONSchemaTags: true,
		DoNotReference:             false,
		ExpandedStruct:             true,
		FieldNameTag:               "yaml",
		IgnoredTypes:               nil,
		Lookup:                     nil,
		Mapper:                     nil,
		Namer:                      nil,
		KeyNamer:                   nil,
		AdditionalFields:           nil,
		LookupComment:              nil,
		CommentMap:                 nil,
	}

	schema := reflector.Reflect(spec.value)
	schema.ID = jsonschema.ID(schemaBaseURL + string(spec.kind) + ".json")
	schema.Title = spec.title

	return schema
}
