package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// UpdatePlan exists only within one disposable attempt. Retry budgets belong
// to the durable task; Git operation state is never resumed after interruption.
// The caller's context carries the time limit of the current attempt.
type UpdatePlan struct {
	ExpectedHead string
	BaseSHA      string
	BaseRef      string
	Strategy     string
	Policy       string
}
// Conflict names one bounded text conflict. The stage contents stay in the
// workspace: Base, Ours and Theirs are the Git blob IDs of index stages 1, 2
// and 3, empty when a side lacks the file. Every stage was checked to be text
// within the per-file limit.
type Conflict struct {
	Path   string `json:"path"`
	Base   string `json:"base_blob,omitempty"`
	Ours   string `json:"ours_blob,omitempty"`
	Theirs string `json:"theirs_blob,omitempty"`
}
type ConflictResolver func(context.Context, []Conflict) error

func (m *Manager) PrepareUpdate(ctx context.Context, request Request, plan UpdatePlan) (*Lease, error) {
	lease, err := m.Prepare(ctx, request)
	if err != nil {
		return nil, err
	}
	lease.update = &plan
	return lease, nil
}

// Update performs only local Git operations. The caller verifies the complete
// resulting tree and publishes through a separately authorized durable effect.
func (lease *Lease) Update(ctx context.Context, maxAttempts int, resolve ConflictResolver, activity func(string)) (string, error) {
	head, err := lease.applyUpdate(ctx, maxAttempts, resolve, activity)
	if err == nil {
		lease.mu.Lock()
		lease.head = head
		lease.mu.Unlock()
	}
	return head, err
}

