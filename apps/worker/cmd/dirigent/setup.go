package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/buildinfo"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/diagnostics"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"golang.org/x/term"
)

var interactiveInput = func(input io.Reader) bool { file, ok := input.(*os.File); return ok && term.IsTerminal(int(file.Fd())) }
var setupGitHubOrigin = "https://api.github.com"
var defaultSetupAPIOrigin = "https://dirigent.zmile.hr"

func repositoryCommand(ctx context.Context, command string, args []string, input io.Reader, output io.Writer) error {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	bundlePath := flags.String("bundle", "", "write an offline redacted diagnostic JSON bundle to a new file")
	apiOrigin := flags.String("api-origin", "", "Rails origin for fresh setup")
	projectID := flags.Int64("project-id", 0, "Rails project for fresh setup, when several bind the repository")
	organization := flags.String("organization", "", "organization slug that owns a new project, when several can see the repository")
	setupCommand := flags.String("setup", "", "project command run once in each fresh execution workspace (empty for none)")
	verifyCommand := flags.String("verify", "", "project command that checks a change before publication (empty for none)")
	allowMutation := flags.Bool("allow-github-mutations", false, "explicitly allow previewed label creation in headless setup")
	if err := flags.Parse(args); err != nil {
		return errors.New("invalid command options; use --api-origin, --project-id, --organization, --setup, --verify or --allow-github-mutations")
	}
	var setupFlag, verifyFlag *string
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "setup":
			setupFlag = setupCommand
		case "verify":
			verifyFlag = verifyCommand
		}
	})
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments; see dirigent setup options")
	}
	if *projectID < 0 {
		return errors.New("--project-id must be a positive project ID")
	}
	if *bundlePath != "" && command != "doctor" {
		return errors.New("--bundle is available only with doctor")
	}
	if command != "setup" && (*allowMutation || *apiOrigin != "" || *projectID != 0 || *organization != "" || setupFlag != nil || verifyFlag != nil) {
		return errors.New("status and doctor read repository policy and do not accept setup options")
	}
	root, err := controlroot.Discover(".")
	if err != nil {
		return err
	}
	choiceReader := bufio.NewReader(input)
	if command == "doctor" && *bundlePath != "" {
		if err := diagnostics.Write(*bundlePath, diagnostics.Collect(ctx, root)); err != nil {
			return err
		}
		_, err := fmt.Fprintln(output, "Redacted diagnostic bundle written; no credentials, repository content or local output included.")
		return err
	}
	p, loadErr := controlroot.Load(root)
	_, statErr := os.Lstat(filepath.Join(root, ".dirigent", "config.toml"))
	fresh := os.IsNotExist(statErr)
	// The machine login of dirigent login is the only Dirigent credential; no
	// browser visit or code is needed here. It is checked before any question.
	var client *workerapi.Client
	var login string
	if command == "setup" && fresh {
		repository, err := controlroot.Origin(root)
		if err != nil {
			return err
		}
		origin := strings.TrimRight(*apiOrigin, "/")
		if origin == "" {
			origin = defaultSetupAPIOrigin
		}
		if err := controlroot.ValidateAPIOrigin(origin); err != nil {
			return errors.New("--api-origin must be an HTTPS Rails origin (HTTP allowed only on loopback), without credentials, path, query or fragment")
		}
		p = controlroot.Default(origin, 0, repository)
		if client, login, err = signedInClient(origin); err != nil {
			return err
		}
		if err := chooseProjectCommands(root, &p, setupFlag, verifyFlag, choiceReader, interactiveInput(input), output); err != nil {
			return err
		}
	} else if loadErr != nil {
		return loadErr
	} else if (*apiOrigin != "" && strings.TrimRight(*apiOrigin, "/") != p.APIOrigin) || (*projectID != 0 && *projectID != p.ProjectID) || *organization != "" || (setupFlag != nil && strings.TrimSpace(*setupFlag) != p.Setup) || (verifyFlag != nil && strings.TrimSpace(*verifyFlag) != p.Verify) {
		return errors.New("setup options conflict with existing policy; deliberate policy edits are preserved, so edit .dirigent/config.toml instead")
	} else if err := p.CheckLocal(root); err != nil {
		return err
	} else if client, login, err = signedInClient(p.APIOrigin); err != nil {
		return err
	}
	if command == "setup" && fresh {
		project, err := connectProject(ctx, p.APIOrigin, login, p.Repository, *projectID, *organization, choiceReader, interactiveInput(input), output)
		if err != nil {
			return err
		}
		p.ProjectID = project.ID
	}
	if err := p.Validate(); err != nil {
		return err
	}
	if err := p.CheckLocal(root); err != nil {
		return err
	}
	session, err := openSetupSession(ctx, client, workerapi.SessionOptions{ProjectID: p.ProjectID, ClientName: "dirigent-" + command, ClientVersion: buildinfo.Version})
	if err != nil {
		return setupCoordinatorError(p.APIOrigin, err)
	}
	if session.RepositoryFullName() == "" {
		return errors.New("Rails project has no active repository binding (or server needs updating); configure the project repository and rerun setup")
	}
	if session.RepositoryFullName() != p.Repository {
		return errors.New("origin mismatch: Rails project repository differs from Git origin; check project_id in .dirigent/config.toml")
	}
	fmt.Fprintf(output, "Effective project development: %s. Final merges remain human controlled.\n", session.DevelopmentMode())
	if command == "doctor" {
		if composed, err := composeDevelopmentPolicy(p, session.DevelopmentMode(), session.BranchUpdatePolicy()); err == nil {
			reportExecutionSources(output, composed)
		}
	}
	if session.DevelopmentMode() == "automatic" {
		fmt.Fprintln(output, "Published PRs receive dirigent:watch automatically. Add this label to adopt other same-repository PRs for configured review, CI repair and branch updates.")
	}
	// Save the proven connection before long preparation, so a failed check can
	// be resumed by rerunning setup.
	if command == "setup" {
		if _, err := controlroot.Write(root, p); err != nil {
			return err
		}
	}
	developmentPolicy, err := effectiveDevelopmentPolicy(p, session.DevelopmentMode(), session.BranchUpdatePolicy())
	if err != nil {
		return fmt.Errorf("Connected, but execution is blocked: %w; rerun dirigent setup", err)
	}
	if err := developmentPolicy.CheckLocal(root); err != nil {
		return err
	}
	if developmentPolicy.Care.Mode == "maintenance" {
		if _, err := controlroot.ResolveSkills(root, []string{developmentPolicy.Care.Skill}); err != nil {
			return fmt.Errorf("Care is blocked: %w", err)
		}
		if err := controlroot.CheckMaintenanceEvidence(root, p.Repository, developmentPolicy.Care.Maintenance); err != nil {
			return err
		}
	}
	if command != "status" && (developmentPolicy.Implementation.Enabled || developmentPolicy.Care.Mode == "maintenance") {
		if err := checkProviderEnvironment(ctx, root, developmentPolicy, output); err != nil {
			return err
		}
	}
	// Open the engine's current-protocol session without registering execution.
	fmt.Fprintln(output, "Checking the engine session...")
	validated, err := openSetupSession(ctx, client, engineSessionOptions(developmentPolicy))
	if err != nil {
		return fmt.Errorf("Connected, but worker authority or the current worker protocol is unavailable; check project mode and protocol revision, then rerun setup: %w", setupCoordinatorError(p.APIOrigin, err))
	}
	if validated.RepositoryFullName() != p.Repository || validated.DevelopmentMode() != session.DevelopmentMode() || !reflect.DeepEqual(validated.BranchUpdatePolicy(), session.BranchUpdatePolicy()) || !reflect.DeepEqual(validated.PublicationPolicy(), session.PublicationPolicy()) {
		return errors.New("project changed during setup; rerun setup to validate current behavior")
	}
	fmt.Fprintln(output, "Checking GitHub access and labels...")
	token, err := githubReadTokenSource(client, p.ProjectID, p.Repository).Token(ctx)
	if err != nil {
		return setupGitHubAccessError(p, err)
	}
	missing, canWrite, err := inspectSetupGitHub(ctx, p, token)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		for _, label := range missing {
			fmt.Fprintf(output, "Proposed GitHub change: create label %q in %s (color 7057ff).\n", label, p.Repository)
		}
		if command != "setup" {
			return errors.New("required GitHub labels are missing; rerun dirigent setup to review label creation")
		}
		if !canWrite {
			return errors.New("GitHub permission failure: label creation requires repository write access")
		}
		if interactiveInput(input) {
			fmt.Fprint(output, "Apply these GitHub changes? [y/N]: ")
			answer, err := choiceReader.ReadString('\n')
			if err != nil || !strings.EqualFold(strings.TrimSpace(answer), "y") {
				return errors.New("GitHub changes declined; no labels created")
			}
		} else if !*allowMutation {
			return errors.New("headless GitHub mutation refused; review the preview and rerun with --allow-github-mutations")
		}
		for _, label := range missing {
			body, _ := json.Marshal(map[string]string{"name": label, "color": "7057ff"})
			if err := setupGitHubRequest(ctx, token, http.MethodPost, "/repos/"+p.Repository+"/labels", string(body), nil); err != nil {
				return err
			}
			fmt.Fprintf(output, "Created GitHub label %q.\n", label)
		}
	}
	effective := developmentPolicy.Care.BranchUpdate.Effective()
	fmt.Fprintf(output, "PR branch updates: %s; conflicts: %s; attempts: %d; time budget: %ds. Unset strategy means manual updates.\n", effective.Strategy, effective.Conflicts, effective.MaxAttempts, effective.TimeoutSeconds)
	if command != "setup" {
		_, err = fmt.Fprintln(output, "Configuration and connection checked; live work remains subject to current project authority, environment, CI and review gates.")
		return err
	}
	if err := p.Validate(); err != nil {
		return err
	}
	changes, err := controlroot.Write(root, p)
	if err != nil {
		return err
	}
	if len(changes) == 0 {
		fmt.Fprintln(output, "No control-root changes; existing policy preserved.")
	}
	for _, change := range changes {
		fmt.Fprintln(output, change)
	}
	setupSummary(output, developmentPolicy)
	return nil
}

