package workerapi

import "context"

// Publication contains references and bounded PR copy, never source or patches.
type Publication struct {
	BaseRef      string `json:"base_ref"`
	BaseSHA      string `json:"base_sha"`
	Body         string `json:"body"`
	Branch       string `json:"branch"`
	Draft        bool   `json:"draft"`
	ExpectedHead string `json:"expected_head"`
	HeadSHA      string `json:"head_sha"`
	Title        string `json:"title"`
}
type PublicationExecutor interface {
	Recheck(context.Context, ResourceTarget, Publication, EffectAuthorization) error
	Publish(context.Context, ResourceTarget, Publication, string, EffectAuthorization) (string, error)
}
