package controlroot

import "fmt"

type SkillFailureKind string

const (
	SkillMissing              SkillFailureKind = "missing"
	SkillDisabled             SkillFailureKind = "disabled"
	SkillDuplicated           SkillFailureKind = "duplicated"
	SkillChanged              SkillFailureKind = "changed"
	SkillDependencyIncomplete SkillFailureKind = "dependency_incomplete"
	SkillMalformed            SkillFailureKind = "malformed"
	SkillRepositoryShadowed   SkillFailureKind = "repository_shadowed"
)

type SkillFailure struct {
	Kind    SkillFailureKind
	Binding string
	Detail  string
}

func (e *SkillFailure) Error() string {
	return fmt.Sprintf("skill %s (%s): %s", e.Binding, e.Kind, e.Detail)
}
func skillError(kind SkillFailureKind, binding, detail string) error {
	return &SkillFailure{kind, binding, detail}
}
