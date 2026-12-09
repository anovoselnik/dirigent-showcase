package controlroot

import (
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestConcurrentPolicyCreationPublishesOneCompletePolicy(t *testing.T) {
	root := testenv.TempDir(t)
	dir := filepath.Join(root, ".dirigent")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	values := []string{"schema_version = 1\n# first complete policy\n", "schema_version = 1\n# second complete policy\n"}
	var wait sync.WaitGroup
	results := make(chan bool, len(values))
	errors := make(chan error, len(values))
	for _, value := range values {
		wait.Go(func() { created, err := createPolicy(dir, []byte(value)); results <- created; errors <- err })
	}
	wait.Wait()
	close(results)
	close(errors)
	created := 0
	for result := range results {
		if result {
			created++
		}
	}
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	if created != 1 {
		t.Fatalf("created %d policies", created)
	}
	data, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != values[0] && string(data) != values[1] {
		t.Fatalf("partial or mixed configuration: %q", data)
	}
	if created, err := createPolicy(dir, []byte("replacement")); err != nil || created {
		t.Fatalf("replaced operator policy: %v %v", created, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatal("staging files retained")
	}
}

func TestStartupFingerprintMatchesAppliedOverrideDuringReplacement(t *testing.T) {
	root := testenv.TempDir(t)
	if _, err := Write(root, Default("https://rails.example", 37, "acme/widget")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".dirigent/config.local.toml")
	values := []string{"[care]\ntimeout_seconds = 60\n", "[care]\ntimeout_seconds = 120\n"}
	expected := map[string]int{}
	for _, value := range values {
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		p, err := Load(root)
		if err != nil {
			t.Fatal(err)
		}
		expected[p.ConfigurationFingerprint] = p.Care.TimeoutSeconds
	}
	done := make(chan struct{})
	var writer sync.WaitGroup
	writer.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			default:
			}
			if err := os.WriteFile(path+".next", []byte(values[i%2]), 0600); err != nil {
				t.Error(err)
				return
			}
			if err := os.Rename(path+".next", path); err != nil {
				t.Error(err)
				return
			}
		}
	})
	defer func() { close(done); writer.Wait() }()
	for range 200 {
		p, err := Load(root)
		if err != nil {
			t.Fatal(err)
		}
		if want, ok := expected[p.ConfigurationFingerprint]; !ok || want != p.Care.TimeoutSeconds {
			t.Fatal("startup settings do not match the fingerprint used to detect restart requirements")
		}
	}
}
