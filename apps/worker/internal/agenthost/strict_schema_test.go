package agenthost

import (
	"encoding/json"
	"slices"
	"sort"
	"testing"
)

// Strict structured output rejects a schema whose objects leave any property
// out of required or leave additional properties open. The provider reports
// that as an invalid request, so no turn using the schema can ever succeed.
func TestProviderResultSchemasAreStrict(t *testing.T) {
	care, err := careSchemaJSON()
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"care": care, "implementation": implementationSchema, "review": reviewSchema} {
		var schema any
		if err := json.Unmarshal([]byte(text), &schema); err != nil {
			t.Fatalf("%s schema: %v", name, err)
		}
		objects := 0
		checkStrictSchema(t, name, schema, &objects)
		if objects == 0 {
			t.Fatalf("%s schema declares no object", name)
		}
	}
}

func checkStrictSchema(t *testing.T, path string, node any, objects *int) {
	t.Helper()
	switch value := node.(type) {
	case []any:
		for _, item := range value {
			checkStrictSchema(t, path+"[]", item, objects)
		}
	case map[string]any:
		properties, _ := value["properties"].(map[string]any)
		if value["type"] == "object" || properties != nil {
			*objects++
			if closed, ok := value["additionalProperties"].(bool); !ok || closed {
				t.Errorf("%s: additionalProperties must be false", path)
			}
			var required []string
			for _, name := range asList(value["required"]) {
				required = append(required, name.(string))
			}
			var missing []string
			for name := range properties {
				if !slices.Contains(required, name) {
					missing = append(missing, name)
				}
			}
			sort.Strings(missing)
			if len(missing) > 0 {
				t.Errorf("%s: required must include every property; missing %v", path, missing)
			}
		}
		for key, child := range value {
			if key == "properties" {
				for name, property := range properties {
					checkStrictSchema(t, path+"."+name, property, objects)
				}
				continue
			}
			checkStrictSchema(t, path+"."+key, child, objects)
		}
	}
}

func asList(value any) []any {
	list, _ := value.([]any)
	return list
}
