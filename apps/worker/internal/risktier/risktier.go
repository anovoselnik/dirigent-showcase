// Package risktier classifies a pull request's Risk tier from a repository's
// Risk tier map. It is pure: the caller supplies the map content read from the
// target branch and the paths and changed-line count of the Reviewed change.
package risktier

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// MapPath is the Risk tier map's location in a repository.
const MapPath = ".dirigent/risk-tiers.toml"

// policyPrefix is the directory of a repository's committed Dirigent policy.
const policyPrefix = ".dirigent/"

// Reason says why no tier applies. The list is fixed; Rails words each one.
type Reason string

const (
	MapMissing        Reason = "map_missing"
	MapInvalid        Reason = "map_invalid"
	MapEmpty          Reason = "map_empty"
	DuplicateTierName Reason = "duplicate_tier_name"
)

// Input is everything a classification depends on. MapPresent is false when
// the target branch has no map; Map is then ignored.
type Input struct {
	Map          []byte
	MapPresent   bool
	Paths        []string
	ChangedLines int64
}

// Result is a tier, or the reason no tier applies. ChangesPolicy and
// ChangedLines are reported either way.
type Result struct {
	Tier string
	// MaxChangedLines is the tier's limit; zero means the tier has none.
	MaxChangedLines int64
	OverLimit       bool
	ChangedLines    int64
	// ChangesPolicy reports a change to any committed file under .dirigent/,
	// whatever tier those paths would get.
	ChangesPolicy bool
	Reason        Reason
	// Detail explains an invalid map without quoting its content.
	Detail string
}

type tier struct {
	name     string
	patterns []pattern
	limit    int64
}

type pattern struct {
	exclude bool
	dirOnly bool
	match   *regexp.Regexp
}

// Classify returns the pull request's tier: the most restrictive tier among
// its paths, where a path takes the most restrictive tier whose list matches
// it after that tier's own exclusions, and the first tier when none does.
func Classify(input Input) Result {
	result := Result{ChangedLines: input.ChangedLines}
	for _, path := range input.Paths {
		if strings.HasPrefix(path, policyPrefix) {
			result.ChangesPolicy = true
		}
	}
	if !input.MapPresent {
		result.Reason = MapMissing
		return result
	}
	tiers, reason, detail := parse(input.Map)
	if reason != "" {
		result.Reason, result.Detail = reason, detail
		return result
	}
	// A change with no paths cannot lower the tier below the first one.
	index := len(tiers) - 1
	if len(input.Paths) == 0 {
		index = 0
	}
	for _, path := range input.Paths {
		index = min(index, pathTier(tiers, path))
	}
	chosen := tiers[index]
	result.Tier, result.MaxChangedLines = chosen.name, chosen.limit
	result.OverLimit = chosen.limit > 0 && input.ChangedLines > chosen.limit
	return result
}

func pathTier(tiers []tier, path string) int {
	for index, tier := range tiers {
		if tier.matches(path) {
			return index
		}
	}
	return 0
}

// matches applies the tier's list as gitignore does: the last pattern that
// matches the path decides, so a later "!" pattern releases the path.
func (t tier) matches(path string) bool {
	included := false
	for _, pattern := range t.patterns {
		if pattern.matches(path) {
			included = !pattern.exclude
		}
	}
	return included
}

// matches reports whether the pattern matches the file path or one of the
// directories containing it. A directory-only pattern matches only those.
func (p pattern) matches(path string) bool {
	if !p.dirOnly && p.match.MatchString(path) {
		return true
	}
	for i := 0; i < len(path); i++ {
		if path[i] == '/' && p.match.MatchString(path[:i]) {
			return true
		}
	}
	return false
}

type document struct {
	Tier []struct {
		Name            string   `toml:"name"`
		Paths           []string `toml:"paths"`
		MaxChangedLines *int64   `toml:"max_changed_lines"`
	} `toml:"tier"`
}

