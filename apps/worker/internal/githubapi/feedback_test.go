package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestFeedbackPaginatesEverySurfaceAndReconsidersEdits(t *testing.T) {
	fixture := &testenv.FeedbackServer{PageSize: 1}
	fixture.Add("comments", "conversation-1", "Keep this behavior", "human", "User", "", false)
	fixture.Add("comments", "conversation-2", "The failure is reproducible", "human", "User", "", false)
	fixture.Add("reviews", "review-1", "Review summary", "reviewer", "User", "", false)
	fixture.Add("reviews", "review-2", "Bot summary", "trusted[bot]", "Bot", "", false)
	fixture.Add("thread", "inline-1", "Human inline request", "reviewer", "User", "thread-1", false)
	fixture.Add("thread", "inline-2", "More human context", "author", "User", "thread-1", false)
	fixture.Add("thread", "inline-3", "Allowed bot finding", "trusted[bot]", "Bot", "thread-2", false)
	fixture.Add("thread", "inline-4", "Unknown bot", "unknown[bot]", "Bot", "thread-3", false)
	server := httptest.NewServer(fixture)
	defer server.Close()
	observer, _ := NewObserver(server.URL, "read-only")
	n := int64(91)
	target := workerapi.ResourceTarget{Kind: "pull_request", Repository: "acme/first", Number: &n, ObservedBaseline: "pull_request:91:" + strings.Repeat("a", 40)}
	ctx := context.Background()
	first, err := observer.FeedbackContext(ctx, target, []string{"trusted[bot]"})
	if err != nil {
		t.Fatal(err)
	}
	bodies := []string{}
	allowed := 0
	var original Feedback
	for _, item := range first.Items {
		if item.Source == "pr" {
			continue
		}
		bodies = append(bodies, item.Body)
		if item.CanRespond {
			allowed++
		}
		if item.ID == "conversation-1" {
			original = item
		}
	}
	want := []string{"Keep this behavior", "The failure is reproducible", "Review summary", "Bot summary", "Human inline request", "More human context", "Allowed bot finding", "Unknown bot"}
	if strings.Join(bodies, "|") != strings.Join(want, "|") || allowed != 7 {
		t.Fatalf("feedback=%v, eligible=%d", bodies, allowed)
	}
	fixture.Add("comments", "response-1", "Already addressed\n"+workerapi.FeedbackMarker("reply", original.Target), "dirigent[bot]", "Bot", "", true)
	second, err := observer.FeedbackContext(ctx, target, []string{"trusted[bot]"})
	if err != nil {
		t.Fatal(err)
	}
	if !second.Items[0].Responded {
		t.Fatal("accepted reply was not recognized")
	}
	fixture.Edit("conversation-1", "Different requested behavior")
	third, err := observer.FeedbackContext(ctx, target, []string{"trusted[bot]"})
	if err != nil {
		t.Fatal(err)
	}
	if third.Items[0].Target == original.Target || third.Items[0].Responded || third.Items[0].Body != "Different requested behavior" {
		t.Fatalf("edited feedback lost: %+v", third.Items[0])
	}
}

func TestFeedbackSizeLimitIncludesCorrelatedGuidance(t *testing.T) {
	fixture := &testenv.FeedbackServer{}
	fixture.Add("comments", "finding", "Clarify the expected behavior", "human", "User", "", false)
	server := httptest.NewServer(fixture)
	defer server.Close()
	observer, _ := NewObserver(server.URL, "read-only")
	target := workerapi.ResourceTarget{Kind: "pull_request", Repository: "acme/first", Number: pointer(int64(91))}
	feedback, err := observer.FeedbackContext(context.Background(), target, nil)
	if err != nil {
		t.Fatal(err)
	}
	fixture.Add("comments", "guidance", workerapi.FeedbackMarker("guidance", feedback.Items[0].Target), "dirigent[bot]", "Bot", "", true)
	fixture.Items[1]["url"] = "https://github.com/acme/first/pull/91#" + strings.Repeat("a", 90<<10)
	feedback, err = observer.FeedbackContext(context.Background(), target, nil)
	if err != nil || feedback.WaitingForGuidance() == "" {
		t.Fatalf("lost bounded guidance: %v", err)
	}
	fixture.Items[1]["url"] = "https://github.com/acme/first/pull/91#" + strings.Repeat("a", 100<<10)
	if _, err := observer.FeedbackContext(context.Background(), target, nil); !errors.Is(err, ErrIncompleteFeedback) {
		t.Fatalf("accepted context over 192 KiB after correlating guidance: %v", err)
	}
}

