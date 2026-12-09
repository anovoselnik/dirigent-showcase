package githubapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

var ErrIncompleteFeedback = errors.New("complete PR feedback is unavailable")

type Feedback struct {
	ResolveTarget string `json:"resolve_target,omitempty"`
	Target        string `json:"target"`
	Source        string `json:"source"`
	Thread        string `json:"thread,omitempty"`
	Path          string `json:"path,omitempty"`
	// Finding and Severity identify a Review finding thread Dirigent opened.
	// Its root is answerable like feedback although Dirigent authored it.
	Finding  string `json:"finding,omitempty"`
	Severity string `json:"severity,omitempty"`
	// Direction lists the human replies in an open finding's thread that its
	// answer follows, such as "skip this" or "do it differently".
	Direction []string `json:"direction,omitempty"`
	// Disposition is addressed or declined once Dirigent answered the finding.
	Disposition string `json:"disposition,omitempty"`
	// Reopened marks a finding a later Review round found unfixed after it
	// was addressed. It is open again and blocking, whatever its severity was.
	Reopened   bool     `json:"reopened,omitempty"`
	Resolved   bool     `json:"resolved,omitempty"`
	CanRespond bool     `json:"can_respond"`
	Responded  bool     `json:"responded"`
	Guidance   string   `json:"guidance,omitempty"`
	Answers    []string `json:"answers,omitempty"`
	FeedbackComment
}

type FeedbackComment struct {
	ID        string    `json:"id"`
	Body      string    `json:"body"`
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Own       bool      `json:"viewerDidAuthor"`
	Author    struct {
		Type  string `json:"__typename"`
		Login string `json:"login"`
	} `json:"author"`
	// Commit is the head a review was published on.
	Commit *struct {
		OID string `json:"oid"`
	} `json:"commit,omitempty"`
}

type FeedbackContext struct {
	Items []Feedback `json:"items"`
}

type feedbackPage struct {
	Next   bool   `json:"hasNextPage"`
	Cursor string `json:"endCursor"`
}

type feedbackConnection struct {
	Nodes []FeedbackComment `json:"nodes"`
	Page  feedbackPage      `json:"pageInfo"`
}

const feedbackFields = `id body url createdAt updatedAt viewerDidAuthor author{__typename login}`

