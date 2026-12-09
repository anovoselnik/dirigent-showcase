package agenthost

import (
	"encoding/json"
	"errors"

	"github.com/getkin/kin-openapi/openapi3"
)

// ReviewResult is the structured result of one PR review pass. It stays in the
// worker: the controller publishes it on the pull request and only the
// published review crosses to anyone else.
type ReviewResult struct {
	SchemaVersion int              `json:"schema_version"`
	HeadSHA       string           `json:"head_sha"`
	BaseSHA       string           `json:"base_sha"`
	Conclusion    string           `json:"conclusion"`
	Summary       string           `json:"summary"`
	Findings      []ReviewFinding  `json:"findings"`
	SpecEvidence  []ReviewEvidence `json:"spec_evidence"`
	// Confirmations report, for earlier addressed findings, whether the
	// repair fixed them.
	Confirmations []ReviewConfirmation `json:"confirmations"`
}

// ReviewConfirmation reports whether an earlier addressed Review finding is
// fixed. Body says why an unfixed finding still holds.
type ReviewConfirmation struct {
	Finding string `json:"finding"`
	Status  string `json:"status"`
	Body    string `json:"body"`
}

// Confirmation statuses of an earlier addressed finding.
const (
	FindingFixed   = "fixed"
	FindingUnfixed = "unfixed"
)

// ReviewFinding is one Review finding. Line 0 or a line outside the reviewed
// diff places the finding in the review body instead of an inline thread.
type ReviewFinding struct {
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Severity string `json:"severity"`
	Category string `json:"category"`
	Body     string `json:"body"`
}

// ReviewEvidence records what the reviewer found for one required spec reference.
type ReviewEvidence struct {
	Reference string `json:"reference"`
	Summary   string `json:"summary"`
}

// Strict like every provider result schema: closed objects, every property required.
const reviewSchema = `{"type":"object","additionalProperties":false,"required":["schema_version","head_sha","base_sha","conclusion","summary","findings","spec_evidence","confirmations"],"properties":{"schema_version":{"type":"integer","enum":[1]},"head_sha":{"type":"string","pattern":"^[a-f0-9]{40}$"},"base_sha":{"type":"string","pattern":"^[a-f0-9]{40}$"},"conclusion":{"type":"string","enum":["clean","findings"]},"summary":{"type":"string","minLength":1,"maxLength":2000},"findings":{"type":"array","maxItems":20,"items":{"type":"object","additionalProperties":false,"required":["path","line","severity","category","body"],"properties":{"path":{"type":"string","maxLength":500},"line":{"type":"integer","minimum":0},"severity":{"type":"string","enum":["blocking","suggestion"]},"category":{"type":"string","enum":["spec","correctness","standards","tests"]},"body":{"type":"string","minLength":1,"maxLength":3000}}}},"spec_evidence":{"type":"array","maxItems":20,"items":{"type":"object","additionalProperties":false,"required":["reference","summary"],"properties":{"reference":{"type":"string","minLength":1,"maxLength":500},"summary":{"type":"string","minLength":1,"maxLength":1000}}}},"confirmations":{"type":"array","maxItems":20,"items":{"type":"object","additionalProperties":false,"required":["finding","status","body"],"properties":{"finding":{"type":"string","pattern":"^[A-Za-z0-9._-]{1,64}$"},"status":{"type":"string","enum":["fixed","unfixed"]},"body":{"type":"string","minLength":1,"maxLength":3000}}}}}}`

func (r ReviewResult) Validate() error {
	var schema openapi3.Schema
	if err := json.Unmarshal([]byte(reviewSchema), &schema); err != nil {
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
		return errors.New("review output violates the review schema")
	}
	if (r.Conclusion == "clean") != (len(r.Findings) == 0) {
		return errors.New("review conclusion must be clean exactly when it has no findings")
	}
	return nil
}
