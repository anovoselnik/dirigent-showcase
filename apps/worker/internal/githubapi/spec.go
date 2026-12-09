package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// ResolvedSpecContext contains only bounded, untrusted source snapshots.
type ResolvedSpecContext struct {
	Text               string
	References         []string
	RequirementsDigest string
}

var ErrIncompleteSpec = errors.New("missing specification context")

const maximumSpecBytes = 48 << 10
const maximumSpecDepth = 4
const maximumSpecIssues = 8

type specIssue struct {
	Reference string          `json:"reference"`
	Number    int64           `json:"number"`
	Title     string          `json:"title"`
	Body      string          `json:"body"`
	State     string          `json:"state"`
	PR        json.RawMessage `json:"pull_request,omitempty"`
}

func incompleteSpec(reference, reason string) error {
	if len(reference) > 200 {
		reference = reference[:200] + "…"
	}
	return fmt.Errorf("%w: %s (%s)", ErrIncompleteSpec, reference, reason)
}

// IssueContext uses the controller's read authority, never the agent's ambient gh
// login. It resolves only declared parent/planning links from the claimed slice.
func (p *IssueProvider) IssueContext(ctx context.Context, target workerapi.ResourceTarget, snapshot IssueSnapshot) (ResolvedSpecContext, error) {
	var result ResolvedSpecContext
	if target.Kind != "issue" || target.Number == nil || *target.Number < 1 || snapshot.Number != *target.Number || !regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`).MatchString(target.Repository) {
		return result, errors.New("explicit matching issue target required for specification context")
	}
	root, err := url.Parse(p.Root)
	if err != nil {
		return result, err
	}
	reader := &Revalidator{apiRoot: root, token: p.Token, tokenSource: p.TokenSource, client: p.Client}
	owner, repo, _ := strings.Cut(target.Repository, "/")
	reference := "https://github.com/" + target.Repository + "/issues/" + strconv.FormatInt(snapshot.Number, 10)
	child := specIssue{Reference: "spec:" + reference, Number: snapshot.Number, Title: snapshot.Title, Body: snapshot.Body, State: "open"}
	if len(child.Body) > maximumSpecBytes || len(child.Title) > 1000 {
		return result, incompleteSpec(reference, "source exceeds size bound")
	}
	links, err := declaredSpecLinks(snapshot.Body, owner, repo, false)
	if err != nil {
		return result, incompleteSpec(reference, "unsupported or missing declared reference")
	}
	issues, err := resolveSpecIssues(ctx, links, &child, reader.get)
	if err != nil {
		return result, err
	}
	payload := struct {
		Issue      specIssue   `json:"issue"`
		Issues     []specIssue `json:"resolved_issues"`
		References []string    `json:"spec_references"`
	}{Issue: child, Issues: issues, References: []string{child.Reference}}
	for _, item := range issues {
		payload.References = append(payload.References, item.Reference)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return result, err
	}
	if len(data) > maximumSpecBytes {
		return result, incompleteSpec(reference, "bundle exceeds 48 KiB")
	}
	return ResolvedSpecContext{Text: string(data), References: payload.References}, nil
}

// The same bounded traversal serves implementation and PR care. Visiting and
// visited are distinct so shared parents are deduplicated but cycles fail closed.
func resolveSpecIssues(ctx context.Context, links []string, child *specIssue, get func(context.Context, []string, any) error) ([]specIssue, error) {
	issues := []specIssue{}
	seen, visiting := map[string]bool{}, map[string]bool{}
	size := 0
	if child != nil {
		visiting[strings.ToLower(strings.TrimPrefix(child.Reference, "spec:"))] = true
		data, _ := json.Marshal(child)
		size = len(data)
	}
	var visit func(string, int) error
	visit = func(ref string, depth int) error {
		key := strings.ToLower(ref)
		if visiting[key] {
			return incompleteSpec(ref, "cyclic reference")
		}
		if depth > maximumSpecDepth {
			return incompleteSpec(ref, "reference depth exceeds 4")
		}
		if seen[key] {
			return nil
		}
		if len(seen) >= maximumSpecIssues {
			return incompleteSpec(ref, "more than 8 linked issues")
		}
		seen[key], visiting[key] = true, true
		parts := strings.Split(strings.TrimPrefix(ref, "https://github.com/"), "/")
		var item specIssue
		if err := get(ctx, []string{"repos", parts[0], parts[1], "issues", parts[3]}, &item); err != nil {
			var failure *HTTPFailure
			if errors.As(err, &failure) && !failure.Transient {
				return incompleteSpec(ref, fmt.Sprintf("source unavailable, HTTP %d", failure.Status))
			}
			if errors.Is(err, errGitHubResponseTooLarge) {
				return incompleteSpec(ref, "source exceeds response size bound")
			}
			return err
		}
		if strconv.FormatInt(item.Number, 10) != parts[3] || len(item.PR) > 0 {
			return incompleteSpec(ref, "source is not the declared issue")
		}
		if len(item.Body) > maximumSpecBytes || len(item.Title) > 1000 {
			return incompleteSpec(ref, "source exceeds size bound")
		}
		item.Reference = "spec:" + ref
		data, _ := json.Marshal(item)
		size += len(data)
		if size > maximumSpecBytes {
			return incompleteSpec(ref, "bundle exceeds 48 KiB")
		}
		issues = append(issues, item)
		parents, err := declaredSpecLinks(item.Body, parts[0], parts[1], false)
		if err != nil {
			return incompleteSpec(ref, "unsupported or missing declared reference")
		}
		for _, parent := range parents {
			if err := visit(parent, depth+1); err != nil {
				return err
			}
		}
		delete(visiting, key)
		return nil
	}
	for _, ref := range links {
		if err := visit(ref, 1); err != nil {
			return nil, err
		}
	}
	return issues, nil
}

// Follow only declared context, never every incidental issue mention in a PRD.
// Unsupported planning URLs fail closed rather than being silently omitted.
func declaredSpecLinks(body, owner, repo string, root bool) ([]string, error) {
	fragments := []string{}
	if root {
		pattern := regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?|refs?|supports?|implements?)\s+((?:https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/issues/|#)[1-9][0-9]*)`)
		for _, match := range pattern.FindAllStringSubmatch(body, -1) {
			fragments = append(fragments, match[1])
		}
		marker := regexp.MustCompile(`<!--\s*dirigent-issue:([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+):([1-9][0-9]*)\s*-->`)
		for _, match := range marker.FindAllStringSubmatch(body, -1) {
			fragments = append(fragments, "https://github.com/"+match[1]+"/issues/"+match[2])
		}
	}
	declaration := regexp.MustCompile(`(?i)^(?:#{1,6}\s*)?(?:parent(?:\s+(?:spec|prd|issue))?|(?:linked\s+)?(?:planning|plan|spec)(?:\s+(?:context|links?|issues?))?)\b(?:\s*:\s*(.*)|\s*)$`)
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		match := declaration.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}
		fragment := strings.TrimSpace(match[1])
		if fragment == "" {
			for j := i + 1; j < len(lines); j++ {
				line := strings.TrimSpace(lines[j])
				if strings.HasPrefix(line, "# ") || strings.HasPrefix(line, "##") || line == "" && fragment != "" {
					break
				}
				if line != "" {
					fragment += "\n" + line
				}
			}
		}
		// Bare Plan/Spec headings commonly contain the issue's own prose. A
		// colon, parent label, or link-like destination is an explicit declaration.
		label := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
		if (strings.EqualFold(label, "plan") || strings.EqualFold(label, "spec")) && !regexp.MustCompile(`#[1-9][0-9]*|://|\]\(`).MatchString(fragment) {
			continue
		}
		fragments = append(fragments, fragment)
	}
	link := regexp.MustCompile(`https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/issues/[1-9][0-9]*|#[1-9][0-9]*`)
	refs := []string{}
	for _, fragment := range fragments {
		matches := link.FindAllString(fragment, -1)
		if len(matches) == 0 {
			return nil, ErrIncompleteSpec
		}
		// Every destination must be supported, even alongside a valid issue link.
		// Checking only HTTP URLs would silently drop relative Markdown sources.
		destinations := regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s)<>]+`).FindAllString(fragment, -1)
		for _, match := range regexp.MustCompile(`\[[^\]\n]*\]\(\s*<?([^\s)>]+)`).FindAllStringSubmatch(fragment, -1) {
			destinations = append(destinations, match[1])
		}
		for _, raw := range destinations {
			if link.FindString(raw) != raw {
				return nil, ErrIncompleteSpec
			}
		}
		for _, match := range matches {
			if strings.HasPrefix(match, "#") {
				match = "https://github.com/" + owner + "/" + repo + "/issues/" + strings.TrimPrefix(match, "#")
			}
			refs = append(refs, match)
		}
	}
	return refs, nil
}
