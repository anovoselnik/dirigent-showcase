package testenv

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// FeedbackServer models the external GitHub feedback API for adapter and journey
// tests. Selection, reporting, reply identity and recovery use production code.
type FeedbackServer struct {
	mu              sync.Mutex
	Items           []map[string]any
	Threads         []map[string]any
	PageSize        int
	LoseNextReply   bool
	RejectNextReply bool
	Replies         int
	BeforeReply     func()
	// RejectNextResolve fails the next thread resolution before it applies;
	// Resolutions counts the ones that applied.
	RejectNextResolve bool
	Resolutions       int
	// Unresolutions counts the threads unresolved through the API;
	// LoseNextUnresolve applies the next one and then fails its response.
	Unresolutions     int
	LoseNextUnresolve bool
	// Reviews counts the reviews published through the API; LoseNextReview
	// applies the next one and then fails its response.
	Reviews        int
	LoseNextReview bool
	ReviewRequests []map[string]any
}

// Review is one review on the pull request with the bodies of the threads
// it opened.
type Review struct {
	Body, Event, Commit string
	Threads             []ReviewThread
}

type ReviewThread struct {
	ID, Path, Body string
	Line           int
}

// PublishedReviews returns the reviews Dirigent authored, oldest first.
func (f *FeedbackServer) PublishedReviews() []Review {
	f.mu.Lock()
	defer f.mu.Unlock()
	reviews := []Review{}
	for _, item := range f.Items {
		if item["source"] != "reviews" || item["viewerDidAuthor"] != true {
			continue
		}
		review := Review{Body: item["body"].(string)}
		review.Event, _ = item["event"].(string)
		if commit, ok := item["commit"].(map[string]any); ok {
			review.Commit, _ = commit["oid"].(string)
		}
		for _, comment := range f.Items {
			if comment["review"] == item["id"] {
				line, _ := comment["line"].(int)
				review.Threads = append(review.Threads, ReviewThread{ID: comment["thread"].(string), Path: comment["path"].(string), Body: comment["body"].(string), Line: line})
			}
		}
		reviews = append(reviews, review)
	}
	return reviews
}

