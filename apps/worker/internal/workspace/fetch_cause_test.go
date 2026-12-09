package workspace

import (
	"strings"
	"testing"
)

// Git, curl and ssh messages for causes the fetch tests cannot reach locally.
func TestFetchCauseReadsGitSSHAndCurlMessages(t *testing.T) {
	for message, want := range map[string]FetchCause{
		"git@github.com: Permission denied (publickey).\nfatal: Could not read from remote repository.": FetchAuthentication,
		"Host key verification failed.\nfatal: Could not read from remote repository.":                  FetchHostKey,
		"@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@\n@    WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!     @\n@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@\nHost key for github.com has changed and you have requested strict checking.\nHost key verification failed.\nfatal: Could not read from remote repository.": FetchHostKey,
		"No ED25519 host key is known for github.com and you have requested strict checking.\nfatal: Could not read from remote repository.": FetchHostKey,
		"remote: Invalid username or token.\nfatal: Authentication failed for 'https://github.com/acme/private.git/'":                        FetchAuthentication,
		"ERROR: Repository not found.\nfatal: Could not read from remote repository.":                                                        FetchNotFound,
		"remote: Repository not found.\nfatal: repository 'https://github.com/acme/missing.git/' not found":                                  FetchNotFound,
		"ssh: Could not resolve hostname github.com: Temporary failure in name resolution":                                                   FetchNetwork,
		"fatal: unable to access 'https://github.com/acme/private.git/': Could not resolve host: github.com":                                 FetchNetwork,
		"ssh: connect to host github.com port 22: Connection timed out\nfatal: Could not read from remote repository.":                       FetchNetwork,
		"fatal: unable to access 'https://github.com/acme/private.git/': Failed to connect to github.com port 443":                           FetchNetwork,
		"fatal: protocol error: bad pack header": FetchOther,
	} {
		if got := fetchCause(message); got != want {
			t.Errorf("fetchCause(%q) = %s, want %s", message, got, want)
		}
	}
}

func TestFetchDetailKeepsGitsReasonWithoutCredentials(t *testing.T) {
	message := "error: unable to read askpass response from 'false'\nremote: Support for password authentication was removed.\nfatal: Authentication failed for 'https://x-access-token:ghs_secret@github.com/acme/private.git/'\n"
	if got := fetchDetail(message); got != "remote: Support for password authentication was removed.; fatal: Authentication failed for 'https://github.com/acme/private.git/'" {
		t.Fatalf("detail = %q", got)
	}
	if got := fetchDetail("fatal: Authentication failed for 'https://developer:it's-secret@example.test/private.git/'"); strings.Contains(got, "secret") {
		t.Fatalf("detail kept a password with an apostrophe: %q", got)
	}
}
