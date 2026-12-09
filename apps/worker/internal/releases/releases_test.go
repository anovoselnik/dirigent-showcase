package releases_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/releases"
)

func TestVerifiedActivationAndRollback(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pub := &key.PublicKey
	root := testenv.TempDir(t)
	now := time.Now()
	smokeCalls := 0
	manager := releases.Manager{Root: root, PublicKey: pub, Platform: "linux-amd64", Now: func() time.Time { return now }, Smoke: func(ctx context.Context, path string, m releases.Manifest) error { smokeCalls++; return nil }}
	install := func(version string) error { return installFixture(t, manager, key, version) }
	if err := install("v0.1.0-preview.1"); err != nil {
		t.Fatal(err)
	}
	if err := install("v0.1.0-preview.2"); err != nil {
		t.Fatal(err)
	}
	active, err := manager.Current()
	if err != nil || active.Version != "v0.1.0-preview.2" {
		t.Fatalf("active=%+v %v", active, err)
	}
	if err := manager.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	active, _ = manager.Current()
	if active.Version != "v0.1.0-preview.1" {
		t.Fatal(active)
	}
	if smokeCalls != 3 {
		t.Fatal(smokeCalls)
	}
	if _, err := os.Stat(filepath.Join(root, "versions/v0.1.0-preview.2/dirigent")); err != nil {
		t.Fatal("previous binary discarded", err)
	}
}

func TestRejectsUntrustedOrWrongArtifactsBeforeSmoke(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pub := &key.PublicKey
	for _, kind := range []string{"signature", "platform", "checksum", "channel", "traversal"} {
		t.Run(kind, func(t *testing.T) {
			binary := []byte("binary")
			hash := sha256.Sum256(binary)
			m := releases.Manifest{Schema: 1, Version: "v0.1.0-preview.1", Channel: "preview", Revision: "0123456789012345678901234567890123456789", Projection: 1, Artifacts: []releases.Artifact{{Platform: "linux-amd64", Name: "dirigent-linux-amd64", SHA256: hex.EncodeToString(hash[:]), Size: int64(len(binary))}}}
			switch kind {
			case "platform":
				m.Artifacts[0].Platform = "darwin-arm64"
			case "checksum":
				m.Artifacts[0].SHA256 = strings.Repeat("0", 64)
			case "channel":
				m.Channel = "other"
			case "traversal":
				m.Version = "../../oops"
			}
			data, _ := json.Marshal(m)
			sig := signFixture(t, key, data)
			if kind == "signature" {
				sig[0] ^= 1
			}
			manager := releases.Manager{Root: testenv.TempDir(t), PublicKey: pub, Platform: "linux-amd64", Smoke: func(context.Context, string, releases.Manifest) error {
				t.Fatal("smoked rejected artifact")
				return nil
			}}
			err := manager.Install(context.Background(), data, sig, func(context.Context, releases.Artifact) ([]byte, error) { return binary, nil })
			if err == nil {
				t.Fatal("accepted invalid release")
			}
			if _, err := manager.Current(); err == nil {
				t.Fatal("activated invalid release")
			}
		})
	}
}

func TestFailedSmokeLeavesCurrentAndRollbackUntouched(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pub := &key.PublicKey
	manager := releases.Manager{Root: testenv.TempDir(t), PublicKey: pub, Platform: "linux-amd64", Smoke: func(context.Context, string, releases.Manifest) error { return nil }}
	install := func(version string) error { return installFixture(t, manager, key, version) }
	if err := install("v0.1.0-preview.1"); err != nil {
		t.Fatal(err)
	}
	if err := install("v0.1.0-preview.2"); err != nil {
		t.Fatal(err)
	}
	manager.Smoke = func(context.Context, string, releases.Manifest) error { return fmt.Errorf("incompatible Rails") }
	if err := install("v0.1.0-preview.3"); err == nil {
		t.Fatal("activated failed smoke")
	}
	if err := manager.Rollback(context.Background()); err == nil {
		t.Fatal("rolled back incompatible version")
	}
	current, _ := manager.Current()
	if current.Version != "v0.1.0-preview.2" {
		t.Fatal(current)
	}
	manager.Smoke = func(context.Context, string, releases.Manifest) error { return nil }
	if err := manager.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	current, _ = manager.Current()
	if current.Version != "v0.1.0-preview.1" {
		t.Fatal(current)
	}
}

func TestDiscoveryIsDailySharedAndNeverDownloadsBinaries(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pub := &key.PublicKey
	hash := sha256.Sum256([]byte("binary"))
	manifest := releases.Manifest{Schema: 1, Version: "v0.1.0-preview.10", Channel: "preview", Revision: "0123456789012345678901234567890123456789", Projection: 1, Artifacts: []releases.Artifact{{Platform: "linux-amd64", Name: "dirigent-linux-amd64", SHA256: hex.EncodeToString(hash[:]), Size: 6}}}
	data, _ := json.Marshal(manifest)
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		switch r.URL.Path {
		case "/releases":
			fmt.Fprint(w, `[{"tag_name":"v0.1.0-preview.9","prerelease":true},{"tag_name":"v0.1.0-preview.10","prerelease":true},{"tag_name":"v9.0.0","prerelease":false}]`)
		case "/v0.1.0-preview.10/manifest.json":
			w.Write(data)
		case "/v0.1.0-preview.10/manifest.sig":
			w.Write(signFixture(t, key, data))
		default:
			t.Error("downloaded executable during discovery", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	now := time.Now()
	manager := releases.Manager{Root: testenv.TempDir(t), Platform: "linux-amd64", PublicKey: pub, Now: func() time.Time { return now }}
	source := releases.Source{API: server.URL + "/releases", Downloads: server.URL, Client: server.Client()}
	for i := 0; i < 3; i++ {
		d, err := manager.Discover(context.Background(), source, "preview")
		if err != nil || d.Available != manifest.Version {
			t.Fatalf("%+v %v", d, err)
		}
	}
	if requests != 3 {
		t.Fatal(requests)
	}
	now = now.Add(24 * time.Hour)
	if _, err := manager.Discover(context.Background(), source, "preview"); err != nil {
		t.Fatal(err)
	}
	if requests != 6 {
		t.Fatal(requests)
	}
	now = now.Add(24 * time.Hour)
	server.Close()
	d, err := manager.Discover(context.Background(), source, "preview")
	if err != nil || d.Error == "" {
		t.Fatalf("%+v %v", d, err)
	}
	// A newly constructed manager shares the durable failed-attempt cache.
	d2, err := manager.Discover(context.Background(), releases.Source{}, "preview")
	if err != nil || !d2.CheckedAt.Equal(d.CheckedAt) {
		t.Fatalf("%+v %v", d2, err)
	}
}

func signFixture(t *testing.T, key *ecdsa.PrivateKey, data []byte) []byte {
	t.Helper()
	digest := sha256.Sum256(data)
	sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

func installFixture(t *testing.T, manager releases.Manager, key *ecdsa.PrivateKey, version string) error {
	t.Helper()
	body := []byte("binary-" + version)
	hash := sha256.Sum256(body)
	manifest := releases.Manifest{Schema: 1, Version: version, Channel: "preview", Revision: strings.Repeat("a", 40), Projection: 1, Artifacts: []releases.Artifact{{Platform: "linux-amd64", Name: "dirigent-linux-amd64", SHA256: hex.EncodeToString(hash[:]), Size: int64(len(body))}}}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	return manager.Install(context.Background(), data, signFixture(t, key, data), func(context.Context, releases.Artifact) ([]byte, error) { return body, nil })
}
