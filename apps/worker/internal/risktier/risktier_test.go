package risktier_test

import (
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/risktier"
)

const example = `
[[tier]]
name = "tier-0"
paths = ["app/models/billing/**", "db/migrate/**", ".github/**", "config/**", "!config/locales/**"]

[[tier]]
name = "tier-1"
paths = ["app/**", "lib/**"]

[[tier]]
name = "tier-2"
paths = ["docs/**", "config/locales/**", "spec/**", "*.md"]
max_changed_lines = 400
`

func TestClassify(t *testing.T) {
	for _, test := range []struct {
		name   string
		input  risktier.Input
		want   risktier.Result
		detail bool
	}{
		{
			name:  "a low-risk path takes its tier with the line limit",
			input: risktier.Input{Map: []byte(example), MapPresent: true, Paths: []string{"docs/guide.md"}, ChangedLines: 12},
			want:  risktier.Result{Tier: "tier-2", MaxChangedLines: 400, ChangedLines: 12},
		},
		{
			name:  "the most restrictive tier among all paths wins",
			input: risktier.Input{Map: []byte(example), MapPresent: true, Paths: []string{"docs/guide.md", "app/models/user.rb", "spec/user_spec.rb"}, ChangedLines: 30},
			want:  risktier.Result{Tier: "tier-1", ChangedLines: 30},
		},
		{
			name:  "one restrictive path makes the whole change restrictive",
			input: risktier.Input{Map: []byte(example), MapPresent: true, Paths: []string{"docs/guide.md", "db/migrate/20260101_add.rb"}, ChangedLines: 3},
			want:  risktier.Result{Tier: "tier-0", ChangedLines: 3},
		},
		{
			name:  "a path matching several tiers takes the most restrictive",
			input: risktier.Input{Map: []byte(example), MapPresent: true, Paths: []string{"app/models/billing/invoice.rb"}, ChangedLines: 1},
			want:  risktier.Result{Tier: "tier-0", ChangedLines: 1},
		},
		{
			name:  "a path matching no tier takes the first tier",
			input: risktier.Input{Map: []byte(example), MapPresent: true, Paths: []string{"vendor/thing.js"}, ChangedLines: 1},
			want:  risktier.Result{Tier: "tier-0", ChangedLines: 1},
		},
		{
			name:  "an exclusion releases the path from its own tier",
			input: risktier.Input{Map: []byte(example), MapPresent: true, Paths: []string{"config/locales/hr.yml"}, ChangedLines: 4},
			want:  risktier.Result{Tier: "tier-2", MaxChangedLines: 400, ChangedLines: 4},
		},
		{
			name:  "the exclusion leaves the rest of the directory in its tier",
			input: risktier.Input{Map: []byte(example), MapPresent: true, Paths: []string{"config/locales/hr.yml", "config/routes.rb"}, ChangedLines: 4},
			want:  risktier.Result{Tier: "tier-0", ChangedLines: 4},
		},
		{
			name: "an exclusion in a less restrictive tier releases nothing from a more restrictive one",
			input: risktier.Input{MapPresent: true, Paths: []string{"config/locales/hr.yml"}, Map: []byte(`
[[tier]]
name = "high"
paths = ["config/**"]

[[tier]]
name = "low"
paths = ["!config/locales/**", "config/locales/**"]
`)},
			want: risktier.Result{Tier: "high"},
		},
		{
			name: "an exclusion removes a path from its tier and from no other",
			input: risktier.Input{MapPresent: true, Paths: []string{"app/models/billing/invoice.rb"}, Map: []byte(`
[[tier]]
name = "high"
paths = ["app/models/billing/**"]

[[tier]]
name = "middle"
paths = ["app/**", "!app/models/billing/**"]

[[tier]]
name = "low"
paths = ["app/models/**"]
`)},
			want: risktier.Result{Tier: "high"},
		},
		{
			name: "an excluded path matching no other tier falls to the first tier",
			input: risktier.Input{MapPresent: true, Paths: []string{"config/locales/hr.yml"}, Map: []byte(`
[[tier]]
name = "high"
paths = ["db/**"]

[[tier]]
name = "middle"
paths = ["config/**", "!config/locales/**"]

[[tier]]
name = "low"
paths = ["docs/**"]
`)},
			want: risktier.Result{Tier: "high"},
		},
		{
			name:  "both paths of a rename count",
			input: risktier.Input{Map: []byte(example), MapPresent: true, Paths: []string{"docs/billing.md", "app/models/billing/notes.md"}, ChangedLines: 0},
			want:  risktier.Result{Tier: "tier-0"},
		},
		{
			name:  "a deleted restrictive path counts",
			input: risktier.Input{Map: []byte(example), MapPresent: true, Paths: []string{".github/workflows/ci.yml"}, ChangedLines: 40},
			want:  risktier.Result{Tier: "tier-0", ChangedLines: 40},
		},
		{
			name:  "a change over the tier's line limit is reported with the tier",
			input: risktier.Input{Map: []byte(example), MapPresent: true, Paths: []string{"docs/a.md", "spec/b_spec.rb"}, ChangedLines: 401},
			want:  risktier.Result{Tier: "tier-2", MaxChangedLines: 400, OverLimit: true, ChangedLines: 401},
		},
		{
			name:  "a change at the line limit is within it",
			input: risktier.Input{Map: []byte(example), MapPresent: true, Paths: []string{"docs/a.md"}, ChangedLines: 400},
			want:  risktier.Result{Tier: "tier-2", MaxChangedLines: 400, ChangedLines: 400},
		},
		{
			name:  "a pattern without a slash matches a name at any depth",
			input: risktier.Input{Map: []byte(example), MapPresent: true, Paths: []string{"README.md", "lib/tasks/NOTES.md"}, ChangedLines: 2},
			want:  risktier.Result{Tier: "tier-1", ChangedLines: 2},
		},
		{
			name:  "a change to the map itself changes Dirigent policy whatever its tier",
			input: risktier.Input{Map: []byte("[[tier]]\nname = \"only\"\npaths = [\"**\"]\n"), MapPresent: true, Paths: []string{".dirigent/risk-tiers.toml"}, ChangedLines: 2},
			want:  risktier.Result{Tier: "only", ChangesPolicy: true, ChangedLines: 2},
		},
		{
			name:  "any committed file under .dirigent changes Dirigent policy",
			input: risktier.Input{Map: []byte(example), MapPresent: true, Paths: []string{"docs/a.md", ".dirigent/config.toml"}, ChangedLines: 2},
			want:  risktier.Result{Tier: "tier-0", ChangesPolicy: true, ChangedLines: 2},
		},
		{
			name:  "a similarly named directory is not Dirigent policy",
			input: risktier.Input{Map: []byte(example), MapPresent: true, Paths: []string{"docs/.dirigent/a.md"}, ChangedLines: 2},
			want:  risktier.Result{Tier: "tier-2", MaxChangedLines: 400, ChangedLines: 2},
		},
		{
			name:  "a missing map yields no tier",
			input: risktier.Input{Paths: []string{"docs/a.md", ".dirigent/config.toml"}, ChangedLines: 5},
			want:  risktier.Result{Reason: risktier.MapMissing, ChangedLines: 5, ChangesPolicy: true},
		},
		{
			name:   "an unparsable map yields no tier",
			input:  risktier.Input{Map: []byte("[[tier]\nname = "), MapPresent: true, Paths: []string{"docs/a.md"}, ChangedLines: 5},
			want:   risktier.Result{Reason: risktier.MapInvalid, ChangedLines: 5},
			detail: true,
		},
		{
			name:   "a misspelled key is not ignored",
			input:  risktier.Input{Map: []byte("[[tier]]\nname = \"a\"\npaths = [\"docs/**\"]\nmax_changed_line = 10\n"), MapPresent: true, Paths: []string{"docs/a.md"}},
			want:   risktier.Result{Reason: risktier.MapInvalid},
			detail: true,
		},
		{
			name:  "an empty map yields no tier",
			input: risktier.Input{Map: []byte("# no tiers yet\n"), MapPresent: true, Paths: []string{"docs/a.md"}, ChangedLines: 1},
			want:  risktier.Result{Reason: risktier.MapEmpty, ChangedLines: 1},
		},
		{
			name:   "duplicate tier names yield no tier",
			input:  risktier.Input{Map: []byte("[[tier]]\nname = \"a\"\npaths = [\"app/**\"]\n[[tier]]\nname = \"b\"\npaths = []\n[[tier]]\nname = \"a\"\npaths = [\"docs/**\"]\n"), MapPresent: true, Paths: []string{"docs/a.md"}},
			want:   risktier.Result{Reason: risktier.DuplicateTierName},
			detail: true,
		},
		{
			name:   "a tier without a name yields no tier",
			input:  risktier.Input{Map: []byte("[[tier]]\npaths = [\"docs/**\"]\n"), MapPresent: true, Paths: []string{"docs/a.md"}},
			want:   risktier.Result{Reason: risktier.MapInvalid},
			detail: true,
		},
		{
			name:   "an invalid pattern yields no tier",
			input:  risktier.Input{Map: []byte("[[tier]]\nname = \"a\"\npaths = [\"docs/[a\"]\n"), MapPresent: true, Paths: []string{"docs/a.md"}},
			want:   risktier.Result{Reason: risktier.MapInvalid},
			detail: true,
		},
		{
			name:   "a non-positive line limit yields no tier",
			input:  risktier.Input{Map: []byte("[[tier]]\nname = \"a\"\npaths = [\"docs/**\"]\nmax_changed_lines = 0\n"), MapPresent: true, Paths: []string{"docs/a.md"}},
			want:   risktier.Result{Reason: risktier.MapInvalid},
			detail: true,
		},
		{
			name:  "a change without paths takes the first tier",
			input: risktier.Input{Map: []byte(example), MapPresent: true},
			want:  risktier.Result{Tier: "tier-0"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := risktier.Classify(test.input)
			if test.detail != (got.Detail != "") {
				t.Fatalf("detail = %q, want detail %v", got.Detail, test.detail)
			}
			got.Detail = ""
			if got != test.want {
				t.Fatalf("Classify() = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestPatterns(t *testing.T) {
	for _, test := range []struct {
		pattern string
		path    string
		want    bool
	}{
		{"docs/**", "docs/a.md", true},
		{"docs/**", "docs/deep/a.md", true},
		{"docs/**", "app/docs/a.md", false},
		{"docs", "app/docs/a.md", true},
		{"/docs", "app/docs/a.md", false},
		{"/docs", "docs/a.md", true},
		{"docs/", "docs/a.md", true},
		{"docs/", "docs", false},
		{"*.md", "a/b/c.md", true},
		{"*.md", "a/b/c.mdx", false},
		{"app/*.rb", "app/a.rb", true},
		{"app/*.rb", "app/models/a.rb", false},
		{"app/**/*.rb", "app/a.rb", true},
		{"app/**/*.rb", "app/models/deep/a.rb", true},
		{"**/locales/**", "config/locales/hr.yml", true},
		{"spec/*_spec.rb", "spec/user_spec.rb", true},
		{"file?.txt", "file1.txt", true},
		{"file?.txt", "file/.txt", false},
		{"file[0-9].txt", "file7.txt", true},
		{"file[!0-9].txt", "file7.txt", false},
		{"file[!0-9].txt", "filex.txt", true},
		{`\!important.md`, "!important.md", true},
		{"**", "anything/at/all", true},
	} {
		content := "[[tier]]\nname = \"matched\"\npaths = [" + quote(test.pattern) + "]\n[[tier]]\nname = \"other\"\npaths = [\"**\"]\n"
		got := risktier.Classify(risktier.Input{Map: []byte(content), MapPresent: true, Paths: []string{test.path}})
		if got.Reason != "" {
			t.Fatalf("pattern %q: %s %s", test.pattern, got.Reason, got.Detail)
		}
		if (got.Tier == "matched") != test.want {
			t.Errorf("pattern %q path %q matched = %v, want %v", test.pattern, test.path, got.Tier == "matched", test.want)
		}
	}
}

// quote writes a TOML literal string, which keeps backslashes as written.
func quote(text string) string { return "'" + text + "'" }