func parse(content []byte) ([]tier, Reason, string) {
	var doc document
	decoder := toml.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&doc); err != nil {
		var strict *toml.StrictMissingError
		if errors.As(err, &strict) {
			return nil, MapInvalid, "the map has a key other than name, paths and max_changed_lines"
		}
		return nil, MapInvalid, "the map is not valid TOML"
	}
	if len(doc.Tier) == 0 {
		return nil, MapEmpty, ""
	}
	tiers := make([]tier, 0, len(doc.Tier))
	seen := map[string]bool{}
	for position, entry := range doc.Tier {
		name := strings.TrimSpace(entry.Name)
		if name == "" || name != entry.Name || len(name) > 64 {
			return nil, MapInvalid, fmt.Sprintf("tier %d needs a name of at most 64 characters without surrounding spaces", position+1)
		}
		if seen[name] {
			return nil, DuplicateTierName, fmt.Sprintf("tier name %q appears more than once", name)
		}
		seen[name] = true
		current := tier{name: name}
		if entry.MaxChangedLines != nil {
			if *entry.MaxChangedLines < 1 {
				return nil, MapInvalid, fmt.Sprintf("tier %q needs a positive max_changed_lines", name)
			}
			current.limit = *entry.MaxChangedLines
		}
		for _, raw := range entry.Paths {
			compiled, err := compile(raw)
			if err != nil {
				return nil, MapInvalid, fmt.Sprintf("tier %q has an invalid pattern: %v", name, err)
			}
			current.patterns = append(current.patterns, compiled)
		}
		tiers = append(tiers, current)
	}
	return tiers, "", ""
}

// compile turns one gitignore-style pattern into a matcher. A pattern with a
// slash before its end is relative to the repository root; one without
// matches a name at any depth. A trailing slash matches directories only.
func compile(raw string) (pattern, error) {
	var result pattern
	text := raw
	if strings.HasPrefix(text, "!") {
		result.exclude, text = true, text[1:]
	}
	if strings.HasSuffix(text, "/") {
		result.dirOnly, text = true, strings.TrimRight(text, "/")
	}
	if strings.TrimSpace(text) == "" {
		return result, errors.New("the pattern is empty")
	}
	anchored := strings.Contains(text, "/")
	text = strings.TrimPrefix(text, "/")
	if text == "" {
		return result, errors.New("the pattern names only the root")
	}
	if !anchored {
		text = "**/" + text
	}
	var expression strings.Builder
	expression.WriteString("^")
	for i := 0; i < len(text); {
		switch {
		case strings.HasPrefix(text[i:], "**/") && (i == 0 || text[i-1] == '/'):
			expression.WriteString("(?:.*/)?")
			i += 3
		case text[i:] == "**" && i > 0 && text[i-1] == '/':
			expression.WriteString(".*")
			i += 2
		case text[i] == '*':
			for i < len(text) && text[i] == '*' {
				i++
			}
			expression.WriteString("[^/]*")
		case text[i] == '?':
			expression.WriteString("[^/]")
			i++
		case text[i] == '\\':
			if i+1 >= len(text) {
				return result, errors.New("the pattern ends with an escape")
			}
			expression.WriteString(regexp.QuoteMeta(text[i+1 : i+2]))
			i += 2
		case text[i] == '[':
			end := strings.IndexByte(text[i+1:], ']')
			if end < 0 {
				return result, errors.New("a character class is not closed")
			}
			class := text[i+1 : i+1+end]
			if class == "" || class == "!" || class == "^" {
				// "]" first in a class is a literal; look for the next close.
				next := strings.IndexByte(text[i+2+end:], ']')
				if next < 0 {
					return result, errors.New("a character class is not closed")
				}
				class = text[i+1 : i+2+end+next]
				end += next + 1
			}
			negated := false
			if class[0] == '!' || class[0] == '^' {
				negated, class = true, class[1:]
			}
			expression.WriteString("[")
			if negated {
				expression.WriteString("^/")
			}
			for _, r := range class {
				if r == '\\' || r == '[' || r == ']' {
					expression.WriteString(`\`)
				}
				expression.WriteRune(r)
			}
			expression.WriteString("]")
			i += end + 2
		default:
			expression.WriteString(regexp.QuoteMeta(text[i : i+1]))
			i++
		}
	}
	expression.WriteString("$")
	match, err := regexp.Compile(expression.String())
	if err != nil {
		return result, errors.New("the pattern has an invalid character class")
	}
	result.match = match
	return result, nil
}