// FeedbackContext retains all human context, even in mixed or resolved threads.
// Bot participation and permission to resolve a thread remain separate decisions.
func (o *Observer) FeedbackContext(ctx context.Context, target workerapi.ResourceTarget, bots []string) (FeedbackContext, error) {
	owner, repo, number, err := pullRequestTarget(target)
	result := FeedbackContext{Items: []Feedback{}}
	if err != nil {
		return result, err
	}
	encodedSize := len(`{"items":[]}`)
	appendItem := func(item Feedback) error {
		data, err := json.Marshal(item)
		if err != nil {
			return err
		}
		encodedSize += len(data)
		if len(result.Items) > 0 {
			encodedSize++
		}
		if encodedSize > 192<<10 {
			return ErrIncompleteFeedback
		}
		result.Items = append(result.Items, item)
		return nil
	}
	// root marks a page that starts a review thread. Its first comment is the
	// only one that can open a Review finding.
	appendComments := func(source, thread, path string, resolved, root bool, comments []FeedbackComment) error {
		for i, comment := range comments {
			if comment.ID == "" || comment.URL == "" || comment.UpdatedAt.IsZero() {
				return ErrIncompleteFeedback
			}
			key := feedbackTarget(source, comment)
			allowed := !comment.Own && strings.TrimSpace(comment.Body) != "" && (comment.Author.Type == "User" || comment.Author.Type == "Bot" && slices.Contains(bots, comment.Author.Login))
			item := Feedback{Target: key, Source: source, Thread: thread, Path: path, Resolved: resolved, CanRespond: allowed, FeedbackComment: comment}
			// Every other comment the worker authored stays ignored.
			if root && i == 0 && comment.Own {
				if id, severity, ok := workerapi.ParseFindingMarker(comment.Body); ok {
					// A resolved finding thread is closed: answered and resolved
					// by Dirigent, or resolved by a human without a reply.
					item.Finding, item.Severity, item.CanRespond = id, severity, !resolved
				}
			}
			if err := appendItem(item); err != nil {
				return err
			}
		}
		return nil
	}
	for _, connection := range []string{"comments", "reviews"} {
		var cursor any
		for page := 0; page < 10; page++ {
			var response struct {
				Repository struct {
					PR *struct {
						Feedback *feedbackConnection `json:"feedback"`
					} `json:"pullRequest"`
				} `json:"repository"`
			}
			fields := feedbackFields
			if connection == "reviews" {
				fields += " commit{oid}"
			}
			query := `query($owner:String!,$repo:String!,$number:Int!,$cursor:String){repository(owner:$owner,name:$repo){pullRequest(number:$number){feedback:` + connection + `(first:100,after:$cursor){nodes{` + fields + `} pageInfo{hasNextPage endCursor}}}}}`
			if err := o.revalidator.graphQL(ctx, query, map[string]any{"owner": owner, "repo": repo, "number": number, "cursor": cursor}, &response); err != nil {
				return result, err
			}
			if response.Repository.PR == nil || response.Repository.PR.Feedback == nil {
				return result, ErrIncompleteFeedback
			}
			items := response.Repository.PR.Feedback
			if err := appendComments(connection, "", "", false, false, items.Nodes); err != nil {
				return result, err
			}
			if !items.Page.Next {
				break
			}
			if page == 9 || items.Page.Cursor == "" || items.Page.Cursor == cursor {
				return result, ErrIncompleteFeedback
			}
			cursor = items.Page.Cursor
		}
	}
	baseline := strings.Split(target.ObservedBaseline, ":")
	head := ""
	if len(baseline) >= 3 {
		head = baseline[2]
	}
	prTarget := fmt.Sprintf("%x", sha256.Sum256([]byte(target.Repository+"\x00pr-review\x00"+strconv.FormatInt(number, 10)+"\x00"+head)))
	if err := appendItem(Feedback{Target: prTarget, Source: "pr", CanRespond: true, FeedbackComment: FeedbackComment{ID: "pr", URL: "https://github.com/" + target.Repository + "/pull/" + strconv.FormatInt(number, 10), Body: "Needs-human findings from this PR review"}}); err != nil {
		return result, err
	}
	if slot, ok := budgetSlot(result, target.Repository, number); ok {
		if err := appendItem(slot); err != nil {
			return result, err
		}
	}
	var cursor any
	for page := 0; page < 10; page++ {
		var response struct {
			Repository struct {
				PR *struct {
					Threads *struct {
						Nodes []struct {
							ID       string              `json:"id"`
							Path     string              `json:"path"`
							Resolved bool                `json:"isResolved"`
							Comments *feedbackConnection `json:"comments"`
						} `json:"nodes"`
						Page feedbackPage `json:"pageInfo"`
					} `json:"reviewThreads"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		query := `query($owner:String!,$repo:String!,$number:Int!,$cursor:String){repository(owner:$owner,name:$repo){pullRequest(number:$number){reviewThreads(first:100,after:$cursor){nodes{id path isResolved comments(first:100){nodes{` + feedbackFields + `} pageInfo{hasNextPage endCursor}}} pageInfo{hasNextPage endCursor}}}}}`
		if err := o.revalidator.graphQL(ctx, query, map[string]any{"owner": owner, "repo": repo, "number": number, "cursor": cursor}, &response); err != nil {
			return result, err
		}
		if response.Repository.PR == nil || response.Repository.PR.Threads == nil {
			return result, ErrIncompleteFeedback
		}
		threads := response.Repository.PR.Threads
		for _, thread := range threads.Nodes {
			if thread.ID == "" || thread.Comments == nil {
				return result, ErrIncompleteFeedback
			}
			comments := thread.Comments
			for commentPage := 0; ; commentPage++ {
				if err := appendComments("thread", thread.ID, thread.Path, thread.Resolved, commentPage == 0, comments.Nodes); err != nil {
					return result, err
				}
				if !comments.Page.Next {
					break
				}
				if commentPage == 9 || comments.Page.Cursor == "" {
					return result, ErrIncompleteFeedback
				}
				var next struct {
					Node *struct {
						Comments *feedbackConnection `json:"comments"`
					} `json:"node"`
				}
				query := `query($id:ID!,$cursor:String!){node(id:$id){... on PullRequestReviewThread{comments(first:100,after:$cursor){nodes{` + feedbackFields + `} pageInfo{hasNextPage endCursor}}}}}`
				if err := o.revalidator.graphQL(ctx, query, map[string]any{"id": thread.ID, "cursor": comments.Page.Cursor}, &next); err != nil {
					return result, err
				}
				if next.Node == nil || next.Node.Comments == nil || next.Node.Comments.Page.Next && next.Node.Comments.Page.Cursor == comments.Page.Cursor {
					return result, ErrIncompleteFeedback
				}
				comments = next.Node.Comments
			}
		}
		if !threads.Page.Next {
			break
		}
		if page == 9 || threads.Page.Cursor == "" || threads.Page.Cursor == cursor {
			return result, ErrIncompleteFeedback
		}
		cursor = threads.Page.Cursor
	}
	result.reopen()
	result.direct()
	for i := range result.Items {
		item := &result.Items[i]
		if item.Thread != "" && !item.Resolved && item.Author.Type == "Bot" && slices.Contains(bots, item.Author.Login) {
			allowed := true
			for _, member := range result.Items {
				if member.Thread == item.Thread && (member.Author.Type != "Bot" || member.Author.Login != item.Author.Login && !member.Own) {
					allowed = false
				}
			}
			if allowed {
				item.ResolveTarget = item.Author.Login + "/" + item.Thread
			}
		}
		var completedAt time.Time
		for _, response := range result.Items {
			if response.Own && strings.Contains(response.Body, workerapi.FeedbackMarker("reply", item.Target)) {
				item.Responded = true
				if completedAt.IsZero() || response.CreatedAt.Before(completedAt) {
					completedAt = response.CreatedAt
				}
				if item.Finding != "" && item.Disposition == "" {
					item.Disposition = workerapi.ParseDisposition(response.Body)
				}
			}
		}
		for _, response := range result.Items {
			if !response.Own {
				continue
			}
			if strings.Contains(response.Body, workerapi.FeedbackMarker("guidance", item.Target)) {
				item.Guidance = response.URL
				for _, answer := range result.Items {
					if !answer.Own && answer.Author.Type == "User" && answer.CreatedAt.After(response.CreatedAt) && (completedAt.IsZero() || !answer.CreatedAt.After(completedAt) && !answer.UpdatedAt.After(completedAt)) && (strings.Contains(answer.Body, response.URL) || answer.Thread != "" && answer.Thread == response.Thread) {
						item.Answers = append(item.Answers, answer.Target)
					}
				}
			}
		}
	}
	for _, item := range result.Items {
		for _, answer := range item.Answers {
			for i := range result.Items {
				if result.Items[i].Target == answer {
					result.Items[i].CanRespond = false
				}
			}
		}
	}
	data, err := json.Marshal(result)
	if err != nil {
		return result, err
	}
	if len(data) > 192<<10 {
		return result, ErrIncompleteFeedback
	}
	return result, nil
}

// reopen gives a finding that a later Review round reopened a fresh target
// per reopen reply, so the answer to its earlier revision no longer counts and
// the next repair pass answers it again. A reopened finding is blocking.
func (f *FeedbackContext) reopen() {
	for i := range f.Items {
		finding := &f.Items[i]
		if finding.Finding == "" || finding.Thread == "" {
			continue
		}
		var latest *Feedback
		for j := range f.Items {
			reply := &f.Items[j]
			if reply.Own && reply.Thread == finding.Thread && j != i {
				if id, _, ok := workerapi.ParseReopenMarker(reply.Body); ok && id == finding.Finding && (latest == nil || !reply.CreatedAt.Before(latest.CreatedAt)) {
					latest = reply
				}
			}
		}
		if latest == nil {
			continue
		}
		finding.Target = fmt.Sprintf("%x", sha256.Sum256([]byte(finding.Target+"\x00reopened\x00"+latest.ID)))
		finding.Severity, finding.Reopened = workerapi.FindingBlocking, true
	}
}

// direct attaches the human replies in a Review finding thread to the finding
// as its direction. They are answered through the finding, whose reply Dirigent
// resolves the thread with, and never on their own. A resolved finding thread
// is closed: nothing in it is answered. A human reply made after Dirigent
// answered an open finding thread stays ordinary feedback.
func (f *FeedbackContext) direct() {
	for i := range f.Items {
		finding := &f.Items[i]
		if finding.Finding == "" || finding.Thread == "" {
			continue
		}
		var answeredAt time.Time
		for _, response := range f.Items {
			if response.Own && strings.Contains(response.Body, workerapi.FeedbackMarker("reply", finding.Target)) && (answeredAt.IsZero() || response.CreatedAt.Before(answeredAt)) {
				answeredAt = response.CreatedAt
			}
		}
		for j := range f.Items {
			reply := &f.Items[j]
			if j == i || reply.Thread != finding.Thread || reply.Own || reply.Author.Type != "User" {
				continue
			}
			if finding.Resolved {
				reply.CanRespond = false
				continue
			}
			if answeredAt.IsZero() || reply.CreatedAt.Before(answeredAt) && !reply.UpdatedAt.After(answeredAt) {
				reply.CanRespond = false
				finding.Direction = append(finding.Direction, reply.Target)
			}
		}
	}
}

// ReviewSlot reports whether target is the worker's own PR-level slot for
// needs-human findings. It accepts a guidance request and has nothing to reply to.
func (f *FeedbackContext) ReviewSlot(target string) bool {
	if f == nil {
		return false
	}
	for _, item := range f.Items {
		if item.Target == target {
			return item.Source == "pr"
		}
	}
	return false
}

// Considered identifies the feedback a care pass acts on: every revision it
// may still answer, whether its thread is resolved, and the human answers to
// its guidance requests. A new or edited review, comment or thread changes it.
// The worker's own comments, revisions already answered and authors care does
// not respond to leave it unchanged, so unrelated activity never does. An open
// Review finding is the exception: Dirigent opened it for care to answer.
func (f FeedbackContext) Considered() string {
	entries := []string{}
	for _, item := range f.Items {
		if item.Source == "pr" || item.Source == "budget" {
			continue
		}
		if item.CanRespond && !item.Responded {
			entries = append(entries, fmt.Sprintf("revision\x00%s\x00%t", item.Target, item.Resolved))
			// A new or edited human reply on an open finding directs it anew.
			for _, direction := range item.Direction {
				entries = append(entries, "direction\x00"+item.Target+"\x00"+direction)
			}
		}
		for _, answer := range item.Answers {
			entries = append(entries, "answer\x00"+item.Target+"\x00"+answer)
		}
	}
	slices.Sort(entries)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(entries, "\n"))))
}

// OpenFindings counts Review findings still waiting for an answer: unresolved
// finding threads without an addressed or declined reply. A finding that waits
// for a human answer to its guidance request is open too.
func (f *FeedbackContext) OpenFindings() int {
	if f == nil {
		return 0
	}
	open := 0
	for _, item := range f.Items {
		if item.Finding != "" && item.CanRespond && !item.Responded {
			open++
		}
	}
	return open
}

func (f FeedbackContext) WaitingForGuidance() string {
	for _, item := range f.Items {
		// A human who resolved a finding closed it, guidance request included.
		if item.Finding != "" && item.Resolved {
			continue
		}
		if item.Guidance != "" && !item.Responded && len(item.Answers) == 0 {
			return item.Guidance
		}
	}
	return ""
}

// OpenGuidance lists the URLs of Dirigent's guidance requests that no human
// answered and no reply or resolved finding closed. Unlike WaitingForGuidance
// it includes a request about an earlier head's PR-level findings, whose
// target no longer names a current item but which still waits for an answer.
func (f FeedbackContext) OpenGuidance() []string {
	const prefix = "<!-- dirigent-feedback-guidance:"
	open := []string{}
	for _, request := range f.Items {
		if !request.Own {
			continue
		}
		rest := request.Body
		for {
			_, after, found := strings.Cut(rest, prefix)
			if !found {
				break
			}
			target, remainder, ok := strings.Cut(after, " -->")
			if !ok {
				break
			}
			rest = remainder
			if !guidanceClosed(f.Items, request, target) && !slices.Contains(open, request.URL) {
				open = append(open, request.URL)
			}
		}
	}
	slices.Sort(open)
	return open
}

func guidanceClosed(items []Feedback, request Feedback, target string) bool {
	reply := workerapi.FeedbackMarker("reply", target)
	for _, item := range items {
		switch {
		case item.Target == target && item.Finding != "" && item.Resolved:
			return true
		case item.Own && strings.Contains(item.Body, reply):
			return true
		case !item.Own && item.Author.Type == "User" && item.CreatedAt.After(request.CreatedAt) && (strings.Contains(item.Body, request.URL) || item.Thread != "" && item.Thread == request.Thread):
			return true
		}
	}
	return false
}

func feedbackTarget(source string, comment FeedbackComment) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(source+"\x00"+comment.ID+"\x00"+comment.UpdatedAt.Format(time.RFC3339Nano)+"\x00"+comment.Body)))
}
