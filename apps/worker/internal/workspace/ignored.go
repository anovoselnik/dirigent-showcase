package workspace

import (
	"bytes"
	"context"
	"strings"
)

// preserveIgnored checks every tree a Git operation may check out. Git can
// overwrite ignored files without warning, including during a rebase replay.
func preserveIgnored(ctx context.Context, dir string, trees []string) error {
	var output bytes.Buffer
	if err := gitOutput(ctx, dir, &output, "ls-files", "--others", "--ignored", "--exclude-standard", "-z"); err != nil {
		return err
	}
	if output.Len() == 0 {
		return nil
	}
	ignored := make(map[string]bool)
	occupied := make(map[string]bool)
	for _, local := range strings.Split(strings.TrimSuffix(output.String(), "\x00"), "\x00") {
		ignored[local] = true
		for {
			occupied[local] = true
			parent := strings.LastIndexByte(local, '/')
			if parent < 0 {
				break
			}
			local = local[:parent]
		}
	}
	for _, tree := range trees {
		output.Reset()
		if err := gitOutput(ctx, dir, &output, "ls-tree", "-r", "--name-only", "-z", tree); err != nil {
			return err
		}
		for _, tracked := range strings.Split(output.String(), "\x00") {
			if tracked == "" {
				continue
			}
			if occupied[tracked] {
				return ErrPreserved
			}
			for parent := strings.LastIndexByte(tracked, '/'); parent >= 0; parent = strings.LastIndexByte(tracked, '/') {
				tracked = tracked[:parent]
				if ignored[tracked] {
					return ErrPreserved
				}
			}
		}
	}
	return nil
}
