package agenthost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/taskprocess"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/google/uuid"
)

const maximumStructuredOutput = 256 << 10

const implementationResultInstructions = "Implementation result: use schema_version=2. Summary is the private implementation handoff. Description contains title, why, changes, and reviewer_notes for the pull request and must describe the complete current branch diff, not only the latest action. Why explains the concrete problem and intended outcome without repeating the title. Changes contains two to five concise outcome-level items, not filenames, implementation chronology, or verification claims. Reviewer_notes contains only material risks, tradeoffs, uncertainty, or a useful review entry point and is otherwise empty. Never include placeholders, copied prompt text, predicted test results, or generic readiness claims. propose_publication=true means the implementation is ready for controller verification, not that verification has passed or publication is authorized. Reserve blockers for unresolved implementation problems, failed checks, or decisions that prevent proceeding; retain those blockers and set propose_publication=false. A result with propose_publication=true must have an empty blockers array."

// MaximumTurnTimeout bounds one agent turn, including slow repository verification.
const MaximumTurnTimeout = time.Hour

// MaximumPromptBytes bounds the prompt handed to a provider. Callers keep
// large repository content in the workspace and name it rather than inline it.
const MaximumPromptBytes = 128 << 10

// CheckPrompt reports whether a provider accepts the prompt's size.
func CheckPrompt(prompt string) error {
	if prompt == "" {
		return errors.New("provider prompt is empty")
	}
	if len(prompt) > MaximumPromptBytes {
		return fmt.Errorf("provider prompt is %d bytes, over the %d byte limit", len(prompt), MaximumPromptBytes)
	}
	return nil
}

// TurnTimedOut reports a turn stopped at its own deadline. Summary is the
// provider's last streamed assistant message, untrusted and possibly empty.
type TurnTimedOut struct{ Provider, Summary string }

func (e *TurnTimedOut) Error() string { return e.Provider + " agent turn timed out" }
func (e *TurnTimedOut) Unwrap() error { return context.DeadlineExceeded }

// ProviderFailure classifies a provider turn that produced no usable result.
// ResetAt is set only when a usage-limited provider reported its reset time.
// Message is the provider's own redacted explanation of a request it refused
// as invalid; other provider output is never retained.
type ProviderFailure struct {
	Provider, Code string
	ResetAt        time.Time
	Message        string
}

func (e *ProviderFailure) Error() string {
	if e.UsageLimited() {
		return e.Provider + " provider failed: " + e.Code + " (" + resetText(e.ResetAt) + ")"
	}
	if e.RequestInvalid() && e.Message != "" {
		return e.Provider + " provider failed: " + e.Code + " (" + e.Message + ")"
	}
	return e.Provider + " provider failed: " + e.Code
}

type providerConfig struct {
	name, executable, model, oauthToken, apiKey string
	timeout                                     time.Duration
}
type providerTurn struct {
	config                                        providerConfig
	request                                       Request
	installation                                  Installation
	exchange, schema, output, schemaText, session string
}