func inspectSetupGitHub(ctx context.Context, p controlroot.Policy, token string) ([]string, bool, error) {
	var repo struct {
		FullName    string `json:"full_name"`
		Permissions struct {
			Push  bool `json:"push"`
			Admin bool `json:"admin"`
		} `json:"permissions"`
	}
	if err := setupGitHubRequest(ctx, token, http.MethodGet, "/repos/"+p.Repository, "", &repo); err != nil {
		return nil, false, err
	}
	if strings.ToLower(repo.FullName) != p.Repository {
		return nil, false, errors.New("GitHub repository identity check failed")
	}
	// Installation tokens can report every user-role permission as false.
	// Metadata visibility is insufficient: probe an endpoint requiring contents:read.
	if err := setupGitHubRequest(ctx, token, http.MethodGet, "/repos/"+p.Repository+"/branches?per_page=1", "", nil); err != nil {
		return nil, false, err
	}
	var missing []string
	for _, label := range p.Labels {
		err := setupGitHubRequest(ctx, token, http.MethodGet, "/repos/"+p.Repository+"/labels/"+url.PathEscape(label), "", nil)
		if errors.Is(err, errGitHubNotFound) {
			missing = append(missing, label)
		} else if err != nil {
			return nil, false, err
		}
	}
	return missing, repo.Permissions.Push || repo.Permissions.Admin, nil
}

