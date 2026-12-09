package workerapi

import (
	"context"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
)

type PublicationRecoveryExecutor interface {
	RecoverPublication(context.Context, ResourceTarget, workerv1.IssuePublication, EffectAuthorization) (int64, error)
}