func runProvider(ctx context.Context, config providerConfig, request Request) (Result, error) {
	var result Result
	if err := CheckPrompt(request.Prompt); err != nil {
		return result, err
	}
	if config.timeout <= 0 || config.timeout > MaximumTurnTimeout {
		return result, fmt.Errorf("provider turn timeout %s is outside 1–3600 seconds", config.timeout)
	}
	exchange, err := taskprocess.TempDir(ctx, "dirigent-turn-")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(exchange)
	turn := providerTurn{config: config, request: request, exchange: exchange, schema: filepath.Join(exchange, "schema.json"), output: filepath.Join(exchange, "result.json"), schemaText: implementationSchema}
	if request.Mode == "care" {
		turn.schemaText, err = careSchemaJSON()
		if err != nil {
			return result, err
		}
	} else if request.Mode == "review" {
		turn.schemaText = reviewSchema
	} else if request.Mode != "" {
		return result, errors.New("unsupported agent turn mode")
	}
	if err := os.WriteFile(turn.schema, []byte(turn.schemaText), 0400); err != nil {
		return result, err
	}
	if config.name == "claude" {
		turn.session = uuid.NewString()
	}
	// Reading the developer environment does not count against the turn.
	developer, err := devenv.Environment(ctx, request.Task.Workspace, request.Task)
	if err != nil {
		return result, err
	}
	// The provider is resolved afresh for every turn, so an upgrade or a
	// version switch needs no setup rerun and no engine restart.
	turn.installation, err = ResolveInstallation(ctx, config.name, config.executable, developer, request.Task.Workspace)
	if err != nil {
		return result, err
	}
	if request.Resolved != nil {
		request.Resolved(turn.installation)
	}
	if request.Activity != nil {
		request.Activity("Provider " + turn.installation.String())
	}
	// The turn uses the developer's own configuration directory and sign-in;
	// nothing is copied, so a token the CLI refreshes stays valid afterwards.
	loginFile := LoginFile(config.name, developer)
	if loginFile != "" && !filepath.IsAbs(loginFile) {
		// The provider resolves a relative configuration directory from the
		// workspace it runs in.
		loginFile = filepath.Join(request.Task.Workspace, loginFile)
	}
	secrets := []string{config.oauthToken, config.apiKey}
	secrets = append(secrets, LoginSecrets(loginFile)...)
	secrets = append(secrets, devenv.Secrets(developer)...)
	secrets = append(secrets, devenv.GHToken(ctx, developer)...)
	providerEnvironment := developer
	if config.name == "claude" {
		providerEnvironment = append(providerEnvironment, "DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
		// Tokens from the engine's environment take precedence over the
		// developer's sign-in, as Claude Code gives them precedence.
		if config.oauthToken != "" {
			providerEnvironment = append(providerEnvironment, "CLAUDE_CODE_OAUTH_TOKEN="+config.oauthToken)
		}
		if config.apiKey != "" {
			providerEnvironment = append(providerEnvironment, "ANTHROPIC_API_KEY="+config.apiKey)
		}
	}
	bounded, cancel := context.WithTimeout(ctx, config.timeout)
	defer cancel()
	prompt := request.Prompt + companionInstructions(config.name, request.Task.Workspace)
	if request.Mode == "" {
		prompt += "\n\n" + implementationResultInstructions
	}
	for attempt := 0; attempt < 2; attempt++ {
		// The schema-repair call resumes a turn that already returned a result,
		// so a rejection there is not a refusal of the turn's first request.
		capture := &providerCapture{name: config.name, session: turn.session, output: request.Output, secrets: secrets, authPath: loginFile, worked: attempt > 0}
		if request.Activity != nil {
			label := "turn"
			if attempt > 0 {
				label = "schema repair (same session)"
			}
			request.Activity("Provider " + config.name + " " + label)
		}
		runErr := turn.run(bounded, attempt > 0, providerEnvironment, strings.NewReader(prompt), capture)
		capture.finish()
		if runErr != nil && bounded.Err() != nil {
			if request.Activity != nil {
				request.Activity("Provider " + config.name + " cancelled")
			}
			if errors.Is(bounded.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
				capture.refreshSecrets()
				return result, &TurnTimedOut{Provider: config.name, Summary: redactSecrets(capture.summary(), capture.secrets)}
			}
			return result, bounded.Err()
		}
		if runErr != nil && capture.usageLimited {
			return result, &ProviderFailure{Provider: config.name, Code: "usage_limited", ResetAt: capture.resetAt}
		}
		if runErr != nil && capture.unauthenticated {
			return result, &ProviderFailure{Provider: config.name, Code: "unauthenticated"}
		}
		if runErr != nil && capture.rejected {
			return result, capture.requestInvalid()
		}
		if runErr != nil {
			return result, &ProviderFailure{Provider: config.name, Code: "process_failed"}
		}
		if capture.wrongSession {
			return result, &ProviderFailure{Provider: config.name, Code: "session_mismatch"}
		}
		if capture.failed && capture.usageLimited {
			return result, &ProviderFailure{Provider: config.name, Code: "usage_limited", ResetAt: capture.resetAt}
		}
		if capture.failed && capture.unauthenticated {
			return result, &ProviderFailure{Provider: config.name, Code: "unauthenticated"}
		}
		if capture.failed && capture.rejected {
			return result, capture.requestInvalid()
		}
		if capture.failed {
			return result, &ProviderFailure{Provider: config.name, Code: "request_failed"}
		}
		if turn.session == "" {
			turn.session = capture.session
		}
		var data []byte
		if config.name == "codex" {
			data, err = readStructuredFile(turn.output)
		} else {
			data = capture.structured
			if len(data) == 0 {
				err = errors.New("missing structured result")
			} else {
				err = nil
			}
		}
		if err == nil {
			capture.refreshSecrets()
			secrets = capture.secrets
			data = redactStructured(data, secrets)
			result, err = decodeProviderResult(data, turn.schemaText, request.Mode)
		}
		if err == nil {
			return result, nil
		}
		diagnostic := redactSecrets(err.Error(), secrets)
		if request.Activity != nil {
			request.Activity("Provider " + config.name + " result rejected: " + diagnostic)
		}
		if attempt == 1 {
			return Result{}, &ProviderFailure{Provider: config.name, Code: "schema_invalid_after_repair"}
		}
		if _, err := uuid.Parse(turn.session); err != nil {
			return Result{}, &ProviderFailure{Provider: config.name, Code: "repair_session_unavailable"}
		}
		if err := os.Remove(turn.output); err != nil && !os.IsNotExist(err) {
			return Result{}, err
		}
		prompt = "Correct only your final structured response to conform to the supplied JSON schema and result rules. Validation failure: " + diagnostic + ". Keep the same observed head/base, findings and evidence from this generation. Preserve unresolved blockers; do not claim checks passed without evidence. Do not run tools, modify the workspace, or perform new work. Return the corrected JSON only."
		if request.Mode == "" {
			prompt += "\n\n" + implementationResultInstructions
		}
	}
	return Result{}, &ProviderFailure{Provider: config.name, Code: "schema_invalid_after_repair"}
}

// run starts one provider process in the execution workspace with the
// developer's environment plus the provider's own turn configuration.
func (t providerTurn) run(ctx context.Context, repair bool, environment []string, input io.Reader, output io.Writer) error {
	args := t.arguments(repair)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = t.request.Task.Workspace
	cmd.Env = environment
	cmd.Stdin = input
	cmd.Stdout = output
	cmd.Stderr = output
	return taskprocess.Run(ctx, cmd)
}

func (t providerTurn) arguments(repair bool) []string {
	executable := t.installation.Path
	if t.config.name == "codex" {
		// The turn runs with the developer's own access and sign-in; Codex adds
		// no sandbox of its own and never asks for approval. The developer's
		// config.toml (MCP servers, hooks, plugins and other personal settings)
		// and execpolicy rules are skipped so a turn behaves the same on every
		// machine; AGENTS.md is loaded as usual, and CLAUDE.md where a
		// directory has no AGENTS.md.
		common := []string{"--ignore-user-config", "--ignore-rules", "-c", "approval_policy=\"never\"", "-c", "sandbox_mode=\"danger-full-access\"", "-c", "check_for_update_on_startup=false", "-c", `project_doc_fallback_filenames=["CLAUDE.md"]`, "-c", "features.hooks=false", "-c", "features.plugins=false", "-c", "features.apps=false", "-c", "features.shell_snapshot=false", "-c", "features.skill_mcp_dependency_install=false", "--json", "--output-schema", t.schema, "--output-last-message", t.output}
		args := []string{executable, "exec"}
		if repair {
			args = append(args, "resume")
		} else {
			args = append(args, "--cd", t.request.Task.Workspace, "--color", "never")
			if t.request.SkipGitRepositoryCheck {
				args = append(args, "--skip-git-repo-check")
			}
		}
		args = append(args, common...)
		if t.config.model != "" {
			args = append(args, "--model", t.config.model)
		}
		if repair {
			args = append(args, t.session)
		}
		return append(args, "-")
	}
	// The turn runs with the developer's own access and sign-in; Claude adds no
	// sandbox of its own and never asks for permission. Only project settings
	// load, so the repository's CLAUDE.md (or AGENTS.md where it has none)
	// reaches the agent while the developer's personal settings, plugins and
	// hooks do not. Project hooks stay off too, and MCP servers come only from
	// the empty configuration given here.
	settings := map[string]any{"disableAllHooks": true}
	encoded, _ := json.Marshal(settings)
	tools := "Read,Glob,Grep,Edit,Write,Bash"
	// A reviewer reads and runs checks but has no file editing tools; the
	// controller still rejects a review turn that changed the workspace.
	if t.request.Mode == "review" {
		tools = "Read,Glob,Grep,Bash"
	}
	if repair {
		tools = ""
	}
	args := []string{executable, "--print", "--setting-sources", "project", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`, "--dangerously-skip-permissions", "--tools", tools, "--settings", string(encoded), "--output-format", "stream-json", "--verbose", "--json-schema", t.schemaText}
	if t.config.model != "" {
		args = append(args, "--model", t.config.model)
	}
	if repair {
		args = append(args, "--resume", t.session)
	} else {
		args = append(args, "--session-id", t.session)
	}
	return args
}

func readStructuredFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maximumStructuredOutput {
		return nil, errors.New("agent output must be a bounded regular JSON file")
	}
	return os.ReadFile(path)
}
func decodeProviderResult(data []byte, schemaText, mode string) (Result, error) {
	var result Result
	var schema openapi3.Schema
	var document any
	if len(data) > maximumStructuredOutput || json.Unmarshal([]byte(schemaText), &schema) != nil || json.Unmarshal(data, &document) != nil || schema.VisitJSON(document) != nil {
		return result, errors.New("invalid structured schema")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var destination any = &result
	switch mode {
	case "care":
		result.Care = &CareResult{}
		destination = result.Care
	case "review":
		result.Review = &ReviewResult{}
		destination = result.Review
	}
	if decoder.Decode(destination) != nil || decoder.Decode(new(any)) != io.EOF {
		return Result{}, errors.New("invalid structured output")
	}
	if err := result.Validate(); err != nil {
		return Result{}, err
	}
	return result, nil
}

// Provider-specific event envelopes stay within the host. Only session identity
// and the bounded final JSON survive parsing; activity is streamed locally.
type providerCapture struct {
	secrets                                                       []string
	mu                                                            sync.Mutex
	name, session, authPath                                       string
	output                                                        io.Writer
	pending, structured                                           []byte
	message, rejection                                            string
	overflow, wrongSession, failed, usageLimited, unauthenticated bool
	worked, rejected                                              bool
	resetAt                                                       time.Time
}

// requestInvalid is the failure of a turn whose first request the provider
// refused, carrying the provider's explanation with credentials redacted.
func (c *providerCapture) requestInvalid() *ProviderFailure {
	c.refreshSecrets()
	// Redact before bounding: a credential cut at the bound would otherwise
	// leave a prefix that no longer matches its full value.
	return &ProviderFailure{Provider: c.name, Code: "request_invalid", Message: boundedRejection(redactSecrets(c.rejection, c.secrets))}
}

func (c *providerCapture) Write(data []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, b := range data {
		if b == '\n' {
			if !c.overflow {
				c.line(c.pending)
				if err := c.emit(c.pending); err != nil {
					return 0, err
				}
			}
			c.pending = nil
			c.overflow = false
			continue
		}
		if !c.overflow {
			if len(c.pending) >= 256<<10 {
				c.pending = nil
				c.overflow = true
			} else {
				c.pending = append(c.pending, b)
			}
		}
	}
	return len(data), nil
}
func (c *providerCapture) finish() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.overflow && len(c.pending) > 0 {
		c.line(c.pending)
		_ = c.emit(c.pending)
	}
	c.pending = nil
}
func (c *providerCapture) line(data []byte) {
	if text := assistantText(c.name, data); text != "" {
		c.message = text
	}
	var event providerEvent
	err := json.Unmarshal(data, &event)
	// A Claude assistant event carries an object message, which the string
	// field refuses; its other fields are still decoded.
	var mismatch *json.UnmarshalTypeError
	if err == nil || errors.As(err, &mismatch) {
		if message, ok := event.rejection(c.name, data); ok && !c.worked && !c.rejected {
			c.rejected, c.rejection = true, message
		}
		if event.worked(c.name) {
			c.worked = true
		}
	}
	if err != nil {
		// Provider CLIs can print account errors as plain text on stderr.
		if usageLimitText(string(data)) {
			c.limit(data)
		}
		if authenticationText(string(data)) {
			c.unauthenticated = true
		}
		return
	}
	if event.usageLimited(c.name) {
		c.limit(data)
	}
	if event.unauthenticated(c.name) {
		c.unauthenticated = true
	}
	id := ""
	if c.name == "codex" && event.Type == "thread.started" {
		id = event.Thread
	}
	if c.name == "claude" {
		id = event.Session
	}
	if id != "" {
		if _, err := uuid.Parse(id); err != nil {
			c.wrongSession = true
		} else if c.session != "" && c.session != id {
			c.wrongSession = true
		} else {
			c.session = id
		}
	}
	if c.name == "claude" && event.Type == "result" {
		c.failed = event.IsError
		if len(event.Structured) <= maximumStructuredOutput {
			c.structured = append([]byte{}, event.Structured...)
		}
	}
}

const maximumTurnSummary = 2000

func (c *providerCapture) summary() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	runes := []rune(strings.TrimSpace(c.message))
	if len(runes) > maximumTurnSummary {
		return string(runes[:maximumTurnSummary-1]) + "…"
	}
	return string(runes)
}

// assistantText extracts the visible text of one assistant message event so a
// timed-out turn can hand its latest account of progress to the next attempt.
func assistantText(provider string, data []byte) string {
	var event struct {
		Type    string          `json:"type"`
		Message json.RawMessage `json:"message"`
		Item    struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"item"`
		Msg struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"msg"`
	}
	if json.Unmarshal(data, &event) != nil {
		return ""
	}
	if provider == "codex" {
		if event.Type == "item.completed" && event.Item.Type == "agent_message" {
			return event.Item.Text
		}
		if event.Msg.Type == "agent_message" {
			return event.Msg.Message
		}
		return ""
	}
	var message struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if event.Type != "assistant" || json.Unmarshal(event.Message, &message) != nil {
		return ""
	}
	var parts []string
	for _, content := range message.Content {
		if content.Type == "text" && strings.TrimSpace(content.Text) != "" {
			parts = append(parts, content.Text)
		}
	}
	return strings.Join(parts, "\n")
}

type providerEvent struct {
	Type           string          `json:"type"`
	Thread         string          `json:"thread_id"`
	Session        string          `json:"session_id"`
	Structured     json.RawMessage `json:"structured_output"`
	IsError        bool            `json:"is_error"`
	Result         json.RawMessage `json:"result"`
	Message        string          `json:"message"`
	Error          json.RawMessage `json:"error"`
	APIErrorStatus int             `json:"api_error_status"`
	RateLimit      struct {
		Status string `json:"status"`
	} `json:"rate_limit_info"`
	// Older Codex releases wrap events in a msg envelope.
	Msg struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"msg"`
}

// Account limits end a turn without a usable result. Report them apart from
// ordinary process failures so operators wait for a reset or change providers.
func (e providerEvent) usageLimited(provider string) bool {
	if provider == "claude" {
		var kind string
		_ = json.Unmarshal(e.Error, &kind)
		rejected := e.Type == "rate_limit_event" && e.RateLimit.Status == "rejected"
		limitedMessage := e.Type == "assistant" && (kind == "rate_limit" || kind == "billing_error")
		limitedResult := e.Type == "result" && e.IsError && e.APIErrorStatus == 429
		return rejected || limitedMessage || limitedResult
	}
	message, ok := e.codexError()
	if !ok {
		return false
	}
	message = strings.ToLower(message)
	return strings.Contains(message, "usage limit") || strings.Contains(message, "usage_limit_reached") || strings.Contains(message, "quota")
}

// codexError is the message of a Codex error event; ok is false for other events.
func (e providerEvent) codexError() (string, bool) {
	message := e.Message
	if e.Msg.Type == "error" || e.Msg.Type == "stream_error" {
		message = e.Msg.Message
	} else if e.Type != "error" && e.Type != "turn.failed" {
		return "", false
	}
	var failure struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(e.Error, &failure) == nil && failure.Message != "" {
		message = failure.Message
	}
	return message, true
}

func (c *providerCapture) emit(line []byte) error {
	if c.output == nil {
		return nil
	}
	c.refreshSecrets()
	text := redactSecrets(string(line), c.secrets)
	_, err := io.WriteString(c.output, text+"\n")
	return err
}
func redactSecrets(value string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" {
			value = strings.ReplaceAll(value, secret, "[REDACTED]")
		}
	}
	return value
}
func authenticationSecrets(data []byte) []string {
	var document any
	if json.Unmarshal(data, &document) != nil {
		return nil
	}
	var secrets []string
	var visit func(any)
	visit = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			for key, value := range node {
				lower := strings.ToLower(key)
				if text, ok := value.(string); ok && (strings.Contains(lower, "token") || strings.Contains(lower, "key") || strings.Contains(lower, "password")) {
					secrets = append(secrets, text)
				}
				visit(value)
			}
		case []any:
			for _, value := range node {
				visit(value)
			}
		}
	}
	visit(document)
	return secrets
}
func redactStructured(data []byte, secrets []string) []byte {
	var document any
	if json.Unmarshal(data, &document) != nil {
		return data
	}
	var clean func(any) any
	clean = func(value any) any {
		switch node := value.(type) {
		case string:
			return redactSecrets(node, secrets)
		case map[string]any:
			for key, value := range node {
				node[key] = clean(value)
			}
		case []any:
			for i := range node {
				node[i] = clean(node[i])
			}
		}
		return value
	}
	encoded, err := json.Marshal(clean(document))
	if err != nil {
		return nil
	}
	return encoded
}

// Keep previous credentials as well as refreshed values for the whole turn.
func (c *providerCapture) refreshSecrets() {
	info, err := os.Lstat(c.authPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return
	}
	data, err := os.ReadFile(c.authPath)
	if err != nil {
		return
	}
	for _, value := range authenticationSecrets(data) {
		found := false
		for _, existing := range c.secrets {
			if existing == value {
				found = true
				break
			}
		}
		if !found {
			c.secrets = append(c.secrets, value)
		}
	}
}