func TestFeedbackRepliesRecoverLostResponsesAndCorrelateHumanAnswers(t *testing.T) {
	fixture := &testenv.FeedbackServer{PageSize: 1, LoseNextReply: true}
	fixture.Add("thread", "inline-1", "Which behavior should we keep?", "reviewer", "User", "thread-1", false)
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql" || strings.HasSuffix(r.URL.Path, "/comments") {
			fixture.ServeHTTP(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"number": 91, "state": "open", "updated_at": "2026-09-22T00:00:00Z", "head": map[string]any{"sha": head, "ref": "feature", "repo": map[string]string{"full_name": "acme/first"}}, "base": map[string]any{"sha": base, "ref": "main", "repo": map[string]string{"full_name": "acme/first"}}})
	}))
	defer server.Close()
	observer, _ := NewObserver(server.URL, "read-only")
	comments, _ := NewCommentExecutor(server.URL)
	provider := &FeedbackProvider{CommentExecutor: comments}
	n := int64(91)
	target := workerapi.ResourceTarget{Kind: "pull_request", Repository: "acme/first", Number: &n}
	ctx := context.Background()
	feedback, err := observer.FeedbackContext(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	var item Feedback
	for _, candidate := range feedback.Items {
		if candidate.ID == "inline-1" {
			item = candidate
		}
	}
	reply := workerapi.FeedbackReply{Target: item.Target, Kind: "guidance", Body: "Should empty values be accepted?", HeadSHA: head, BaseSHA: base}
	auth := workerapi.EffectAuthorization{Token: "controller", Repository: target.Repository, Permission: "guidance:write", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error { return nil }}
	identity, err := provider.PublishFeedback(ctx, target, reply, "<!-- dirigent-effect:recorded -->", auth)
	if err != nil {
		t.Fatal(err)
	}
	reply.Body = "Please clarify empty values differently"
	again, err := provider.PublishFeedback(ctx, target, reply, "<!-- dirigent-effect:recorded -->", auth)
	if err != nil {
		t.Fatal(err)
	}
	if identity != "https://github.com/acme/first/pull/91#reply-1" || again != identity || fixture.Replies != 1 {
		t.Fatalf("duplicate response: %s %s %d", identity, again, fixture.Replies)
	}
	fixture.Add("comments", "unrelated", "Unrelated follow-up", "human", "User", "", false)
	fixture.Add("thread", "answer-1", "Accept empty values", "human", "User", "thread-1", false)
	feedback, err = observer.FeedbackContext(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range feedback.Items {
		if candidate.ID == "inline-1" {
			item = candidate
		}
	}
	if item.Guidance != identity || len(item.Answers) != 1 {
		t.Fatalf("human answer not correlated: %+v", item)
	}
	fixture.Add("thread", "handled", "Implemented the clarified behavior\n"+workerapi.FeedbackMarker("reply", item.Target), "dirigent[bot]", "Bot", "thread-1", true)
	fixture.Add("thread", "follow-up", "A new finding after the answer was handled", "human", "User", "thread-1", false)
	feedback, err = observer.FeedbackContext(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range feedback.Items {
		if candidate.ID == "follow-up" && !candidate.CanRespond {
			t.Fatal("completed guidance suppressed new feedback")
		}
		if candidate.ID == "answer-1" && candidate.CanRespond {
			t.Fatal("consumed answer became new feedback")
		}
	}
	fixture.Edit("answer-1", "Corrected human answer")
	feedback, err = observer.FeedbackContext(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range feedback.Items {
		if candidate.ID == "answer-1" && !candidate.CanRespond {
			t.Fatal("edited answer was not reconsidered")
		}
	}
	fixture.Edit("inline-1", "Changed requirement")
	if err := provider.RecheckFeedback(ctx, target, reply, auth); err != ErrStaleResource {
		t.Fatalf("edited feedback allowed stale reply: %v", err)
	}
	if fixture.Threads[0]["isResolved"] != false {
		t.Fatal("human thread resolved")
	}
}

// Considered feedback is what care would act on. Activity it would not act on
// must leave it unchanged, or a bot comment discards a finished pass.
func TestConsideredFeedbackChangesOnlyWithFeedbackCareActsOn(t *testing.T) {
	fixture := &testenv.FeedbackServer{}
	fixture.Add("comments", "conversation-1", "Keep this behavior", "human", "User", "", false)
	fixture.Add("thread", "inline-1", "Allowed bot finding", "trusted[bot]", "Bot", "thread-1", false)
	server := httptest.NewServer(fixture)
	defer server.Close()
	observer, _ := NewObserver(server.URL, "read-only")
	n := int64(91)
	target := workerapi.ResourceTarget{Kind: "pull_request", Repository: "acme/first", Number: &n, ObservedBaseline: "pull_request:91:" + strings.Repeat("a", 40)}
	considered := func() string {
		t.Helper()
		feedback, err := observer.FeedbackContext(context.Background(), target, []string{"trusted[bot]"})
		if err != nil {
			t.Fatal(err)
		}
		return feedback.Considered()
	}
	before := considered()
	if before == "" || before != considered() {
		t.Fatal("considered feedback is not a stable identity")
	}
	// A bot care does not answer, and the worker's own status comment.
	fixture.Add("comments", "coverage-1", "Coverage 91.2%", "coverage[bot]", "Bot", "", false)
	fixture.Add("thread", "inline-2", "Unknown bot nit", "unknown[bot]", "Bot", "thread-2", false)
	fixture.Add("comments", "status-1", "Dirigent is reviewing this pull request", "dirigent[bot]", "Bot", "", true)
	if considered() != before {
		t.Fatal("activity care would not act on changed the considered feedback")
	}
	fixture.Add("reviews", "review-1", "Please handle the empty case", "reviewer", "User", "", false)
	added := considered()
	if added == before {
		t.Fatal("a new human review left the considered feedback unchanged")
	}
	fixture.Edit("conversation-1", "Change this behavior after all")
	edited := considered()
	if edited == added {
		t.Fatal("an edited comment left the considered feedback unchanged")
	}
	fixture.Add("thread", "inline-3", "Second allowed bot finding", "trusted[bot]", "Bot", "thread-3", false)
	if considered() == edited {
		t.Fatal("a new allowed bot thread left the considered feedback unchanged")
	}
}

// Dirigent's own marked finding threads are answerable; every other comment it
// authored stays ignored. Answering a finding resolves its thread, and a lost
// reply or resolution is recognized instead of repeated.
func TestOwnReviewFindingThreadsAreAnswerableAndResolvedAfterTheirReply(t *testing.T) {
	fixture := &testenv.FeedbackServer{}
	fixture.Add("thread", "finding-1", "The empty case is not handled\n\n"+workerapi.FindingMarker("f-1", "blocking"), "dirigent[bot]", "Bot", "thread-1", true)
	fixture.Add("thread", "human-on-finding", "Prefer an explicit error here", "reviewer", "User", "thread-1", false)
	fixture.Add("thread", "finding-2", "Consider a table test\n\n"+workerapi.FindingMarker("f-2", "suggestion"), "dirigent[bot]", "Bot", "thread-2", true)
	fixture.Add("thread", "finding-3", "Dismissed by a human\n\n"+workerapi.FindingMarker("f-3", "suggestion"), "dirigent[bot]", "Bot", "thread-3", true)
	fixture.Resolve("thread-3")
	fixture.Add("thread", "human-root", "Why is this needed?", "reviewer", "User", "thread-4", false)
	fixture.Add("thread", "own-marked-reply", "Not a finding\n\n"+workerapi.FindingMarker("f-4", "blocking"), "dirigent[bot]", "Bot", "thread-4", true)
	fixture.Add("comments", "own-status", "Status\n\n"+workerapi.FindingMarker("f-5", "blocking"), "dirigent[bot]", "Bot", "", true)
	fixture.Add("thread", "own-unmarked", "Dirigent note", "dirigent[bot]", "Bot", "thread-5", true)
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql" || strings.HasSuffix(r.URL.Path, "/comments") {
			fixture.ServeHTTP(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"number": 91, "state": "open", "updated_at": "2026-09-22T00:00:00Z", "head": map[string]any{"sha": head, "ref": "feature", "repo": map[string]string{"full_name": "acme/first"}}, "base": map[string]any{"sha": base, "ref": "main", "repo": map[string]string{"full_name": "acme/first"}}})
	}))
	defer server.Close()
	observer, _ := NewObserver(server.URL, "read-only")
	comments, _ := NewCommentExecutor(server.URL)
	provider := &FeedbackProvider{CommentExecutor: comments}
	target := workerapi.ResourceTarget{Kind: "pull_request", Repository: "acme/first", Number: pointer(int64(91))}
	ctx := context.Background()
	read := func() map[string]Feedback {
		t.Helper()
		feedback, err := observer.FeedbackContext(ctx, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		items := map[string]Feedback{}
		for _, item := range feedback.Items {
			items[item.ID] = item
		}
		return items
	}
	items := read()
	if item := items["finding-1"]; !item.CanRespond || item.Finding != "f-1" || item.Severity != "blocking" || item.Thread != "thread-1" {
		t.Fatalf("open finding is not answerable: %+v", item)
	}
	if item := items["finding-2"]; !item.CanRespond || item.Severity != "suggestion" {
		t.Fatalf("suggestion is not answerable: %+v", item)
	}
	if item := items["finding-3"]; item.CanRespond || item.Finding != "f-3" {
		t.Fatalf("finding a human resolved still needs a reply: %+v", item)
	}
	// A human reply on a finding directs the finding and is answered with it.
	if items["human-on-finding"].CanRespond || !slices.Contains(items["finding-1"].Direction, items["human-on-finding"].Target) || !items["human-root"].CanRespond {
		t.Fatal("human feedback lost")
	}
	for _, id := range []string{"own-marked-reply", "own-status", "own-unmarked"} {
		if items[id].CanRespond || items[id].Finding != "" {
			t.Fatalf("own comment %s became answerable: %+v", id, items[id])
		}
	}
	auth := workerapi.EffectAuthorization{Token: "controller", Repository: target.Repository, Permission: "guidance:write", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error { return nil }}
	marker := "<!-- dirigent-effect:recorded -->"

	// A reply whose response was lost is recognized and its thread resolved.
	fixture.LoseNextReply = true
	declined := workerapi.FeedbackReply{Target: items["finding-1"].Target, Kind: "reply", Body: "Declined: callers validate the empty case first", HeadSHA: head, BaseSHA: base}
	identity, err := provider.PublishFeedback(ctx, target, declined, marker, auth)
	if err != nil || identity == "" || fixture.Replies != 1 || fixture.Resolutions != 1 || !fixture.ThreadResolved("thread-1") {
		t.Fatalf("lost reply was not recognized and resolved: %q %v replies=%d resolutions=%d", identity, err, fixture.Replies, fixture.Resolutions)
	}
	if observed, found, err := provider.InspectFeedback(ctx, target, declined, marker, auth); err != nil || !found || observed != identity {
		t.Fatalf("answered finding not observed: %q %v %v", observed, found, err)
	}
	if item := read()["finding-1"]; item.CanRespond || !item.Responded {
		t.Fatalf("answered finding is still open: %+v", item)
	}

	// A resolution whose request failed leaves the finding answered but
	// unresolved; completing it later posts no second reply.
	fixture.RejectNextResolve = true
	addressed := workerapi.FeedbackReply{Target: items["finding-2"].Target, Kind: "reply", Body: "Added a table test", HeadSHA: head, BaseSHA: base}
	if _, err := provider.PublishFeedback(ctx, target, addressed, marker, auth); err == nil {
		t.Fatal("unconfirmed resolution was reported")
	}
	if _, found, err := provider.InspectFeedback(ctx, target, addressed, marker, auth); err != nil || found {
		t.Fatalf("unresolved answer counted as complete: %v %v", found, err)
	}
	addressed.Body = "Reworded after restart"
	if _, err := provider.PublishFeedback(ctx, target, addressed, marker, auth); err != nil {
		t.Fatal(err)
	}
	if replies := fixture.ThreadReplies("thread-2"); len(replies) != 1 || !strings.Contains(replies[0], "Added a table test") || !fixture.ThreadResolved("thread-2") {
		t.Fatalf("finding thread: replies=%q resolved=%v", replies, fixture.ThreadResolved("thread-2"))
	}

	// Threads Dirigent did not open are answered but never resolved.
	human := workerapi.FeedbackReply{Target: items["human-root"].Target, Kind: "reply", Body: "It keeps retries idempotent", HeadSHA: head, BaseSHA: base}
	if _, err := provider.PublishFeedback(ctx, target, human, marker, auth); err != nil {
		t.Fatal(err)
	}
	if fixture.ThreadResolved("thread-4") || fixture.Resolutions != 2 {
		t.Fatal("Dirigent resolved a thread it did not open")
	}
}

