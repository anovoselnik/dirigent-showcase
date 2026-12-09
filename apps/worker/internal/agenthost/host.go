package agenthost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"github.com/getkin/kin-openapi/openapi3"
)

// EffectsRule is the controller's ownership of effects, stated in every
// prompt. Nothing enforces it in the workspace; the controller's publication
// checks catch an agent that ignores it.
const EffectsRule = "The controller is the only part that commits, pushes, creates pull requests or writes to GitHub: do not run git commit, git push, gh or any other command that changes the repository's history, remote branches or GitHub, and do not change Dirigent's configuration."

// VerifyInstruction tells the agent which command checks a change. before
// names what the checks must precede, such as proposing publication.
func VerifyInstruction(verify, before string) string {
	if verify == "" {
		return "The repository configures no verify command; run the checks its own instructions describe that are relevant to your change before " + before + ". CI checks gate the published change."
	}
	return "Run the repository's verify command in this workspace and make it pass before " + before + ": `" + verify + "`. The controller runs it again before publication."
}

type Request struct {
	SkipGitRepositoryCheck bool
	EffectsStarted         bool
	CheckBaseline          func(context.Context) error
	Activity               func(string)
	ProviderStarted        func(string)
	// Resolved receives the provider installation a turn is about to run.
	Resolved func(Installation)
	// Provider continues work from a previous result with that provider only;
	// another provider never takes over a workspace it did not produce.
	Provider string
	// Task is the execution workspace the turn runs in, with the developer's
	// environment and Dirigent's task variables.
	Task         devenv.Task
	Prompt, Mode string
	Output       io.Writer
}
type Result struct {
	Care               *CareResult               `json:"-"`
	Review             *ReviewResult             `json:"-"`
	Provider           string                    `json:"-"`
	SchemaVersion      int                       `json:"schema_version"`
	Summary            string                    `json:"summary"`
	Description        ImplementationDescription `json:"description"`
	Findings           []string                  `json:"findings"`
	Blockers           []string                  `json:"blockers"`
	ProposePublication bool                      `json:"propose_publication"`
}

type ImplementationDescription struct {
	Title         string   `json:"title"`
	Why           string   `json:"why"`
	Changes       []string `json:"changes"`
	ReviewerNotes []string `json:"reviewer_notes"`
}
type Host interface {
	Run(context.Context, Request) (Result, error)
}

// Codex runs the codex CLI that the developer's environment resolves when each
// turn starts. Executable overrides the command looked up on PATH.
type Codex struct {
	CheckConfiguration func() error
	Executable, Model  string
	Timeout            time.Duration
}

const implementationSchema = `{"type":"object","additionalProperties":false,"required":["schema_version","summary","description","findings","blockers","propose_publication"],"properties":{"schema_version":{"type":"integer","enum":[2]},"summary":{"type":"string","minLength":1,"maxLength":1000},"description":{"type":"object","additionalProperties":false,"required":["title","why","changes","reviewer_notes"],"properties":{"title":{"type":"string","minLength":1,"maxLength":200},"why":{"type":"string","minLength":1,"maxLength":1000},"changes":{"type":"array","maxItems":5,"items":{"type":"string","minLength":1,"maxLength":500}},"reviewer_notes":{"type":"array","maxItems":3,"items":{"type":"string","minLength":1,"maxLength":500}}}},"findings":{"type":"array","maxItems":20,"items":{"type":"string","maxLength":500}},"blockers":{"type":"array","maxItems":20,"items":{"type":"string","maxLength":500}},"propose_publication":{"type":"boolean"}}}`

func (host Codex) Run(ctx context.Context, request Request) (Result, error) {
	if host.CheckConfiguration != nil {
		if err := host.CheckConfiguration(); err != nil {
			return Result{}, err
		}
	}
	return runProvider(ctx, providerConfig{name: "codex", executable: host.Executable, model: host.Model, timeout: host.Timeout}, request)
}

// Claude runs the claude CLI that the developer's environment resolves when
// each turn starts, with the developer's own sign-in. OAuthToken and APIKey,
// taken from the engine's environment, take precedence over that sign-in.
type Claude struct {
	CheckConfiguration                    func() error
	Executable, Model, OAuthToken, APIKey string
	Timeout                               time.Duration
}

func (host Claude) Run(ctx context.Context, request Request) (Result, error) {
	if host.CheckConfiguration != nil {
		if err := host.CheckConfiguration(); err != nil {
			return Result{}, err
		}
	}
	return runProvider(ctx, providerConfig{name: "claude", executable: host.Executable, model: host.Model, oauthToken: host.OAuthToken, apiKey: host.APIKey, timeout: host.Timeout}, request)
}

func (result Result) Validate() error {
	if result.Care != nil {
		return result.Care.Validate()
	}
	if result.Review != nil {
		return result.Review.Validate()
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	var schema openapi3.Schema
	var document any
	if json.Unmarshal([]byte(implementationSchema), &schema) != nil || json.Unmarshal(data, &document) != nil || schema.VisitJSON(document) != nil {
		return errors.New("agent output does not match the implementation schema")
	}
	if result.ProposePublication && len(result.Blockers) > 0 {
		return errors.New("agent proposed publication with unresolved blockers")
	}
	description := result.Description
	if result.ProposePublication && (strings.TrimSpace(description.Title) == "" || strings.TrimSpace(description.Why) == "") {
		return errors.New("publication requires a nonempty title and why")
	}
	if result.ProposePublication && strings.ContainsAny(description.Title, "\r\n") {
		return errors.New("publication requires a single-line title")
	}
	if result.ProposePublication && (len(description.Changes) < 2 || len(description.Changes) > 5) {
		return errors.New("publication requires two to five outcome-level changes")
	}
	for _, item := range append(append([]string{}, description.Changes...), description.ReviewerNotes...) {
		if strings.TrimSpace(item) == "" || strings.ContainsAny(item, "\r\n") {
			return errors.New("publication description items must be nonempty single lines")
		}
	}
	publicFields := []string{description.Title, description.Why}
	publicFields = append(publicFields, description.Changes...)
	publicFields = append(publicFields, description.ReviewerNotes...)
	publicCopy := strings.ToLower(strings.Join(publicFields, "\n"))
	for _, claim := range []string{"ready for controller verification", "ready for verification", "ready for review", "all tests passed", "tests passed", "verification passed", "ci passed", "should work", "<resolved-spec", "you are an ai developer", "## instructions", "## your task", "<!--", "todo:", "tbd:"} {
		if strings.Contains(publicCopy, claim) {
			return errors.New("publication description contains placeholder, prompt, or unsupported claim text")
		}
	}
	return nil
}
