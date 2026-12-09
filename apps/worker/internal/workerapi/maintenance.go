package workerapi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

type Maintenance struct {
	Promotion         string `json:"promotion,omitempty"`
	UpdateStrategy    string `json:"update_strategy,omitempty"`
	BaseRef           string `json:"base_ref,omitempty"`
	UpdatePolicy      string `json:"update_policy,omitempty"`
	WorkflowRunID     string `json:"workflow_run_id,omitempty"`
	RunAttempt        string `json:"run_attempt,omitempty"`
	BaseSHA           string `json:"base_sha"`
	Body              string `json:"body"`
	BotLogin          string `json:"bot_login"`
	Branch            string `json:"branch"`
	ExpectedHead      string `json:"expected_head"`
	HeadSHA           string `json:"head_sha"`
	ShadowEvidenceSHA string `json:"shadow_evidence_sha256"`
	ThreadID          string `json:"thread_id"`
}

func (p Maintenance) Kind() string {
	if p.Promotion != "" {
		return "promote_pull_request"
	}
	if p.UpdateStrategy == "merge" {
		return "update_pull_request"
	}
	if p.UpdateStrategy == "rebase" {
		return "rebase_pull_request"
	}
	if p.WorkflowRunID != "" {
		return "retry_ci"
	}
	if p.ThreadID != "" {
		return "resolve_bot_thread"
	}
	return "repair_pull_request"
}
func (p Maintenance) Key() string {
	if p.ThreadID != "" {
		return "thread:" + p.ThreadID
	}
	if p.Promotion != "" {
		return fmt.Sprintf("promotion:%x", sha256.Sum256([]byte(p.Branch+"\x00"+p.HeadSHA+"\x00"+p.BaseSHA)))
	}
	if p.UpdateStrategy != "" {
		return fmt.Sprintf("branch-update:%x", sha256.Sum256([]byte(strings.Join([]string{p.Branch, p.ExpectedHead, p.BaseRef, p.BaseSHA, p.UpdateStrategy, p.UpdatePolicy}, "\x00"))))
	}
	if p.WorkflowRunID != "" {
		return fmt.Sprintf("ci-retry:%s:%s:%s", p.HeadSHA, p.WorkflowRunID, p.RunAttempt)
	}
	return fmt.Sprintf("maintenance:%x", sha256.Sum256([]byte(strings.Join([]string{p.Branch, p.ExpectedHead, p.HeadSHA, p.ThreadID}, "\x00"))))
}

var (
	maintenanceSHA      = regexp.MustCompile(`^[a-f0-9]{40}$`)
	maintenancePolicy   = regexp.MustCompile(`^[a-f0-9]{64}$`)
	maintenanceEvidence = regexp.MustCompile(`^([a-f0-9]{64})?$`)
	maintenanceRun      = regexp.MustCompile(`^[1-9][0-9]{0,17}$`)
)

// validateShape bounds the locally prepared controller action. These values
// never cross the worker contract; Rails stores only the resulting action identity.
func (p Maintenance) validateShape() error {
	switch {
	case p.Promotion != "" && p.Promotion != "review",
		p.UpdateStrategy != "" && p.UpdateStrategy != "merge" && p.UpdateStrategy != "rebase",
		p.BaseRef != "" && len(p.BaseRef) > 200,
		p.UpdatePolicy != "" && !maintenancePolicy.MatchString(p.UpdatePolicy),
		p.WorkflowRunID != "" && !maintenanceRun.MatchString(p.WorkflowRunID),
		p.RunAttempt != "" && p.RunAttempt != "1",
		!maintenanceSHA.MatchString(p.BaseSHA), !maintenanceSHA.MatchString(p.ExpectedHead), !maintenanceSHA.MatchString(p.HeadSHA),
		p.Body == "" || len(p.Body) > 300,
		p.Branch == "" || len(p.Branch) > 200,
		!maintenanceEvidence.MatchString(p.ShadowEvidenceSHA),
		len(p.ThreadID) > 100, len(p.BotLogin) > 100:
		return errors.New("maintenance action violates its bounded shape")
	}
	return nil
}

func (p Maintenance) Validate() error {
	if err := p.validateShape(); err != nil {
		return err
	}
	if p.UpdateStrategy != "" {
		if p.BaseRef == "" || p.UpdatePolicy == "" || p.ThreadID != "" || p.BotLogin != "" || p.WorkflowRunID != "" || p.HeadSHA == p.ExpectedHead {
			return errors.New("invalid branch update effect")
		}
	} else if p.BaseRef != "" || p.UpdatePolicy != "" {
		return errors.New("branch update fields require an update strategy")
	}
	for _, field := range []string{p.BaseRef, p.UpdatePolicy, p.UpdateStrategy, p.BaseSHA, p.Body, p.BotLogin, p.Branch, p.ExpectedHead, p.HeadSHA, p.ShadowEvidenceSHA, p.ThreadID} {
		if strings.ContainsRune(field, 0) {
			return errors.New("maintenance fields cannot contain NUL")
		}
	}
	if p.Promotion != "" {
		if p.Promotion != "review" || p.UpdateStrategy != "" || p.BaseRef != "" || p.UpdatePolicy != "" || p.WorkflowRunID != "" || p.RunAttempt != "" || p.ThreadID != "" || p.BotLogin != "" || p.HeadSHA != p.ExpectedHead {
			return errors.New("invalid draft promotion")
		}
		return nil
	}
	if p.WorkflowRunID != "" {
		if p.RunAttempt != "1" || p.HeadSHA != p.ExpectedHead || p.ThreadID != "" || p.BotLogin != "" {
			return errors.New("CI retry must target the first attempt at the current head")
		}
		return nil
	}
	if p.RunAttempt != "" {
		return errors.New("CI retry requires a workflow run")
	}
	if p.ThreadID == "" && (p.HeadSHA == p.ExpectedHead || p.BotLogin != "") || p.ThreadID != "" && (p.HeadSHA != p.ExpectedHead || p.BotLogin == "") {
		return errors.New("invalid maintenance effect shape")
	}
	return nil
}

type MaintenanceExecutor interface {
	RecheckMaintenance(context.Context, ResourceTarget, Maintenance, EffectAuthorization) error
	ApplyMaintenance(context.Context, ResourceTarget, Maintenance, string, EffectAuthorization) (string, error)
	InspectMaintenance(context.Context, ResourceTarget, Maintenance, string, EffectAuthorization) (string, bool, error)
}

type maintenanceAdapter struct {
	p        Maintenance
	executor MaintenanceExecutor
}

func (a maintenanceAdapter) Recheck(ctx context.Context, t ResourceTarget, auth EffectAuthorization) error {
	return a.executor.RecheckMaintenance(ctx, t, a.p, auth)
}
func (a maintenanceAdapter) Apply(ctx context.Context, t ResourceTarget, marker string, auth EffectAuthorization) (string, error) {
	return a.executor.ApplyMaintenance(ctx, t, a.p, marker, auth)
}
func (a maintenanceAdapter) Inspect(ctx context.Context, t ResourceTarget, marker string, auth EffectAuthorization) (string, bool, error) {
	return a.executor.InspectMaintenance(ctx, t, a.p, marker, auth)
}
