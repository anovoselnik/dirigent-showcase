package prcare_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

// A Git host that cannot be reached while preparing a branch update is an
// outage like GitHub's: no attempt is spent, no human is asked, and the next
// pass runs the update.
func TestUnreachableGitHostDuringBranchUpdateFetchDefers(t *testing.T) {
	f := newAttemptFixture(t, "grep -q 'feature and target' file", 2, 60)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	origin := f.controller.Origin
	f.controller.Origin = "https://" + closed.Addr().String() + "/repo.git"
	closed.Close()
	outcome, err := f.controller.Run(context.Background(), f.claim, f.snapshot)
	var failed *workspace.FetchFailed
	if !errors.As(err, &failed) || failed.Cause != workspace.FetchNetwork || !strings.Contains(err.Error(), "the Git host could not be reached") {
		t.Fatalf("unreachable host did not surface as a network fetch failure: %v", err)
	}
	if outcome.Handoff != nil || outcome.EffectApplied || f.writes != 0 || f.host.calls != 0 || f.claim.budgets[f.key] != 0 {
		t.Fatalf("unreachable host asked for a human or spent an attempt: %+v used=%d", outcome, f.claim.budgets[f.key])
	}
	if _, started := f.claim.deadlines[f.key]; started {
		t.Fatal("unreachable host started an attempt deadline")
	}
	f.controller.Origin = origin
	outcome = f.run(t)
	if !outcome.EffectApplied || outcome.Handoff != nil || f.writes != 1 || f.claim.budgets[f.key] != 1 {
		t.Fatalf("next pass did not run the update: %+v writes=%d used=%d", outcome, f.writes, f.claim.budgets[f.key])
	}
}

// Every other fetch cause still blocks and names its cause.
func TestRefusedBranchUpdateFetchStillBlocks(t *testing.T) {
	refusing := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="private"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer refusing.Close()
	for _, scenario := range []struct {
		name, origin, reason string
		ssh                  bool
	}{
		{name: "authentication", origin: refusing.URL + "/repo.git", reason: "authentication failed"},
		{name: "host key", origin: "ssh://git@git.example.test/repo.git", reason: "ssh does not trust the Git host's key", ssh: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newAttemptFixture(t, "grep -q 'feature and target' file", 2, 60)
			// The fetch runs in the developer's checkout, whose own Git
			// configuration applies as in a terminal there.
			control := f.controller.Root
			f.git(control, "config", "http.sslVerify", "false")
			if scenario.ssh {
				script := filepath.Join(t.TempDir(), "ssh")
				os.WriteFile(script, []byte("#!/bin/sh\necho 'Host key verification failed.' >&2\nexit 255\n"), 0700)
				f.git(control, "config", "core.sshCommand", script)
			}
			f.controller.Origin = scenario.origin
			outcome, err := f.controller.Run(context.Background(), f.claim, f.snapshot)
			if err != nil {
				t.Fatal(err)
			}
			if outcome.Handoff == nil || !strings.Contains(outcome.Handoff.UnresolvedAction+outcome.Summary, scenario.reason) || f.writes != 0 || f.host.calls != 0 {
				t.Fatalf("%s fetch failure did not block naming its cause: %+v %+v", scenario.name, outcome, outcome.Handoff)
			}
		})
	}
}

// An unreachable Git host during the final ls-remote or push defers without a
// handoff or a spent attempt; the next pass starts from the PR's current head.
func TestUnreachableGitHostDuringBranchUpdatePushDefers(t *testing.T) {
	f := newAttemptFixture(t, "grep -q 'feature and target' file", 2, 60)
	f.pushErr = &githubapi.RemoteFailed{Operation: "push", Cause: workspace.FetchNetwork, Detail: "fatal: unable to access: Could not resolve host: github.com", Err: errors.New("exit status 128")}
	outcome, err := f.controller.Run(context.Background(), f.claim, f.snapshot)
	var failed *githubapi.RemoteFailed
	if !errors.As(err, &failed) || !strings.Contains(err.Error(), "the Git host could not be reached") {
		t.Fatalf("unreachable push did not surface as a network failure: %v", err)
	}
	if outcome.Handoff != nil || outcome.EffectApplied || f.claim.budgets[f.key] != 0 || f.host.calls != 1 {
		t.Fatalf("unreachable push asked for a human or spent an attempt: %+v used=%d calls=%d", outcome, f.claim.budgets[f.key], f.host.calls)
	}
	if f.git(f.origin, "rev-parse", "dirigent/issue-61") != f.head {
		t.Fatal("failed push changed the branch")
	}
	f.pushErr = nil
	outcome = f.run(t)
	if !outcome.EffectApplied || outcome.Handoff != nil || f.writes != 1 || f.claim.budgets[f.key] != 1 {
		t.Fatalf("next pass did not run the update: %+v writes=%d used=%d", outcome, f.writes, f.claim.budgets[f.key])
	}
}