// publishReview applies a pull request review the way GitHub's create
// review endpoint does: one review plus a thread per inline comment.
func (f *FeedbackServer) publishReview(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Commit   string `json:"commit_id"`
		Event    string `json:"event"`
		Body     string `json:"body"`
		Comments []struct {
			Path string `json:"path"`
			Line int    `json:"line"`
			Side string `json:"side"`
			Body string `json:"body"`
		} `json:"comments"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Event == "" {
		http.Error(w, "invalid review", 422)
		return
	}
	f.ReviewRequests = append(f.ReviewRequests, map[string]any{"commit_id": request.Commit, "event": request.Event})
	f.Reviews++
	id := fmt.Sprintf("review-%d", f.Reviews)
	url := "https://github.com/acme/first/pull/91#" + id
	now := time.Date(2026, 9, 22, 0, 0, len(f.Items), 0, time.UTC).Format(time.RFC3339)
	author := map[string]any{"login": "dirigent[bot]", "__typename": "Bot"}
	f.Items = append(f.Items, map[string]any{"id": id, "body": request.Body, "url": url, "createdAt": now, "updatedAt": now, "viewerDidAuthor": true, "author": author, "source": "reviews", "thread": "", "event": request.Event, "commit": map[string]any{"oid": request.Commit}})
	for i, comment := range request.Comments {
		if comment.Side != "RIGHT" || comment.Line < 1 || comment.Path == "" {
			http.Error(w, "invalid review comment", 422)
			return
		}
		thread := fmt.Sprintf("%s-thread-%d", id, i+1)
		f.Threads = append(f.Threads, map[string]any{"id": thread, "path": comment.Path, "isResolved": false})
		f.Items = append(f.Items, map[string]any{"id": fmt.Sprintf("%s-comment-%d", id, i+1), "body": comment.Body, "url": url + "-" + strconv.Itoa(i+1), "createdAt": now, "updatedAt": now, "viewerDidAuthor": true, "author": author, "source": "thread", "thread": thread, "review": id, "path": comment.Path, "line": comment.Line})
	}
	if f.LoseNextReview {
		f.LoseNextReview = false
		http.Error(w, "accepted response lost", 502)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"id": f.Reviews, "html_url": url})
}

// Resolve resolves a review thread as a human would.
func (f *FeedbackServer) Resolve(thread string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.Threads {
		if t["id"] == thread {
			t["isResolved"] = true
		}
	}
}

// ThreadResolved reports whether a review thread is resolved.
func (f *FeedbackServer) ThreadResolved(thread string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.Threads {
		if t["id"] == thread {
			return t["isResolved"] == true
		}
	}
	return false
}

// ThreadReplies returns the worker's replies in a review thread, after its root.
func (f *FeedbackServer) ThreadReplies(thread string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	bodies := []string{}
	root := true
	for _, item := range f.Items {
		if item["thread"] != thread {
			continue
		}
		if !root && item["viewerDidAuthor"] == true {
			bodies = append(bodies, item["body"].(string))
		}
		root = false
	}
	return bodies
}

func (f *FeedbackServer) Add(source, id, body, actor, kind, thread string, own bool) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	url := "https://github.com/acme/first/pull/91#" + id
	item := map[string]any{"id": id, "body": body, "url": url, "createdAt": time.Date(2026, 9, 22, 0, 0, len(f.Items), 0, time.UTC).Format(time.RFC3339), "updatedAt": "2026-09-22T00:00:00Z", "viewerDidAuthor": own, "author": map[string]any{"login": actor, "__typename": kind}, "source": source, "thread": thread}
	f.Items = append(f.Items, item)
	if thread != "" && !slices.ContainsFunc(f.Threads, func(t map[string]any) bool { return t["id"] == thread }) {
		f.Threads = append(f.Threads, map[string]any{"id": thread, "path": "feature.go", "isResolved": false})
	}
	return url
}
func (f *FeedbackServer) Edit(id, body string) {
	f.EditAt(id, body, time.Date(2026, 9, 22, 1, 0, 0, 0, time.UTC))
}

// EditAt changes an item's body as if it was edited at the given time.
func (f *FeedbackServer) EditAt(id, body string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, item := range f.Items {
		if item["id"] == id {
			item["body"] = body
			item["updatedAt"] = at.Format(time.RFC3339)
		}
	}
}
func (f *FeedbackServer) Bodies() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	bodies := []string{}
	for _, item := range f.Items {
		if item["viewerDidAuthor"] == true {
			bodies = append(bodies, item["body"].(string))
		}
	}
	return bodies
}
func (f *FeedbackServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reviews") {
		f.publishReview(w, r)
		return
	}
	var request struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
		Body      string         `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	page := func(nodes []map[string]any, cursor any) map[string]any {
		start, _ := strconv.Atoi(fmt.Sprint(cursor))
		size := f.PageSize
		if size == 0 {
			size = 100
		}
		end := min(start+size, len(nodes))
		if start < 0 || start > len(nodes) {
			start = len(nodes)
			end = start
		}
		return map[string]any{"nodes": nodes[start:end], "pageInfo": map[string]any{"hasNextPage": end < len(nodes), "endCursor": strconv.Itoa(end)}}
	}
	if strings.Contains(request.Query, "unresolveReviewThread(") {
		id := request.Variables["id"]
		for _, thread := range f.Threads {
			if thread["id"] == id {
				thread["isResolved"] = false
				f.Unresolutions++
				if f.LoseNextUnresolve {
					f.LoseNextUnresolve = false
					http.Error(w, "accepted response lost", 502)
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"unresolveReviewThread": map[string]any{"thread": map[string]any{"id": id, "isResolved": false}}}})
				return
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"message": "unknown thread"}}})
		return
	}
	if strings.Contains(request.Query, "resolveReviewThread(") {
		if f.RejectNextResolve {
			f.RejectNextResolve = false
			http.Error(w, "rejected", 502)
			return
		}
		id := request.Variables["id"]
		for _, thread := range f.Threads {
			if thread["id"] == id {
				thread["isResolved"] = true
				f.Resolutions++
				json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"resolveReviewThread": map[string]any{"thread": map[string]any{"id": id, "isResolved": true}}}})
				return
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"message": "unknown thread"}}})
		return
	}
	if request.Body != "" || strings.Contains(request.Query, "mutation(") {
		if f.BeforeReply != nil {
			f.BeforeReply()
		}
		if f.RejectNextReply {
			f.RejectNextReply = false
			http.Error(w, "rejected", 502)
			return
		}
		body := request.Body
		thread := ""
		if body == "" {
			body, _ = request.Variables["body"].(string)
			thread, _ = request.Variables["thread"].(string)
		}
		f.Replies++
		id := fmt.Sprintf("reply-%d", f.Replies)
		url := "https://github.com/acme/first/pull/91#" + id
		source := "comments"
		if thread != "" {
			source = "thread"
		}
		f.Items = append(f.Items, map[string]any{"id": id, "body": body, "url": url, "createdAt": time.Date(2026, 9, 22, 0, 0, len(f.Items), 0, time.UTC).Format(time.RFC3339), "updatedAt": "2026-09-22T00:00:00Z", "viewerDidAuthor": true, "author": map[string]any{"login": "dirigent[bot]", "__typename": "Bot"}, "source": source, "thread": thread})
		if f.LoseNextReply {
			f.LoseNextReply = false
			http.Error(w, "accepted response lost", 502)
			return
		}
		if thread != "" {
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"addPullRequestReviewThreadReply": map[string]any{"comment": map[string]any{"url": url}}}})
		} else {
			json.NewEncoder(w).Encode(map[string]any{"html_url": url})
		}
		return
	}
	nodes := []map[string]any{}
	source := "comments"
	if strings.Contains(request.Query, "feedback:reviews") {
		source = "reviews"
	}
	if strings.Contains(request.Query, "... on PullRequestReviewThread") {
		for _, item := range f.Items {
			if item["thread"] == request.Variables["id"] {
				nodes = append(nodes, item)
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"node": map[string]any{"comments": page(nodes, request.Variables["cursor"])}}})
		return
	}
	if strings.Contains(request.Query, "reviewThreads(") {
		for _, thread := range f.Threads {
			comments := []map[string]any{}
			for _, item := range f.Items {
				if item["thread"] == thread["id"] {
					comments = append(comments, item)
				}
			}
			nodes = append(nodes, map[string]any{"id": thread["id"], "path": thread["path"], "isResolved": thread["isResolved"], "comments": page(comments, nil)})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"reviewThreads": page(nodes, request.Variables["cursor"])}}}})
		return
	}
	for _, item := range f.Items {
		if item["source"] == source {
			nodes = append(nodes, item)
		}
	}
	json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"feedback": page(nodes, request.Variables["cursor"])}}}})
}