func (lease *Lease) applyUpdate(ctx context.Context, maxAttempts int, resolve ConflictResolver, activity func(string)) (string, error) {
	if lease.lock == nil {
		return "", ErrPreserved
	}
	if lease.update == nil {
		return "", errors.New("branch update requires a fresh plan")
	}
	state := *lease.update
	lease.update = nil
	attempts := 0
	stop := func(reason string) (string, error) { return "", errors.New(reason) }
	sha := regexp.MustCompile(`^[a-f0-9]{40}$`)
	if !sha.MatchString(state.ExpectedHead) || !sha.MatchString(state.BaseSHA) || (state.Strategy != "merge" && state.Strategy != "rebase") {
		return "", ErrPreserved
	}
	run := func(args ...string) (string, error) {
		return git(ctx, lease.Path(), append([]string{"-c", "user.name=Dirigent", "-c", "user.email=dirigent@users.noreply.github.com", "-c", "core.editor=true", "-c", "commit.gpgSign=false"}, args...)...)
	}
	protectIgnored := func(continuation bool) error {
		trees := []string{state.BaseSHA}
		if state.Strategy == "rebase" {
			start := state.BaseSHA
			if continuation {
				current, err := run("rev-parse", "--verify", "REBASE_HEAD")
				if err != nil || !sha.MatchString(current) {
					return ErrPreserved
				}
				if _, err := run("merge-base", "--is-ancestor", current, state.ExpectedHead); err != nil {
					return ErrPreserved
				}
				// Merge topology is rejected before starting a rebase, so this
				// range contains exactly the stopped commit and pending replay.
				start = current + "^"
				trees = nil
			}
			// Intermediate commits may track a path removed by the final PR
			// head. Protect ignored files from those replayed trees too.
			commits, err := run("rev-list", start+".."+state.ExpectedHead)
			if err != nil {
				return err
			}
			trees = append(trees, strings.Fields(commits)...)
		}
		return preserveIgnored(ctx, lease.Path(), trees)
	}
	if err := ctx.Err(); err != nil {
		return "", errors.New("branch update time limit reached; unfinished workspace will be discarded")
	}
	if _, err := run("cat-file", "-e", state.BaseSHA+"^{commit}"); err != nil {
		return "", errors.New("pinned target commit is unavailable; refresh the workspace")
	}
	directory, err := run("rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	exists := func(name string) bool { _, err := os.Stat(filepath.Join(directory, name)); return err == nil }
	{
		head, err := run("rev-parse", "HEAD")
		if err != nil || head != state.ExpectedHead {
			return "", ErrPreserved
		}
		dirty, err := run("status", "--porcelain")
		if err != nil || dirty != "" {
			return "", ErrPreserved
		}
		if _, err := run("merge-base", "--is-ancestor", state.BaseSHA, "HEAD"); err == nil {
			return head, nil
		}
		if state.Strategy == "rebase" {
			merges, err := run("rev-list", "--merges", state.BaseSHA+".."+state.ExpectedHead)
			if err != nil || merges != "" {
				return "", errors.New("rebase of merge topology requires human resolution; no commits changed")
			}
		}
	}
	for {
		if activity != nil {
			activity("Updating branch using " + state.Strategy)
		}
		var opErr error
		if exists("MERGE_HEAD") || exists("rebase-merge") || exists("rebase-apply") {
			conflicts, err := lease.conflicts(ctx)
			if err != nil {
				return "", err
			}
			if len(conflicts) > 0 {
				if resolve == nil {
					return "", errors.New("merge/rebase conflicts require manual resolution on the PR branch")
				}
				if attempts >= maxAttempts {
					return "", errors.New("conflict resolution attempt budget exhausted; unfinished workspace will be discarded")
				}
				attempts++
				if activity != nil {
					activity(fmt.Sprintf("Resolving conflicts (attempt %d/%d)", attempts, maxAttempts))
				}
				// The resolver could stage or commit; only the working tree
				// of conflict paths is its to change.
				headBefore, err := run("rev-parse", "HEAD")
				if err != nil {
					return "", err
				}
				stagedBefore, err := run("diff", "--cached", "--name-only", "-z")
				if err != nil {
					return "", err
				}
				if err := resolve(ctx, conflicts); err != nil {
					return "", err
				}
				if headAfter, err := run("rev-parse", "HEAD"); err != nil || headAfter != headBefore {
					return "", errors.New("resolver moved HEAD; inspect the current PR")
				}
				if stagedAfter, err := run("diff", "--cached", "--name-only", "-z"); err != nil || stagedAfter != stagedBefore {
					return "", errors.New("resolver changed the index; the controller stages conflict resolutions")
				}
				// Only conflict paths may be edited by the resolver; staging and
				// continuation belong to the controller.
				allowed := map[string]bool{}
				for _, c := range conflicts {
					allowed[c.Path] = true
				}
				changed, err := run("diff", "--name-only", "-z")
				if err != nil {
					return "", err
				}
				for _, p := range strings.Split(changed, "\x00") {
					if p != "" && !allowed[p] {
						return "", errors.New("resolver changed an unrelated file; inspect the current PR")
					}
				}
				untracked, err := run("ls-files", "--others", "--exclude-standard")
				if err != nil || untracked != "" {
					return "", errors.New("resolver created unsupported untracked files")
				}
				for _, c := range conflicts {
					info, err := os.Lstat(filepath.Join(lease.Path(), c.Path))
					if err != nil || !info.Mode().IsRegular() {
						return "", errors.New("conflict resolution must retain regular text files")
					}
					data, err := os.ReadFile(filepath.Join(lease.Path(), c.Path))
					if err != nil {
						return "", errors.New("conflict deletion requires human review")
					}
					for _, marker := range []string{"<<<<<<<", "=======", ">>>>>>>"} {
						if strings.Contains(string(data), marker) {
							return "", errors.New("conflict markers remain; unfinished workspace will be discarded")
						}
					}
					if _, err := run("add", "--", c.Path); err != nil {
						return "", err
					}
				}
			}
			if exists("MERGE_HEAD") {
				_, opErr = run("commit", "--no-edit")
			} else {
				staged, err := run("diff", "--cached", "--name-only")
				if err != nil {
					return "", err
				}
				if staged == "" {
					return stop("Rebase stopped without a staged resolution; empty commits are never discarded. Inspect the current PR")
				}
				// Conflict resolution can introduce ignored files
				// after the initial guard, before later commits are replayed.
				if err := protectIgnored(true); err != nil {
					return "", err
				}
				_, opErr = run("rebase", "--continue")
			}
		} else {
			head, err := run("rev-parse", "HEAD")
			if err != nil {
				return "", err
			}
			if _, err := run("merge-base", "--is-ancestor", state.BaseSHA, head); err == nil {
				dirty, err := run("status", "--porcelain")
				if err != nil || dirty != "" {
					return "", ErrPreserved
				}
				return head, nil
			}
			if head != state.ExpectedHead {
				return "", ErrPreserved
			}
			if err := protectIgnored(false); err != nil {
				return "", err
			}
			if state.Strategy == "merge" {
				_, opErr = run("merge", "--no-edit", "--no-ff", "--no-overwrite-ignore", state.BaseSHA)
			} else {
				base, err := run("merge-base", state.ExpectedHead, state.BaseSHA)
				if err != nil {
					return "", err
				}
				_, opErr = run("rebase", "--reapply-cherry-picks", "--keep-empty", "--empty=stop", "--onto", state.BaseSHA, base)
			}
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if opErr != nil {
			conflicts, err := lease.conflicts(ctx)
			if err != nil {
				return "", err
			}
			if len(conflicts) == 0 {
				return stop("Git update stopped without supported text conflicts; inspect the current PR (commits are never skipped)")
			}
		}
	}
}

func (lease *Lease) conflicts(ctx context.Context) ([]Conflict, error) {
	entries, err := git(ctx, lease.Path(), "ls-files", "--unmerged", "-z")
	if err != nil {
		return nil, err
	}
	byPath := map[string]*Conflict{}
	var result []Conflict
	var paths []string
	for _, entry := range strings.Split(entries, "\x00") {
		if entry == "" {
			continue
		}
		header, path, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 3 || fields[0] != "100644" && fields[0] != "100755" || filepath.IsAbs(path) || filepath.Clean(path) != path || strings.HasPrefix(path, "../") {
			return nil, errors.New("unsupported conflict path or mode; human resolution required")
		}
		if byPath[path] == nil {
			if len(paths) == 20 {
				return nil, errors.New("too many conflicting files; human resolution required")
			}
			byPath[path] = &Conflict{Path: path}
			paths = append(paths, path)
		}
		var blob conflictBlob
		err := gitOutput(ctx, lease.Path(), &blob, "cat-file", "blob", fields[1])
		if blob.exceeded {
			return nil, errors.New("binary or oversized conflict requires human resolution")
		}
		if err != nil {
			return nil, err
		}
		if strings.ContainsRune(blob.String(), 0) {
			return nil, errors.New("binary or oversized conflict requires human resolution")
		}
		c := byPath[path]
		switch fields[2] {
		case "1":
			c.Base = fields[1]
		case "2":
			c.Ours = fields[1]
		case "3":
			c.Theirs = fields[1]
		}
	}
	for _, p := range paths {
		result = append(result, *byPath[p])
	}
	return result, nil
}

type conflictBlob struct {
	strings.Builder
	exceeded bool
}

func (b *conflictBlob) Write(data []byte) (int, error) {
	if len(data) > (128<<10)-b.Len() {
		b.exceeded = true
		return 0, errors.New("binary or oversized conflict requires human resolution")
	}
	return b.Builder.Write(data)
}
