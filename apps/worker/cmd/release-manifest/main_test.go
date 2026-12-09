package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/releases"
)

func TestReleaseOutputVerifiesWithNativeAndBootstrapVerifiers(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pub := &key.PublicKey
	privateDER, _ := x509.MarshalPKCS8PrivateKey(key)
	publicDER, _ := x509.MarshalPKIXPublicKey(pub)
	t.Setenv("DIRIGENT_RELEASE_SIGNING_KEY", base64.StdEncoding.EncodeToString(privateDER))
	t.Setenv("DIRIGENT_RELEASE_PUBLIC_KEY", base64.StdEncoding.EncodeToString(publicDER))
	dir := t.TempDir()
	for _, platform := range []string{"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64"} {
		if err := os.WriteFile(filepath.Join(dir, "dirigent-"+platform), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$BOOTSTRAP_ARGS\"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	original := os.Args
	os.Args = []string{"release-manifest", "v0.1.0-preview.1", strings.Repeat("a", 40), dir}
	defer func() { os.Args = original }()
	// The signer is launched from apps/worker by release CI.
	t.Chdir("../..")
	if err := run(); err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	sig, err := os.ReadFile(filepath.Join(dir, "manifest.sig"))
	if err != nil {
		t.Fatal(err)
	}
	for _, platform := range []string{"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64"} {
		if _, _, err := releases.Verify(manifest, sig, pub, platform); err != nil {
			t.Fatal(err)
		}
	}
	installer, err := os.ReadFile(filepath.Join(dir, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(installer), "@RELEASE_") || !strings.Contains(string(installer), base64.StdEncoding.EncodeToString(publicDER)) {
		t.Fatal("installer key/tag not pinned")
	}
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("OpenSSL bootstrap verification unavailable")
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, "public.pem")
	os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0600)
	for _, name := range []string{"dirigent-linux-amd64", "SHA256SUMS"} {
		cmd := exec.Command("openssl", "dgst", "-sha256", "-verify", keyPath, "-signature", filepath.Join(dir, name+".sig"), filepath.Join(dir, name))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("bootstrap signature: %v %s", err, out)
		}
	}
	// Exercise the actual generated bootstrap with only transport replaced. It
	// must verify before executing; native installation is tested through Manager.
	fakeBin := t.TempDir()
	curl := `#!/bin/sh
set -eu
remote=""
out=""
while [ "$#" -gt 0 ]; do
 case "$1" in https://*) remote="$1";; -o) shift; out="$1";; esac
 shift
done
cp "$BOOTSTRAP_ARTIFACTS/${remote##*/}" "$out"
`
	if err := os.WriteFile(filepath.Join(fakeBin, "curl"), []byte(curl), 0700); err != nil {
		t.Fatal(err)
	}
	argsPath := filepath.Join(t.TempDir(), "args")
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BOOTSTRAP_ARTIFACTS", dir)
	t.Setenv("BOOTSTRAP_ARGS", argsPath)
	bootstrap := func() ([]byte, error) {
		return exec.Command("sh", filepath.Join(dir, "install.sh"), "--api-origin", "https://rails.example", "--project-id", "59").CombinedOutput()
	}
	if out, err := bootstrap(); err != nil {
		t.Fatalf("bootstrap: %v %s", err, out)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil || !strings.Contains(string(args), "install\n--version\nv0.1.0-preview.1\n") {
		t.Fatalf("bootstrap args: %s %v", args, err)
	}
	os.Remove(argsPath)
	artifact := filepath.Join(dir, "dirigent-"+runtime.GOOS+"-"+runtime.GOARCH)
	if err := os.WriteFile(artifact, []byte("#!/bin/sh\nexit 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := bootstrap(); err == nil {
		t.Fatalf("executed tampered bootstrap: %s", out)
	}
	if _, err := os.Stat(argsPath); !os.IsNotExist(err) {
		t.Fatal("tampered binary executed")
	}
	t.Setenv("DIRIGENT_RELEASE_PUBLIC_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err := run(); err == nil {
		t.Fatal("accepted mismatched build and signing keys")
	}
}
