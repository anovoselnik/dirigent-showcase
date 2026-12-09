package controlroot_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
)

func TestReviewSettingsDefaultToCareProvidersAndBundledWorkflow(t *testing.T) {
	root := localFixture(t)
	putLocal(t, root, "[care]\nproviders = [{name = 'codex', model = 'care-model'}]\n")
	p, err := controlroot.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Care.ReviewProviderOrder(), p.Care.ProviderOrder()) || p.Care.ReviewSkillBinding() != "builtin:review-pr" {
		t.Fatalf("review settings must default to care's order and the bundled workflow: %v %s", p.Care.ReviewProviderOrder(), p.Care.ReviewSkillBinding())
	}
	if p.Source("care.review_providers") != controlroot.SourceDefault || p.Source("care.review_skill") != controlroot.SourceDefault {
		t.Fatal("unset review settings must report their default source")
	}
	if !reflect.DeepEqual((controlroot.CarePolicy{}).ReviewProviderOrder(), controlroot.DefaultProviders()) {
		t.Fatal("review without any provider order must use the default order")
	}
}

func TestReviewSettingsReplaceOnlyReview(t *testing.T) {
	root := localFixture(t)
	putLocal(t, root, "[care]\nproviders = [{name = 'claude', model = 'care-model'}]\nreview_providers = [{name = 'codex', model = 'review-model'}, {name = 'claude'}]\nreview_skill = 'repo:review-pr'\n")
	p, err := controlroot.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Care.ReviewProviderOrder(), []controlroot.ProviderPolicy{{Name: "codex", Model: "review-model"}, {Name: "claude"}}) || p.Care.ReviewSkillBinding() != "repo:review-pr" {
		t.Fatalf("review settings not applied: %+v", p.Care)
	}
	if !reflect.DeepEqual(p.Care.ProviderOrder(), []controlroot.ProviderPolicy{{Name: "claude", Model: "care-model"}}) {
		t.Fatalf("review settings changed care's order: %v", p.Care.ProviderOrder())
	}
	if p.Source("care.review_providers") != controlroot.SourceLocal || p.Source("care.review_skill") != controlroot.SourceLocal {
		t.Fatal("local review settings must report their source")
	}
}

func TestReviewSettingsAreValidatedLikeCare(t *testing.T) {
	for _, c := range []struct{ key, data string }{
		{"care.review_providers", "[care]\nreview_providers = []\n"},
		{"care.review_providers", "[care]\nreview_providers = [{name = 'codex'}, {name = 'codex'}]\n"},
		{"care.review_providers", "[care]\nreview_providers = [{name = 'secret-value'}]\n"},
		{"care.review_providers", "[care]\nreview_providers = [{name = 'codex'}, {name = 'claude'}, {name = 'codex', model = 'secret-value'}]\n"},
		{"care.review_providers", "[care]\nreview_providers = [{name = 'claude', model = '" + strings.Repeat("m", 129) + "'}]\n"},
		{"care.review_skill", "[care]\nreview_skill = ''\n"},
		{"care.review_skill", "[care]\nreview_skill = 'repo:babysit-pr'\n"},
		{"care.review_skill", "[care]\nreview_skill = 'secret-value'\n"},
	} {
		t.Run(c.data, func(t *testing.T) {
			root := localFixture(t)
			putLocal(t, root, c.data)
			_, err := controlroot.Load(root)
			if err == nil || strings.Contains(err.Error(), "secret-value") || !strings.Contains(err.Error(), c.key) || !strings.Contains(err.Error(), ".dirigent/config.local.toml") {
				t.Fatalf("not safely rejected: %v", err)
			}
		})
	}
	policy := controlroot.Default("https://rails.example", 1, "acme/repo")
	policy.Care.ReviewProviders = []controlroot.ProviderPolicy{{Name: "codex"}, {Name: "codex"}}
	if err := policy.Validate(); err == nil || !strings.Contains(err.Error(), "care.review_providers") {
		t.Fatalf("invalid review provider order accepted: %v", err)
	}
}

func TestReviewSettingsBelongInLocalConfiguration(t *testing.T) {
	for _, key := range []string{"review_providers = [{name = 'codex'}]", "review_skill = 'user:review-pr'"} {
		root := localFixture(t)
		writeShared(t, root, "[care]\n"+key+"\n")
		if _, err := controlroot.Load(root); err == nil || !strings.Contains(err.Error(), "config.local.toml") {
			t.Fatalf("shared review setting not pointed to local configuration: %v", err)
		}
	}
}

func writeShared(t *testing.T, root, extra string) {
	t.Helper()
	base := "schema_version = 3\napi_origin = 'https://rails.example'\nproject_id = 37\nrepository = 'acme/widget'\n"
	if err := os.WriteFile(filepath.Join(root, ".dirigent/config.toml"), []byte(base+extra), 0644); err != nil {
		t.Fatal(err)
	}
}
