// Package releases owns signed, immutable user installations. It never mutates a
// running engine or repository; projection compatibility is handled on next start.
package releases

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"golang.org/x/sys/unix"
)

type Artifact struct {
	Platform string `json:"platform"`
	Name     string `json:"name"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
}
type Manifest struct {
	Schema     int        `json:"schema"`
	Version    string     `json:"version"`
	Channel    string     `json:"channel"`
	Revision   string     `json:"revision"`
	Projection int        `json:"projection"`
	Artifacts  []Artifact `json:"artifacts"`
}
type Manager struct {
	Root      string
	PublicKey *ecdsa.PublicKey
	Platform  string
	Now       func() time.Time
	// Smoke must execute the staged binary's compatibility command against Rails.
	Smoke func(context.Context, string, Manifest) error
}
type Fetch func(context.Context, Artifact) ([]byte, error)
type activation struct {
	Current  string `json:"current"`
	Previous string `json:"previous"`
}

var versionPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-preview\.[0-9]+)?$`)
var digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var revisionPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)

func Verify(data, sig []byte, key *ecdsa.PublicKey, platform string) (Manifest, Artifact, error) {
	var m Manifest
	reject := func() (Manifest, Artifact, error) {
		return Manifest{}, Artifact{}, errors.New("invalid release signature, manifest, or platform")
	}
	digest := sha256.Sum256(data)
	if len(data) > 65536 || key == nil || key.Curve != elliptic.P256() || !ecdsa.VerifyASN1(key, digest[:], sig) {
		return reject()
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&m) != nil || decoder.Decode(new(any)) != io.EOF {
		return reject()
	}
	if m.Schema != 1 || !versionPattern.MatchString(m.Version) || !revisionPattern.MatchString(m.Revision) || m.Projection < 1 || (m.Channel != "preview" && m.Channel != "stable") || (m.Channel == "preview") != bytes.Contains([]byte(m.Version), []byte("-preview.")) || len(m.Artifacts) < 1 || len(m.Artifacts) > 4 {
		return reject()
	}
	var selected Artifact
	seen := map[string]bool{}
	for _, a := range m.Artifacts {
		if (a.Platform != "linux-amd64" && a.Platform != "linux-arm64" && a.Platform != "darwin-amd64" && a.Platform != "darwin-arm64") || seen[a.Platform] || a.Name != "dirigent-"+a.Platform || !digestPattern.MatchString(a.SHA256) || a.Size < 1 || a.Size > 128<<20 {
			return reject()
		}
		seen[a.Platform] = true
		if a.Platform == platform {
			selected = a
		}
	}
	if selected.Name == "" {
		return reject()
	}
	return m, selected, nil
}

