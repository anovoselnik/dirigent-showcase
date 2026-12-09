package controlroot

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

const (
	sharedFile = ".dirigent/config.toml"
	localFile  = ".dirigent/config.local.toml"
)

// decodeStrict names the offending key and file but never a value. Key names
// are not secret; values may be, so errors carry only keys and line numbers.
func decodeStrict(data []byte, target any, file string, explain func(key string) string) error {
	values := map[string]any{}
	if err := toml.Unmarshal(data, &values); err != nil {
		var syntax *toml.DecodeError
		if errors.As(err, &syntax) {
			row, _ := syntax.Position()
			return fmt.Errorf("invalid %s: malformed TOML on line %d (values withheld)", file, row)
		}
		if duplicate := duplicateKey.FindStringSubmatch(err.Error()); duplicate != nil {
			return fmt.Errorf("invalid %s: key %q is defined more than once (values withheld)", file, duplicate[1])
		}
		return fmt.Errorf("invalid %s: malformed TOML (values withheld)", file)
	}
	// Type errors from the decoder do not identify their key, so each leaf is
	// decoded on its own to find the first one the schema cannot accept.
	kind := reflect.TypeOf(target).Elem()
	for _, leaf := range leaves(values, nil) {
		document, err := toml.Marshal(nest(leaf.key, leaf.value))
		if err != nil {
			continue
		}
		err = toml.NewDecoder(bytes.NewReader(document)).DisallowUnknownFields().Decode(reflect.New(kind).Interface())
		var unknown *toml.StrictMissingError
		if errors.As(err, &unknown) {
			key := leaf.key
			for _, missing := range unknown.Errors {
				if len(missing.Key()) > len(key) {
					key = missing.Key()
				}
			}
			return fmt.Errorf("invalid %s: %s (values withheld)", file, explain(strings.Join(key, ".")))
		}
		if err != nil {
			return fmt.Errorf("invalid %s: key %q has an unsupported value type (values withheld)", file, strings.Join(leaf.key, "."))
		}
	}
	if toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(target) != nil {
		return fmt.Errorf("invalid %s: unsupported fields (values withheld)", file)
	}
	return nil
}

type leaf struct {
	key   []string
	value any
}

// Arrays, including arrays of tables, are decoded as one leaf; empty tables are
// kept so an unknown section without keys is still reported.
func leaves(values map[string]any, prefix []string) []leaf {
	var found []leaf
	for name, value := range values {
		key := append(slices.Clone(prefix), name)
		if table, ok := value.(map[string]any); ok && len(table) > 0 {
			found = append(found, leaves(table, key)...)
		} else {
			found = append(found, leaf{key, value})
		}
	}
	slices.SortFunc(found, func(a, b leaf) int { return slices.Compare(a.key, b.key) })
	return found
}

func nest(key []string, value any) map[string]any {
	if len(key) == 1 {
		return map[string]any{key[0]: value}
	}
	return map[string]any{key[0]: nest(key[1:], value)}
}

func under(key string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if key == prefix || strings.HasPrefix(key, prefix+".") {
			return true
		}
	}
	return false
}

var (
	duplicateKey = regexp.MustCompile(`^toml: key (.+) is already defined$`)
	identityKeys = []string{"schema_version", "api_origin", "project_id", "repository", "dependencies", "skills", "labels", "setup", "verify", "max_open_pull_requests"}
	// Authority is composed from the Rails project session, never either file.
	authorityKeys      = []string{"implementation.enabled", "implementation.automatic", "care.mode", "care.allowed_pull_requests", "care.branch_update", "care.maintenance"}
	localExecutionKeys = []string{"implementation.providers", "implementation.timeout_seconds", "care.providers", "care.review_providers", "care.skill", "care.review_skill", "care.timeout_seconds"}
)

func explainShared(key string) string {
	switch {
	case under(key, localExecutionKeys...):
		return fmt.Sprintf("key %q is a machine execution setting; move it to ignored %s", key, localFile)
	case under(key, authorityKeys...):
		return fmt.Sprintf("key %q is development or effect authority, which comes from the Rails project and cannot be stored in the checkout", key)
	}
	return fmt.Sprintf("unknown key %q; credential fields are forbidden", key)
}

func explainLocal(key string) string {
	switch {
	case under(key, identityKeys...):
		return fmt.Sprintf("key %q is project identity or shared project policy and belongs only in %s", key, sharedFile)
	case under(key, authorityKeys...):
		return fmt.Sprintf("key %q is development or effect authority, which comes from the Rails project and cannot be set locally", key)
	}
	return fmt.Sprintf("unknown key %q; only documented machine execution and environment fields are allowed, and credentials are never read from configuration", key)
}
