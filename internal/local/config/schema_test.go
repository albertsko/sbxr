package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestGenerateSchemasUsesYAMLNamesAndApplyMetadata(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := GenerateSchemas(root); err != nil {
		t.Fatal(err)
	}

	for _, spec := range schemaSpecs {
		path := filepath.Join(root, "v1", string(spec.kind)+".json")

		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		var schema map[string]any
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}

		if got := schema["$id"]; got != schemaBaseURL+string(spec.kind)+".json" {
			t.Errorf("%s $id = %v, want versioned URL", path, got)
		}

		if err := checkApplyMetadata(schema, "$"); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

func TestHostSchemaUsesYAMLFieldNames(t *testing.T) {
	t.Parallel()

	schema := reflectSchema(schemaSpecs[1])

	data, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}

	var object map[string]any
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatal(err)
	}

	properties := object["properties"].(map[string]any)

	if _, ok := properties["ca_key_store"]; !ok {
		t.Error("host schema lacks ca_key_store YAML field")
	}

	if _, ok := properties["CAKeyStore"]; ok {
		t.Error("host schema contains Go field name CAKeyStore")
	}
}

func checkApplyMetadata(value any, path string) error {
	object, ok := value.(map[string]any)
	if !ok {
		return nil
	}

	if properties, ok := object["properties"].(map[string]any); ok {
		for name, property := range properties {
			propertyObject, ok := property.(map[string]any)
			if !ok {
				return fmt.Errorf("%s.properties.%s is not an object", path, name)
			}

			if _, ok := propertyObject["x-sbxr-apply"]; !ok {
				return fmt.Errorf("%s.properties.%s lacks x-sbxr-apply", path, name)
			}
		}
	}

	for name, child := range object {
		if err := checkApplyMetadata(child, path+"."+name); err != nil {
			return err
		}
	}

	return nil
}