func (m Manager) lock() (func(), error) {
	if !filepath.IsAbs(m.Root) {
		return nil, errors.New("installation root must be absolute")
	}
	if err := privateDirectory(m.Root); err != nil {
		return nil, err
	}
	info, err := os.Lstat(m.Root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("installation root must be a real directory")
	}
	fd, err := unix.Open(filepath.Join(m.Root, "update.lock"), unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		unix.Close(fd)
		return nil, errors.New("another release operation is in progress")
	}
	return func() { unix.Flock(fd, unix.LOCK_UN); unix.Close(fd) }, nil
}
func (m Manager) readActivation() (activation, error) {
	var a activation
	data, err := os.ReadFile(filepath.Join(m.Root, "current/state.json"))
	if err != nil {
		return a, err
	}
	if json.Unmarshal(data, &a) != nil || !versionPattern.MatchString(a.Current) || (a.Previous != "" && !versionPattern.MatchString(a.Previous)) {
		return a, errors.New("invalid activation record")
	}
	return a, nil
}
func (m Manager) Current() (Manifest, error) {
	a, err := m.readActivation()
	if err != nil {
		return Manifest{}, err
	}
	manifest, _, err := m.installed(a.Current)
	return manifest, err
}
func (m Manager) installed(version string) (Manifest, Artifact, error) {
	if !versionPattern.MatchString(version) {
		return Manifest{}, Artifact{}, errors.New("invalid installed version")
	}
	dir := filepath.Join(m.Root, "versions", version)
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return Manifest{}, Artifact{}, err
	}
	sig, err := os.ReadFile(filepath.Join(dir, "manifest.sig"))
	if err != nil {
		return Manifest{}, Artifact{}, err
	}
	manifest, artifact, err := Verify(data, sig, m.PublicKey, m.Platform)
	if err != nil {
		return manifest, artifact, err
	}
	if manifest.Version != version {
		return Manifest{}, Artifact{}, errors.New("installed manifest version mismatch")
	}
	binary, err := os.ReadFile(filepath.Join(dir, "dirigent"))
	if err != nil {
		return manifest, artifact, err
	}
	return manifest, artifact, verifyBinary(binary, artifact)
}
func verifyBinary(binary []byte, a Artifact) error {
	sum := sha256.Sum256(binary)
	if int64(len(binary)) != a.Size || hex.EncodeToString(sum[:]) != a.SHA256 {
		return errors.New("release checksum or size mismatch")
	}
	return nil
}
func (m Manager) Install(ctx context.Context, data, sig []byte, fetch Fetch) error {
	manifest, artifact, err := Verify(data, sig, m.PublicKey, m.Platform)
	if err != nil {
		return err
	}
	unlock, err := m.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if m.Smoke == nil {
		return errors.New("Rails compatibility smoke test is required")
	}
	previous, err := m.readActivation()
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	versions := filepath.Join(m.Root, "versions")
	if err := privateDirectory(versions); err != nil {
		return err
	}
	destination := filepath.Join(versions, manifest.Version)
	if _, err := os.Lstat(destination); os.IsNotExist(err) {
		binary, err := fetch(ctx, artifact)
		if err != nil {
			return err
		}
		if err = verifyBinary(binary, artifact); err != nil {
			return err
		}
		stage, err := os.MkdirTemp(versions, ".stage-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stage)
		for _, f := range []struct {
			name string
			data []byte
			mode os.FileMode
		}{{"dirigent", binary, 0500}, {"manifest.json", data, 0400}, {"manifest.sig", sig, 0400}} {
			if err := writeFile(filepath.Join(stage, f.name), f.data, f.mode); err != nil {
				return err
			}
		}
		if err := m.Smoke(ctx, filepath.Join(stage, "dirigent"), manifest); err != nil {
			return fmt.Errorf("release compatibility check: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := syncDir(stage); err != nil {
			return err
		}
		if err := os.Rename(stage, destination); err != nil {
			return err
		}
		if err := syncDir(versions); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else {
		installed, _, err := m.installed(manifest.Version)
		if err != nil {
			return err
		}
		existing, err := os.ReadFile(filepath.Join(destination, "manifest.json"))
		if err != nil {
			return err
		}
		if !bytes.Equal(existing, data) {
			return errors.New("immutable release version has changed")
		}
		if err := m.Smoke(ctx, filepath.Join(destination, "dirigent"), installed); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if previous.Current == manifest.Version {
		return nil
	}
	return m.activate(activation{Current: manifest.Version, Previous: previous.Current})
}
func (m Manager) Rollback(ctx context.Context) error {
	unlock, err := m.lock()
	if err != nil {
		return err
	}
	defer unlock()
	a, err := m.readActivation()
	if err != nil {
		return err
	}
	if a.Previous == "" {
		return errors.New("no retained rollback version")
	}
	manifest, _, err := m.installed(a.Previous)
	if err != nil {
		return err
	}
	if m.Smoke == nil {
		return errors.New("Rails compatibility smoke test is required")
	}
	if err := m.Smoke(ctx, filepath.Join(m.Root, "versions", a.Previous, "dirigent"), manifest); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.activate(activation{Current: a.Previous, Previous: a.Current})
}
func (m Manager) activate(a activation) error {
	dir := filepath.Join(m.Root, "activations")
	if err := privateDirectory(dir); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(dir, "activation-")
	if err != nil {
		return err
	}
	// One pointer commits binary selection and rollback metadata together.
	data, _ := json.Marshal(a)
	if err := writeFile(filepath.Join(stage, "state.json"), data, 0400); err != nil {
		return err
	}
	if err := os.Symlink(filepath.Join("../../versions", a.Current, "dirigent"), filepath.Join(stage, "dirigent")); err != nil {
		return err
	}
	if err := syncDir(stage); err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	next := filepath.Join(m.Root, "current.next")
	if err := os.Remove(next); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Symlink(filepath.Join("activations", filepath.Base(stage)), next); err != nil {
		return err
	}
	if err := os.Rename(next, filepath.Join(m.Root, "current")); err != nil {
		return err
	}
	return syncDir(m.Root)
}
func writeFile(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	syncErr := f.Sync()
	closeErr := f.Close()
	return errors.Join(writeErr, syncErr, closeErr)
}
func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func privateDirectory(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("release directory must not be a symlink")
	}
	return os.Chmod(path, 0700)
}
