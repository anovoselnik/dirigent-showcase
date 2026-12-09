package controlroot

import "maps"

// Setting sources name where an effective execution setting came from. They are
// recorded while policy is composed and never carry the setting's value.
const (
	SourceDefault = "default"
	SourceLocal   = ".dirigent/config.local.toml"
	SourceSession = "project session"
)

// ExecutionSettings lists the execution settings whose source doctor reports,
// keyed as they are written in config.local.toml.
var ExecutionSettings = []string{
	"implementation.providers",
	"care.providers",
	"care.review_providers",
	"implementation.timeout_seconds",
	"care.timeout_seconds",
	"care.skill",
	"care.review_skill",
}

// Source reports where an execution setting came from; unrecorded settings use
// their default (or are unset).
func (p Policy) Source(key string) string {
	if source := p.Sources[key]; source != "" {
		return source
	}
	return SourceDefault
}

// SetSource copies the map so policies copied by value never share sources.
func (p *Policy) SetSource(key, source string) {
	sources := maps.Clone(p.Sources)
	if sources == nil {
		sources = map[string]string{}
	}
	sources[key] = source
	p.Sources = sources
}