var errGitHubNotFound = errors.New("GitHub resource not found; check repository access")

func setupGitHubRequest(ctx context.Context, token, method, path, body string, result any) error {
	if token == "" {
		return fmt.Errorf("missing GitHub credential; provide repository access through %s (separate from the machine login)", githubapi.TokenEnvironmentVariable)
	}
	req, err := http.NewRequestWithContext(ctx, method, setupGitHubOrigin+path, strings.NewReader(body))
	if err != nil {
		return errors.New("invalid GitHub request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		return errors.New("GitHub connectivity failed; check network access")
	}
	defer response.Body.Close()
	if response.StatusCode == 404 {
		return errGitHubNotFound
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("GitHub access failed (HTTP %d); check repository permissions and rate limits", response.StatusCode)
	}
	if result != nil {
		if err := json.NewDecoder(io.LimitReader(response.Body, 1024*1024)).Decode(result); err != nil {
			return errors.New("invalid GitHub repository response")
		}
	}
	return nil
}

// Bound coordinator requests independently of interactive prompts.
func openSetupSession(ctx context.Context, client *workerapi.Client, options workerapi.SessionOptions) (*workerapi.Session, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return client.OpenSession(ctx, options)
}

// connectProject finds or creates the coordinator project for repository, as
// the signed-in user. Where several projects or organizations qualify, an
// interactive setup asks; a headless one fails with the flags to choose.
func connectProject(ctx context.Context, origin, login, repository string, projectID int64, organization string, reader *bufio.Reader, interactive bool, output io.Writer) (*workerapi.ConnectedProject, error) {
	for {
		requestCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		connection, err := workerapi.ConnectRepository(requestCtx, origin, login, repository, projectID, organization)
		cancel()
		if err != nil {
			return nil, setupCoordinatorError(origin, err)
		}
		if project := connection.Project; project != nil {
			action := "Connected to existing"
			if project.Created {
				action = "Created"
			}
			fmt.Fprintf(output, "%s project %q (#%d) in %s for %s.\n", action, project.Name, project.ID, project.Organization.Name, repository)
			return project, nil
		}
		if projectID != 0 || organization != "" {
			return nil, errors.New("the coordinator asked for a choice again; rerun setup")
		}
		if !interactive {
			var list strings.Builder
			fmt.Fprintf(&list, "Several projects or organizations can take %s; rerun setup with one of:", repository)
			for _, choice := range connection.Choices {
				if choice.ProjectID != 0 {
					fmt.Fprintf(&list, "\n  --project-id %d    project %q in %s", choice.ProjectID, choice.ProjectName, choice.Organization.Name)
				} else {
					fmt.Fprintf(&list, "\n  --organization %s    a new project in %s", choice.Organization.Slug, choice.Organization.Name)
				}
			}
			return nil, errors.New(list.String())
		}
		fmt.Fprintf(output, "Several projects or organizations can take %s:\n", repository)
		for index, choice := range connection.Choices {
			if choice.ProjectID != 0 {
				fmt.Fprintf(output, "  %d) project %q (#%d) in %s\n", index+1, choice.ProjectName, choice.ProjectID, choice.Organization.Name)
			} else {
				fmt.Fprintf(output, "  %d) a new project in %s\n", index+1, choice.Organization.Name)
			}
		}
		fmt.Fprintf(output, "Choice [1-%d]: ", len(connection.Choices))
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			return nil, errors.New("project choice incomplete; rerun setup or pass --project-id or --organization")
		}
		index, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil || index < 1 || index > len(connection.Choices) {
			return nil, errors.New("invalid project choice; rerun setup or pass --project-id or --organization")
		}
		choice := connection.Choices[index-1]
		if choice.ProjectID != 0 {
			projectID = choice.ProjectID
		} else {
			organization = choice.Organization.Slug
		}
	}
}

