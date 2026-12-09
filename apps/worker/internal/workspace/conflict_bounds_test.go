package workspace

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
)

func TestConflictReadsAreBoundedBeforeLoadingContent(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GIT_DIR", t.TempDir())
	t.Setenv("GIT_INDEX_FILE", filepath.Join(t.TempDir(), "index"))
	t.Setenv("GIT_OBJECT_DIRECTORY", t.TempDir())
	run := func(input string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = testenv.GitEnv()
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("", "init")
	small := run("  small\n", "hash-object", "-w", "--stdin")
	large := run(strings.Repeat("x", 1<<20), "hash-object", "-w", "--stdin")
	var blob conflictBlob
	if err := gitOutput(context.Background(), root, &blob, "cat-file", "blob", large); err == nil || !blob.exceeded {
		t.Fatalf("large blob not rejected during read: %v", err)
	}
	if blob.Len() > 128<<10 {
		t.Fatalf("buffer exceeded limit: %d", blob.Len())
	}
	var exact conflictBlob
	if err := gitOutput(context.Background(), root, &exact, "cat-file", "blob", small); err != nil || exact.String() != "  small\n" {
		t.Fatalf("content not preserved: %q %v", exact.String(), err)
	}
	var entries strings.Builder
	for i := 0; i < 21; i++ {
		oid := small
		if i == 20 {
			oid = strings.Repeat("f", 40)
		} // Must reject the path before reading this missing object.
		fmt.Fprintf(&entries, "100644 %s 1\tfile%02d\n", oid, i)
	}
	run(entries.String(), "update-index", "--index-info")
	lease := &Lease{state: State{Path: root}}
	if _, err := lease.conflicts(context.Background()); err == nil || !strings.Contains(err.Error(), "too many conflicting files") {
		t.Fatalf("path cap did not precede blob read: %v", err)
	}
}
