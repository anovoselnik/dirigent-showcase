package main

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/buildinfo"
)

func TestReleaseCompatibilityRequiresCurrentProtocolWithoutClaiming(t *testing.T) {
	t.Setenv("DIRIGENT_GITHUB_TOKEN", "")
	previous := newMachineLoginStore
	newMachineLoginStore = func() (machineLoginStore, error) { return fixedMachineLogin("release-test-credential"), nil }
	t.Cleanup(func() { newMachineLoginStore = previous })
	for _, protocol := range []string{"2026-12-04.1", "2026-11-12", "v1"} {
		t.Run(protocol, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.URL.Path != "/worker/v1/sessions" {
					t.Error("smoke performed work", r.URL.Path)
				}
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				if payload["execution"] != nil || payload["protocol_version"] != "2026-12-04.1" {
					t.Errorf("smoke registered execution or sent a stale protocol: %#v", payload)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				json.NewEncoder(w).Encode(map[string]any{"session_id": "11111111-1111-4111-8111-111111111111", "project_id": 59, "protocol_version": protocol, "development_mode": "observation_only", "branch_update": map[string]any{"strategy": "manual", "conflicts": "manual", "max_attempts": 0, "timeout_seconds": 0, "owned_pull_requests": []int64{}}, "publication": map[string]string{"readiness": "ready"}})
			}))
			defer server.Close()
			var output bytes.Buffer
			err := run(context.Background(), []string{"compatibility", "--api-origin", server.URL, "--project-id", "59"}, strings.NewReader(""), &output)
			current := protocol == "2026-12-04.1"
			if (err == nil) != current || requests != 1 {
				t.Fatalf("err=%v requests=%d", err, requests)
			}
			if !current && !strings.Contains(err.Error(), "update Dirigent and the Rails coordinator to the same protocol revision 2026-12-04.1") {
				t.Fatalf("incompatible protocol lacked an update action: %v", err)
			}
			if strings.Contains(output.String(), "release-test-credential") {
				t.Fatal("credential leaked")
			}
		})
	}
}

// Enabled by scripts/test-worker-rails-seam.sh. Run the real staged executable,
// with a real Rails machine login, rather than a fake compatibility hook.
func TestReleaseBinaryNegotiatesRealRails(t *testing.T) {
	if os.Getenv("WORKER_V1_RELEASE_TEST") == "" {
		t.Skip("requires real Rails fixture")
	}
	binary := filepath.Join(testenv.TempDir(t), "dirigent")
	build := exec.Command("go", "build", "-o", binary, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	storeChildMachineLogin(t, os.Getenv("WORKER_V1_BASE_URL"), os.Getenv("WORKER_V1_MACHINE_LOGIN"))
	command := exec.Command(binary, "compatibility", "--api-origin", os.Getenv("WORKER_V1_BASE_URL"), "--project-id", os.Getenv("WORKER_V1_PROJECT_ID"))
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("staged compatibility: %v %s", err, out)
	}
	var result map[string]any
	if json.Unmarshal(out, &result) != nil || result["protocol"] != "2026-12-04.1" {
		t.Fatalf("bad result: %s", out)
	}
	// A worker from the superseded capability protocol is refused with an
	// update action before any session exists.
	body := strings.NewReader(`{"project_id":` + os.Getenv("WORKER_V1_PROJECT_ID") + `,"protocol_version":"v1","client_name":"old-worker","client_version":"0.1.0","required_capabilities":["health.report","project.development"],"optional_capabilities":[]}`)
	request, err := http.NewRequest(http.MethodPost, os.Getenv("WORKER_V1_BASE_URL")+"/worker/v1/sessions", body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+os.Getenv("WORKER_V1_MACHINE_LOGIN"))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var envelope struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil || response.StatusCode != http.StatusBadRequest || envelope.Error.Code != "invalid_request" || !strings.Contains(envelope.Error.Message, "update Dirigent and the Rails coordinator") {
		t.Fatalf("old protocol was not refused with an update action: %d %+v %v", response.StatusCode, envelope, err)
	}
}

func TestReleaseChannelFollowsInstalledVersion(t *testing.T) {
	original := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = original })
	for version, channel := range map[string]string{"development": "stable", "v1.0.0": "stable", "v1.1.0-preview.2": "preview"} {
		buildinfo.Version = version
		if got := releaseChannel(); got != channel {
			t.Fatalf("%s selects %s, want %s", version, got, channel)
		}
	}
}