// setupCoordinatorError explains a failed coordinator request. A refusal is
// the coordinator's own answer and names what to fix; only a failure to get
// an answer is reported as the coordinator being unavailable.
func setupCoordinatorError(origin string, err error) error {
	if errors.Is(err, workerapi.ErrSignedOut) {
		return signedOutError{origin}
	}
	if errors.Is(err, workerapi.ErrContractIncompatible) {
		return err
	}
	var api *workerapi.APIError
	if errors.As(err, &api) && !api.Retryable {
		if api.ActionURL != "" {
			return fmt.Errorf("%s\nOpen %s", api.Message, api.ActionURL)
		}
		return errors.New(api.Message)
	}
	return fmt.Errorf("Rails coordinator at %s is unavailable; retry setup: %w", origin, err)
}

// setupGitHubAccessError explains a refused GitHub read authorization as a
// GitHub App problem of the repository's owner, not a coordinator outage.
func setupGitHubAccessError(p controlroot.Policy, err error) error {
	var api *workerapi.APIError
	if errors.As(err, &api) && !api.Retryable && api.Code == workerv1.GithubAppRequired {
		owner, _, _ := strings.Cut(p.Repository, "/")
		message := fmt.Sprintf("The Dirigent GitHub App cannot read %s: %s. Install it for %s, or accept its requested permissions, then rerun dirigent setup.", p.Repository, strings.TrimSuffix(api.Message, "."), owner)
		if api.ActionURL != "" {
			message += "\nOpen " + api.ActionURL
		}
		return errors.New(message)
	}
	return setupCoordinatorError(p.APIOrigin, err)
}