func TestGuidanceOnAReviewFindingLeavesItsThreadOpen(t *testing.T) {
	fixture := &testenv.FeedbackServer{}
	fixture.Add("thread", "finding-1", "Deleting accounts drops audit history\n\n"+workerapi.FindingMarker("f-1", "blocking"), "dirigent[bot]", "Bot", "thread-1", true)
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql" {
			fixture.ServeHTTP(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"number": 91, "state": "open", "updated_at": "2026-09-22T00:00:00Z", "head": map[string]any{"sha": head, "ref": "feature", "repo": map[string]string{"full_name": "acme/first"}}, "base": map[string]any{"sha": base, "ref": "main", "repo": map[string]string{"full_name": "acme/first"}}})
	}))
	defer server.Close()
	observer, _ := NewObserver(server.URL, "read-only")
	comments, _ := NewCommentExecutor(server.URL)
	provider := &FeedbackProvider{CommentExecutor: comments}
	target := workerapi.ResourceTarget{Kind: "pull_request", Repository: "acme/first", Number: pointer(int64(91))}
	ctx := context.Background()
	feedback, err := observer.FeedbackContext(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	auth := workerapi.EffectAuthorization{Token: "controller", Repository: target.Repository, Permission: "guidance:write", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error { return nil }}
	finding := ""
	for _, item := range feedback.Items {
		if item.ID == "finding-1" {
			finding = item.Target
		}
	}
	guidance := workerapi.FeedbackReply{Target: finding, Kind: "guidance", Body: "Should audit history be kept?", HeadSHA: head, BaseSHA: base}
	if _, err := provider.PublishFeedback(ctx, target, guidance, "<!-- dirigent-effect:recorded -->", auth); err != nil {
		t.Fatal(err)
	}
	feedback, err = observer.FeedbackContext(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fixture.ThreadResolved("thread-1") || feedback.OpenFindings() != 1 || feedback.WaitingForGuidance() == "" {
		t.Fatal("finding waiting for a human was closed")
	}
}

func TestHumanRepliesOnReviewFindingThreadsDirectTheFinding(t *testing.T) {
	fixture := &testenv.FeedbackServer{}
	fixture.Add("thread", "finding-open", "The empty case is not handled\n\n"+workerapi.FindingMarker("f-open", "blocking"), "dirigent[bot]", "Bot", "thread-open", true)
	fixture.Add("thread", "direct-open", "Skip this one", "reviewer", "User", "thread-open", false)
	fixture.Add("thread", "finding-closed", "Consider a table test\n\n"+workerapi.FindingMarker("f-closed", "suggestion"), "dirigent[bot]", "Bot", "thread-closed", true)
	fixture.Add("thread", "note-closed", "Not needed", "reviewer", "User", "thread-closed", false)
	fixture.Resolve("thread-closed")
	fixture.Add("thread", "human-root", "Rename this", "reviewer", "User", "thread-human", false)
	fixture.Add("thread", "human-reply", "Or keep it", "other", "User", "thread-human", false)
	server := httptest.NewServer(fixture)
	defer server.Close()
	observer, _ := NewObserver(server.URL, "read-only")
	target := workerapi.ResourceTarget{Kind: "pull_request", Repository: "acme/first", Number: pointer(int64(91))}
	read := func() map[string]Feedback {
		t.Helper()
		feedback, err := observer.FeedbackContext(context.Background(), target, nil)
		if err != nil {
			t.Fatal(err)
		}
		items := map[string]Feedback{}
		for _, item := range feedback.Items {
			items[item.ID] = item
		}
		return items
	}
	items := read()
	if open := items["finding-open"]; !open.CanRespond || len(open.Direction) != 1 || open.Direction[0] != items["direct-open"].Target || items["direct-open"].CanRespond {
		t.Fatalf("human reply is not direction for its open finding: %+v %+v", open, items["direct-open"])
	}
	if closed := items["finding-closed"]; closed.CanRespond || len(closed.Direction) != 0 || items["note-closed"].CanRespond {
		t.Fatalf("resolved finding thread is not closed: %+v %+v", closed, items["note-closed"])
	}
	if !items["human-root"].CanRespond || !items["human-reply"].CanRespond {
		t.Fatal("human thread Dirigent did not open is no longer answerable")
	}

	// Editing the direction before Dirigent answers directs the finding anew.
	considered := func() string {
		t.Helper()
		feedback, err := observer.FeedbackContext(context.Background(), target, nil)
		if err != nil {
			t.Fatal(err)
		}
		return feedback.Considered()
	}
	before, previous := considered(), items["direct-open"].Target
	fixture.EditAt("direct-open", "Skip this one, it is covered elsewhere", time.Date(2026, 9, 22, 0, 0, 2, 0, time.UTC))
	items = read()
	if open := items["finding-open"]; len(open.Direction) != 1 || open.Direction[0] != items["direct-open"].Target || open.Direction[0] == previous || items["direct-open"].CanRespond {
		t.Fatalf("edited direction is not the finding's new direction: %+v %+v", open, items["direct-open"])
	}
	if considered() == before {
		t.Fatal("edited direction did not make the pull request due for care")
	}

	// A reply made after Dirigent answered the finding is ordinary feedback.
	fixture.Add("thread", "answer-open", "Declined as directed\n\n"+workerapi.FeedbackMarker("reply", items["finding-open"].Target), "dirigent[bot]", "Bot", "thread-open", true)
	fixture.Add("thread", "after-answer", "Thanks", "reviewer", "User", "thread-open", false)
	items = read()
	if open := items["finding-open"]; !open.Responded || len(open.Direction) != 1 || items["direct-open"].CanRespond || !items["after-answer"].CanRespond {
		t.Fatalf("answered finding: %+v after=%+v", open, items["after-answer"])
	}

	// Editing the direction after Dirigent answered makes it ordinary feedback.
	fixture.Edit("direct-open", "Actually, please do fix it")
	items = read()
	if open := items["finding-open"]; len(open.Direction) != 0 || !items["direct-open"].CanRespond {
		t.Fatalf("direction edited after the answer is not ordinary feedback: %+v %+v", open, items["direct-open"])
	}
}
