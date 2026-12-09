package agenthost

import (
	"encoding/json"
	"errors"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/getkin/kin-openapi/openapi3"
)

type CareResult struct {
	SchemaVersion   int            `json:"schema_version"`
	HeadSHA         string         `json:"head_sha"`
	BaseSHA         string         `json:"base_sha"`
	Outcome         string         `json:"outcome"`
	Findings        []string       `json:"findings"`
	Evidence        []CareEvidence `json:"evidence"`
	Proposals       []CareProposal `json:"proposed_effects"`
	Verification    []string       `json:"verification"`
	NextWakeSeconds int            `json:"next_wake_seconds"`
	Handoff         string         `json:"handoff"`
}
type CareEvidence struct {
	Kind      string `json:"kind"`
	Summary   string `json:"summary"`
	Reference string `json:"reference"`
}
type CareProposal struct {
	Kind        string `json:"kind"`
	Disposition string `json:"disposition"`
	Target      string `json:"target"`
	Body        string `json:"body"`
}

// Provider and coordinator use one structural contract. Local care adds only
// semantic checks against the observed generation, head/base, and known blockers.
// Providers enforce it as strict structured output: every object closes
// additional properties and requires every property, so a value with nothing
// to say is an explicit empty one (disposition "none"), never an omitted key.
func careContract() (*openapi3.Schema, error) {
	spec, err := workerv1.GetSwagger()
	if err != nil {
		return nil, err
	}
	return spec.Components.Schemas["CareOutcome"].Value, nil
}
func careSchemaJSON() (string, error) {
	schema, err := careContract()
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(schema)
	return string(data), err
}
func (r CareResult) Validate() error {
	schema, err := careContract()
	if err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	var document any
	if err := json.Unmarshal(data, &document); err != nil {
		return err
	}
	if err := schema.VisitJSON(document); err != nil {
		return errors.New("care output violates the shared schema")
	}
	return nil
}
