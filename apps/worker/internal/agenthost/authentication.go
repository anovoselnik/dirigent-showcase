package agenthost

import (
	"io"
	"os"
	"path/filepath"
)

// LoginFile is the provider's own sign-in file in the developer's
// configuration directory: CLAUDE_CONFIG_DIR or CODEX_HOME when environment
// sets it, otherwise the provider's default under HOME. A turn uses this file
// in place, so a token the CLI refreshes persists for later turns and for the
// developer's own sessions. Claude Code on macOS keeps its login in the
// keychain instead, and the file may not exist.
func LoginFile(provider string, environment []string) string {
	directory, name := environmentValue(environment, "CODEX_HOME"), "auth.json"
	fallback := ".codex"
	if provider == "claude" {
		directory, name, fallback = environmentValue(environment, "CLAUDE_CONFIG_DIR"), ".credentials.json", ".claude"
	}
	if directory == "" {
		home := environmentValue(environment, "HOME")
		if home == "" {
			return ""
		}
		directory = filepath.Join(home, fallback)
	}
	return filepath.Join(directory, name)
}

// LoginSecrets returns the token values in a provider login file, or none
// when it cannot be read. Agent turns run with the developer's home, so the
// journal redacts these wherever they appear.
func LoginSecrets(path string) []string {
	if path == "" {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(file, 64<<10))
	if err != nil {
		return nil
	}
	return authenticationSecrets(data)
}
