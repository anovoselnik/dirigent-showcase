package controlroot_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
)

func localFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	p := controlroot.Default("https://rails.example", 37, "acme/widget")
	if _, err := controlroot.Write(root, p); err != nil {
		t.Fatal(err)
	}
	return root
}
func putLocal(t *testing.T, root, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, ".dirigent/config.local.toml"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestLocalExecutionTwoMachinesAndPresence(t *testing.T) {
	var shared []byte
	for _, machine := range []string{"machine-a", "machine-b"} {
		t.Run(machine, func(t *testing.T) {
			root := localFixture(t)
			before, _ := os.ReadFile(filepath.Join(root, ".dirigent/config.toml"))
			if shared != nil && string(shared) != string(before) {
				t.Fatal("shared policy differs")
			}
			shared = before
			putLocal(t, root, "[implementation]\nproviders = [{name = 'claude', model = 'machine-model'}, {name = 'codex'}]\ntimeout_seconds = 700\n[care]\nproviders = [{name = 'codex', model = 'care-model'}]\nskill = 'builtin:babysit-pr'\ntimeout_seconds = 500\n")
			p, err := controlroot.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(p.Implementation.Providers, []controlroot.ProviderPolicy{{Name: "claude", Model: "machine-model"}, {Name: "codex"}}) || p.Implementation.TimeoutSeconds != 700 || len(p.Care.Providers) != 1 || p.Care.Skill != "builtin:babysit-pr" || p.Care.TimeoutSeconds != 500 {
				t.Fatalf("machine execution settings not applied: %+v %+v", p.Implementation, p.Care)
			}
			putLocal(t, root, "[implementation]\ntimeout_seconds = 800\n")
			after, _ := os.ReadFile(filepath.Join(root, ".dirigent/config.toml"))
			if string(before) != string(after) {
				t.Fatal("local settings rewrote shared policy")
			}
			if p.CheckUnchanged(root) == nil {
				t.Fatal("local change failed to require restart")
			}
		})
	}
}
func TestLocalExecutionRejectsForbiddenMalformedAndSymlink(t *testing.T) {
	for _, data := range []string{"project_id = 9", "api_origin = 'secret-value'", "[implementation]\nenabled = true", "[implementation]\nautomatic = false", "[care]\nmode = 'maintenance'", "[care]\nallowed_pull_requests = [12]", "[care.branch_update]\nstrategy = 'rebase'", "[care.maintenance]\nauthors = ['someone']", "[execution]\ntoken = 'secret-value'", "[unknown]\npath = 'secret-value'", "[execution]\ncodex_executable = ['secret-value']", "[broken secret-value"} {
		t.Run(data, func(t *testing.T) {
			root := localFixture(t)
			putLocal(t, root, data)
			_, err := controlroot.Load(root)
			if err == nil || strings.Contains(err.Error(), "secret-value") || !strings.Contains(err.Error(), "config.local.toml") {
				t.Fatalf("not safely rejected: %v", err)
			}
		})
	}
	root := localFixture(t)
	os.Symlink(filepath.Join(t.TempDir(), "outside"), filepath.Join(root, ".dirigent/config.local.toml"))
	if _, err := controlroot.Load(root); err == nil {
		t.Fatal("symlink accepted")
	}
}
func TestLocalMissingHasNoMachineExecution(t *testing.T) {
	root := localFixture(t)
	p, err := controlroot.Load(root)
	if err != nil || p.LocalExecution || len(p.Implementation.Providers) != 0 {
		t.Fatalf("%+v %v", p, err)
	}
	if err := p.CheckUnchanged(root); err != nil {
		t.Fatal(err)
	}
}

func TestLocalRejectsExplicitEmptyInsteadOfDefaulting(t *testing.T) {
	for _, explicit := range []struct{ key, data string }{
		{"implementation.timeout_seconds", "[implementation]\ntimeout_seconds = 0\n"},
		{"implementation.providers", "[implementation]\nproviders = []\n"},
		{"care.timeout_seconds", "[care]\ntimeout_seconds = 0\n"},
		{"care.providers", "[care]\nproviders = []\n"},
		{"care.skill", "[care]\nskill = ''\n"},
	} {
		t.Run(explicit.key, func(t *testing.T) {
			root := localFixture(t)
			putLocal(t, root, explicit.data)
			_, err := controlroot.Load(root)
			if err == nil || !strings.Contains(err.Error(), explicit.key) || !strings.Contains(err.Error(), ".dirigent/config.local.toml") {
				t.Fatalf("explicit empty value not rejected: %v", err)
			}
		})
	}
	root := localFixture(t)
	putLocal(t, root, "# machine settings\n")
	p, err := controlroot.Load(root)
	if err != nil || p.Implementation.TimeoutSeconds != 0 || len(p.Implementation.Providers) != 0 || p.Care.Skill != "" {
		t.Fatalf("omitted keys must stay unset for defaults: %+v %v", p, err)
	}
}

func TestPolicyErrorsNameKeyAndFileWithoutValues(t *testing.T) {
	local := []struct{ key, data string }{
		{"project_id", "project_id = 9"},
		{"api_origin", "api_origin = 'secret-value'"},
		{"implementation.enabled", "[implementation]\nenabled = true"},
		{"care.allowed_pull_requests", "[care]\nallowed_pull_requests = [12]"},
		{"care.maintenance.authors", "[care.maintenance]\nauthors = ['secret-value']"},
		{"execution.token", "[execution]\ntoken = 'secret-value'"},
		{"unknown.path", "[unknown]\npath = 'secret-value'"},
		{"execution.codex_executable", "[execution]\ncodex_executable = ['secret-value']"},
		{"implementation.timeout_seconds", "[implementation]\ntimeout_seconds = 'secret-value'"},
		{"implementation.providers.token", "[implementation]\nproviders = [{name = 'codex', token = 'secret-value'}]"},
		{"line 1", "[broken secret-value"},
		{"codex_executable", "[execution]\ncodex_executable = '/secret-value'\ncodex_executable = '/secret-value'"},
		{"implementation.providers", "[implementation]\nproviders = [{name = 'codex'}, {name = 'claude'}, {name = 'codex', model = 'secret-value'}]"},
		{"implementation.timeout_seconds", "[implementation]\ntimeout_seconds = 5000"},
		{"care.skill", "[care]\nskill = 'secret-value'"},
	}
	for _, c := range local {
		t.Run("local "+c.data, func(t *testing.T) {
			root := localFixture(t)
			putLocal(t, root, c.data)
			_, err := controlroot.Load(root)
			if err == nil || strings.Contains(err.Error(), "secret-value") || !strings.Contains(err.Error(), ".dirigent/config.local.toml") || !strings.Contains(err.Error(), c.key) {
				t.Fatalf("not safely rejected: %v", err)
			}
		})
	}
	shared := []struct{ key, data, hint string }{
		{"implementation.timeout_seconds", "[implementation]\ntimeout_seconds = 'secret-value'", "config.local.toml"},
		{"implementation.verification", "[implementation]\nverification = [['secret-value']]", "credential"},
		{"care.skill", "[care]\nskill = 'secret-value'", "config.local.toml"},
		{"implementation.automatic", "[implementation]\nautomatic = true", "Rails project"},
		{"token", "token = 'secret-value'", "credential"},
		{"project_id", "project_id = 'secret-value'", "unsupported value type"},
	}
	for _, c := range shared {
		t.Run("shared "+c.data, func(t *testing.T) {
			root := localFixture(t)
			base := "schema_version = 3\napi_origin = 'https://rails.example'\nrepository = 'acme/widget'\n"
			if c.key != "project_id" {
				base += "project_id = 37\n"
			}
			os.WriteFile(filepath.Join(root, ".dirigent/config.toml"), []byte(base+c.data+"\n"), 0644)
			_, err := controlroot.Load(root)
			if err == nil || strings.Contains(err.Error(), "secret-value") || !strings.Contains(err.Error(), ".dirigent/config.toml") || !strings.Contains(err.Error(), c.key) || !strings.Contains(err.Error(), c.hint) {
				t.Fatalf("not safely rejected: %v", err)
			}
		})
	}
}
