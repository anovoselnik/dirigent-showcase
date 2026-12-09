package releases_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/releases"
)

func TestPrivateReleaseDownloadsUseAPIAndKeepTokenOffStorage(t *testing.T) {
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("release token reached storage")
		}
		fmt.Fprint(w, "signed bytes")
	}))
	defer storage.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer release-read-token" {
			t.Error("missing API credential")
		}
		switch r.URL.Path {
		case "/releases/tags/v0.1.0-preview.2":
			fmt.Fprint(w, `{"tag_name":"v0.1.0-preview.2","assets":[{"id":1,"name":"manifest.json","state":"uploaded"},{"id":2,"name":"manifest.sig","state":"uploaded"},{"id":3,"name":"dirigent-linux-amd64","state":"uploaded"}]}`)
		case "/releases/assets/1", "/releases/assets/2", "/releases/assets/3":
			if r.Header.Get("Accept") != "application/octet-stream" {
				t.Error("asset was not requested as binary")
			}
			http.Redirect(w, r, storage.URL+"/asset", http.StatusFound)
		default:
			t.Errorf("unexpected API request: %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer api.Close()
	s := releases.Source{API: api.URL + "/releases?per_page=100", Token: "release-read-token", Client: api.Client()}
	data, sig, err := s.Manifest(context.Background(), "v0.1.0-preview.2")
	if err != nil || string(data) != "signed bytes" || string(sig) != "signed bytes" {
		t.Fatalf("manifest: %q %q %v", data, sig, err)
	}
	data, err = s.Fetch("v0.1.0-preview.2")(context.Background(), releases.Artifact{Name: "dirigent-linux-amd64", Platform: "linux-amd64", Size: 12})
	if err != nil || string(data) != "signed bytes" {
		t.Fatalf("artifact: %q %v", data, err)
	}
	_, err = s.Fetch("v0.1.0-preview.2")(context.Background(), releases.Artifact{Name: "dirigent-linux-amd64", Platform: "linux-amd64", Size: 1})
	if err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("oversized private artifact accepted: %v", err)
	}
}

func TestPrivateReleaseRejectsAmbiguousAndWrongVersionMetadata(t *testing.T) {
	for _, body := range []string{
		`{"tag_name":"v0.1.0-preview.1","assets":[{"id":1,"name":"manifest.json","state":"uploaded"}]}`,
		`{"tag_name":"v0.1.0-preview.2","draft":true,"assets":[{"id":1,"name":"manifest.json","state":"uploaded"}]}`,
		`{"tag_name":"v0.1.0-preview.2","assets":[{"id":1,"name":"manifest.json","state":"uploaded"},{"id":2,"name":"manifest.json","state":"uploaded"}]}`,
	} {
		t.Run(body, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/assets/") {
					t.Error("invalid metadata triggered download")
				}
				fmt.Fprint(w, body)
			}))
			defer api.Close()
			s := releases.Source{API: api.URL + "/releases", Token: "release-read-token", Client: api.Client()}
			if _, _, err := s.Manifest(context.Background(), "v0.1.0-preview.2"); err == nil {
				t.Fatal("invalid metadata accepted")
			}
		})
	}
}
