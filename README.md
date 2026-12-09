# Dirigent

Dirigent takes a GitHub issue from a maintainer’s ready queue, runs a coding agent in a local Git worktree, verifies the change, and opens a pull request. It follows that PR through CI failures, review feedback, and updates to the target branch. A Rails coordinator records who owns each attempt, so another worker can pick up published work after an interruption.

## A pull request from Dirigent’s own development

**Issue 421.** A check failed and the worker asked a maintainer how to proceed. Before the maintainer answered, the worker ran 85 agent turns in just over three hours. Each turn saw the same commit, the same failed check, and the same unanswered question.

**Pull request 423.** Dirigent opened a fix that records the head commit, base, check results, feedback, and outstanding questions after a turn takes no action on a failed check. On the next pass, identical facts let the worker keep waiting without invoking the agent. A reply, a push, or a changed check wakes it. Rails counts the intervening checks as passive so they do not consume the attempt budget. [Worker implementation](apps/worker/internal/prcare/care_wait.go) · [Coordinator accounting](apps/rails/app/services/worker_tasks.rb)

**Verification.** The PR recorded a passing `bin/verify` run. The Go, Rails, and secret-scanning CI checks passed, and the PR merged. The regression test exercises the costly part directly. It counts calls to a test agent across repeated checks, then changes one fact and checks that work resumes. [Regression tests](apps/worker/internal/prcare/care_wait_test.go)

### Run the example locally

From the repository root, with Git and Go 1.27.1 available, run the two regression tests. They use local Git repositories and a test agent, so you can follow the behavior without a GitHub account or model-provider credentials.

```sh
cd apps/worker
go test -count=1 -v ./internal/prcare -run '^(TestCareTurnWaitingOnUnansweredGuidanceStartsNoSecondTurnOnAnUnchangedHead|TestParkedGuidanceWaitWakesOnAnswerPushOrCheckChange)$'
```

## How the pieces fit together

- **Go worker.** The worker reads GitHub state, creates a worktree, invokes the developer’s configured agent, runs the project verification command, and publishes the change. Live agent runs use the developer’s local environment and credentials. Maintainers control which issues enter the ready queue. [Worker source](apps/worker/cmd/dirigent)
- **Rails coordinator.** Rails stores project policy, machine logins, and task attempts in PostgreSQL. It serves the browser interface and the API used by workers. [Local Rails setup](apps/rails/README.md) · [Worker API contract](contracts/worker/v1/openapi.yaml)
- **Recovery after publication.** Suppose GitHub creates the PR and the worker stops before recording its number. On restart, the worker looks up the branch’s PRs and checks the repository, branch, and publication marker. A match recovers the existing PR number. An ambiguous match stops the retry and preserves the branch for inspection. [Recovery implementation](apps/worker/internal/githubapi/publication_recovery.go)
