package agenthost

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// maximumCompanionInstructions bounds the instruction file a turn adds to its
// prompt, matching the size Codex loads from AGENTS.md by default.
const maximumCompanionInstructions = 32 << 10

// companionInstructions returns the project instruction file the provider
// does not load itself, as prompt text, or "" when there is none.
//
// Each provider loads its own file from the repository: Claude Code reads
// CLAUDE.md and .claude/CLAUDE.md, and AGENTS.md only where it finds neither;
// Codex reads AGENTS.md, and CLAUDE.md where a directory has none. A
// repository with both at its root would therefore give each provider only one
// of them. The other is added to the prompt, unless it matches a loaded file or
// Claude already imports it.
func companionInstructions(provider, workspace string) string {
	natives, companion := []string{"CLAUDE.md", filepath.Join(".claude", "CLAUDE.md")}, "AGENTS.md"
	if provider == "codex" {
		natives, companion = []string{"AGENTS.md"}, "CLAUDE.md"
	}
	added, addedTruncated, ok := readInstructions(filepath.Join(workspace, companion))
	if !ok || len(bytes.TrimSpace(added)) == 0 {
		return ""
	}
	native := ""
	for _, name := range natives {
		loaded, loadedTruncated, ok := readInstructions(filepath.Join(workspace, name))
		if !ok {
			continue
		}
		if native == "" {
			native = name
		}
		if !loadedTruncated && !addedTruncated && bytes.Equal(bytes.TrimSpace(added), bytes.TrimSpace(loaded)) {
			return ""
		}
		// Claude resolves an import relative to the file that holds it.
		target, _ := filepath.Rel(filepath.Dir(name), companion)
		if provider == "claude" && imports(loaded, filepath.ToSlash(target)) {
			return ""
		}
	}
	if native == "" {
		return ""
	}
	text := strings.TrimSpace(string(added))
	if addedTruncated {
		text = strings.ToValidUTF8(text, "") + "\n\n[" + companion + " is longer than this excerpt; read the file for the rest.]"
	}
	return "\n\nThe repository's " + companion + " also holds project instructions. Follow them together with " + native + ":\n\n<" + companion + ">\n" + text + "\n</" + companion + ">"
}

// imports reports whether Claude memory text imports name, a path relative to
// that file, with an @ reference outside code blocks and code spans.
func imports(memory []byte, name string) bool {
	fenced := false
	for _, line := range strings.Split(string(memory), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		parts := strings.Split(line, "`")
		for i := 0; i < len(parts); i += 2 {
			for _, field := range strings.Fields(parts[i]) {
				if field == "@"+name || field == "@./"+name {
					return true
				}
			}
		}
	}
	return false
}

// readInstructions reads at most maximumCompanionInstructions bytes of a
// regular file and reports whether more remained.
func readInstructions(path string) ([]byte, bool, bool) {
	file, err := os.Open(path)
	if err != nil {
		return nil, false, false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, false, false
	}
	data, err := io.ReadAll(io.LimitReader(file, maximumCompanionInstructions+1))
	if err != nil {
		return nil, false, false
	}
	if len(data) > maximumCompanionInstructions {
		return data[:maximumCompanionInstructions], true, true
	}
	return data, false, true
}
