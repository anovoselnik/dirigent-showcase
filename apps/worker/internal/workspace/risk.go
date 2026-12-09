package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// RiskTierInputs are the facts a Risk tier classification reads from Git.
type RiskTierInputs struct {
	// MapCommit is the target branch's head the map was read from.
	MapCommit    string
	Map          []byte
	MapPresent   bool
	Paths        []string
	ChangedLines int64
}

// RiskTierInputs reads the Risk tier map at mapPath from the head of the
// target branch as last fetched from origin, never from the pull request or
// the developer's checkout, and the paths and changed lines of the Reviewed
// change against base. Renames are split into a deletion and an addition,
// so both paths count.
func (lease *Lease) RiskTierInputs(ctx context.Context, base, targetBranch, mapPath string) (RiskTierInputs, error) {
	var inputs RiskTierInputs
	path := lease.Path()
	if _, err := git(ctx, path, "check-ref-format", "refs/heads/"+targetBranch); err != nil || targetBranch == "" {
		return inputs, errors.New("invalid target branch")
	}
	commit, err := git(ctx, path, "rev-parse", "--verify", "--end-of-options", remoteNamespace+targetBranch+"^{commit}")
	if err != nil {
		return inputs, fmt.Errorf("target branch %s was not fetched: %w", targetBranch, err)
	}
	inputs.MapCommit = commit
	entry, err := git(ctx, path, "ls-tree", "--format=%(objecttype) %(objectname)", commit, "--", mapPath)
	if err != nil {
		return inputs, err
	}
	if kind, object, ok := strings.Cut(entry, " "); ok && kind == "blob" {
		var content bytes.Buffer
		if err := gitOutput(ctx, path, &content, "cat-file", "blob", object); err != nil {
			return inputs, err
		}
		inputs.Map, inputs.MapPresent = content.Bytes(), true
	}
	mergeBase, err := git(ctx, path, "merge-base", base, "HEAD")
	if err != nil {
		return inputs, err
	}
	var numstat bytes.Buffer
	if err := gitOutput(ctx, path, &numstat, "diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", mergeBase, "HEAD"); err != nil {
		return inputs, err
	}
	for _, record := range strings.Split(numstat.String(), "\x00") {
		if record == "" {
			continue
		}
		fields := strings.SplitN(record, "\t", 3)
		if len(fields) != 3 {
			return inputs, fmt.Errorf("unexpected diff record %q", record)
		}
		// A binary file has no line counts; its path still counts.
		for _, count := range fields[:2] {
			if count == "-" {
				continue
			}
			lines, err := strconv.ParseInt(count, 10, 64)
			if err != nil {
				return inputs, fmt.Errorf("unexpected diff line count %q", count)
			}
			inputs.ChangedLines += lines
		}
		inputs.Paths = append(inputs.Paths, fields[2])
	}
	return inputs, nil
}
