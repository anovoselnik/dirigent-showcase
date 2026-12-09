// release-manifest is a CI-only signer, never part of the installed worker.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/anovoselnik/dirigent/apps/worker/internal/buildinfo"
	"github.com/anovoselnik/dirigent/apps/worker/internal/releases"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	if len(os.Args) != 4 {
		return errors.New("usage: release-manifest <version> <revision> <artifact-directory>")
	}
	keyDER, err := base64.StdEncoding.DecodeString(os.Getenv("DIRIGENT_RELEASE_SIGNING_KEY"))
	if err != nil {
		return errors.New("release signing key is not configured")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(keyDER)
	key, ok := parsed.(*ecdsa.PrivateKey)
	if err != nil || !ok || key.Curve != elliptic.P256() {
		return errors.New("release signing key must be a P-256 PKCS8 key")
	}
	public := &key.PublicKey
	publicDER, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		return err
	}
	if base64.StdEncoding.EncodeToString(publicDER) != os.Getenv("DIRIGENT_RELEASE_PUBLIC_KEY") {
		return errors.New("signing key does not match the pinned build public key")
	}
	channel := "stable"
	if strings.Contains(os.Args[1], "-preview.") {
		channel = "preview"
	}
	manifest := releases.Manifest{Schema: 1, Version: os.Args[1], Revision: os.Args[2], Channel: channel, Projection: buildinfo.Projection}
	dir := os.Args[3]
	checksums := ""
	for _, platform := range []string{"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64"} {
		name := "dirigent-" + platform
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		digest := hex.EncodeToString(sum[:])
		manifest.Artifacts = append(manifest.Artifacts, releases.Artifact{Platform: platform, Name: name, SHA256: digest, Size: int64(len(data))})
		checksums += digest + "  " + name + "\n"
		sig, err := sign(key, data)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name+".sig"), sig, 0644); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	sig, err := sign(key, data)
	if err != nil {
		return err
	}
	if _, _, err := releases.Verify(data, sig, public, "linux-amd64"); err != nil {
		return err
	}
	for name, data := range map[string][]byte{"manifest.json": data, "SHA256SUMS": []byte(checksums)} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0644); err != nil {
			return err
		}
		sig, err := sign(key, data)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name+".sig"), sig, 0644); err != nil {
			return err
		}
	}
	// Worker clients use manifest.sig; the extra per-file signatures bootstrap
	// verification before the native installer itself can be trusted to run.
	if err := os.Rename(filepath.Join(dir, "manifest.json.sig"), filepath.Join(dir, "manifest.sig")); err != nil {
		return err
	}
	installer, err := os.ReadFile("../../scripts/install.sh")
	if err != nil {
		return err
	}
	installer = []byte(strings.ReplaceAll(strings.ReplaceAll(string(installer), "@RELEASE_PUBLIC_KEY@", base64.StdEncoding.EncodeToString(publicDER)), "@RELEASE_VERSION@", manifest.Version))
	return os.WriteFile(filepath.Join(dir, "install.sh"), installer, 0755)
}

func sign(key *ecdsa.PrivateKey, data []byte) ([]byte, error) {
	digest := sha256.Sum256(data)
	return ecdsa.SignASN1(rand.Reader, key, digest[:])
}
