package releases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/httpclient"
)

// Source uses GitHub release metadata only to locate a signed manifest. Metadata
// and TLS alone never authorize a binary.
type Source struct {
	Client    *http.Client
	API       string
	Downloads string
	Token     string
}

func GitHub() Source {
	return Source{Client: releaseClient(), API: "https://api.github.com/repos/anovoselnik/dirigent/releases?per_page=100", Downloads: "https://github.com/anovoselnik/dirigent/releases/download", Token: os.Getenv("DIRIGENT_RELEASE_TOKEN")}
}

// releaseClient follows redirects to signed asset storage; readAccept narrows them.
func releaseClient() *http.Client {
	return &http.Client{Timeout: 60 * time.Second, Transport: httpclient.NewRetryTransport(httpclient.NewTransport())}
}

func (s Source) read(ctx context.Context, location string, maximum int64) ([]byte, error) {
	return s.readAccept(ctx, location, maximum, "application/vnd.github+json")
}

func (s Source) readAccept(ctx context.Context, location string, maximum int64, accept string) ([]byte, error) {
	u, err := url.Parse(location)
	if err != nil || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost"))) {
		return nil, errors.New("release URL must use HTTPS")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	api, apiErr := url.Parse(s.API)
	if s.Token != "" && apiErr == nil && u.Scheme == api.Scheme && u.Host == api.Host {
		req.Header.Set("Authorization", "Bearer "+s.Token)
	}
	client := s.Client
	if client == nil {
		client = releaseClient()
	}
	// Asset downloads can redirect to signed storage URLs. The release token
	// belongs only to the API origin, including its port, never to that storage.
	copyClient := *client
	copyClient.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many release redirects")
		}
		if next.URL.Scheme != "https" && !(next.URL.Scheme == "http" && (next.URL.Hostname() == "127.0.0.1" || next.URL.Hostname() == "localhost")) {
			return errors.New("release redirect must use HTTPS")
		}
		if apiErr != nil || next.URL.Scheme != api.Scheme || next.URL.Host != api.Host {
			next.Header.Del("Authorization")
		}
		if client.CheckRedirect != nil {
			return client.CheckRedirect(next, via)
		}
		return nil
	}
	response, err := copyClient.Do(req)
	if err != nil {
		return nil, errors.New("release download failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("release server returned HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maximum+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maximum {
		return nil, errors.New("release download exceeds size limit")
	}
	return data, nil
}
func (s Source) Latest(ctx context.Context, channel string) (string, error) {
	if channel != "preview" && channel != "stable" {
		return "", errors.New("channel must be preview or stable")
	}
	data, err := s.read(ctx, s.API, 1<<20)
	if err != nil {
		return "", err
	}
	var rows []struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		return "", err
	}
	latest := ""
	for _, r := range rows {
		if !r.Draft && versionPattern.MatchString(r.Tag) && (channel == "preview") == strings.Contains(r.Tag, "-preview.") && r.Prerelease == (channel == "preview") && newer(r.Tag, latest) {
			latest = r.Tag
		}
	}
	if latest == "" {
		return "", errors.New("no release in selected channel")
	}
	return latest, nil
}
func newer(a, b string) bool {
	parts := func(s string) []int {
		var out []int
		for _, v := range strings.Split(strings.ReplaceAll(strings.TrimPrefix(s, "v"), "-preview.", "."), ".") {
			n, _ := strconv.Atoi(v)
			out = append(out, n)
		}
		return out
	}
	if b == "" {
		return true
	}
	aa, bb := parts(a), parts(b)
	for i := 0; i < len(aa) && i < len(bb); i++ {
		if aa[i] != bb[i] {
			return aa[i] > bb[i]
		}
	}
	return len(aa) < len(bb)
}
func (s Source) Manifest(ctx context.Context, version string) ([]byte, []byte, error) {
	if !versionPattern.MatchString(version) {
		return nil, nil, errors.New("invalid release version")
	}
	data, err := s.asset(ctx, version, "manifest.json", 65536)
	if err != nil {
		return nil, nil, err
	}
	sig, err := s.asset(ctx, version, "manifest.sig", 144)
	return data, sig, err
}
func (s Source) Fetch(version string) Fetch {
	return func(ctx context.Context, a Artifact) ([]byte, error) {
		if !versionPattern.MatchString(version) || a.Name != "dirigent-"+a.Platform {
			return nil, errors.New("invalid artifact path")
		}
		return s.asset(ctx, version, a.Name, a.Size)
	}
}

func (s Source) asset(ctx context.Context, version, name string, maximum int64) ([]byte, error) {
	if s.Token == "" {
		return s.read(ctx, s.Downloads+"/"+version+"/"+name, maximum)
	}
	base, err := url.Parse(s.API)
	if err != nil {
		return nil, errors.New("invalid release API")
	}
	base.RawQuery = ""
	base.Fragment = ""
	base.Path = strings.TrimSuffix(base.Path, "/")
	data, err := s.read(ctx, base.String()+"/tags/"+version, 1<<20)
	if err != nil {
		return nil, err
	}
	var release struct {
		Tag    string `json:"tag_name"`
		Draft  bool   `json:"draft"`
		Assets []struct {
			ID    int64  `json:"id"`
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"assets"`
	}
	if json.Unmarshal(data, &release) != nil || release.Draft || release.Tag != version {
		return nil, errors.New("release metadata does not match selected version")
	}
	var id int64
	for _, asset := range release.Assets {
		if asset.Name != name {
			continue
		}
		if id != 0 || asset.ID <= 0 || asset.State != "uploaded" {
			return nil, errors.New("invalid or ambiguous release asset")
		}
		id = asset.ID
	}
	if id == 0 {
		return nil, errors.New("release asset is missing")
	}
	return s.readAccept(ctx, base.String()+"/assets/"+strconv.FormatInt(id, 10), maximum, "application/octet-stream")
}

type Discovery struct {
	CheckedAt time.Time `json:"checked_at"`
	Available string    `json:"available,omitempty"`
	Error     string    `json:"error,omitempty"`
}

// Discover records failed attempts too, and shares a process lock and durable
// daily cache across all repository engines. It never downloads an executable.
func (m Manager) Discover(ctx context.Context, s Source, channel string) (Discovery, error) {
	if channel != "preview" && channel != "stable" {
		return Discovery{}, errors.New("invalid release channel")
	}
	unlock, err := m.lock()
	if err != nil {
		return Discovery{}, err
	}
	defer unlock()
	now := time.Now()
	if m.Now != nil {
		now = m.Now()
	}
	path := filepath.Join(m.Root, "discovery-"+channel+".json")
	var d Discovery
	data, err := os.ReadFile(path)
	if err == nil {
		if err = json.Unmarshal(data, &d); err != nil {
			return d, errors.New("invalid release discovery cache")
		}
		if now.Before(d.CheckedAt.Add(24 * time.Hour)) {
			return d, nil
		}
	} else if !os.IsNotExist(err) {
		return d, err
	}
	d = Discovery{CheckedAt: now}
	// Persist the attempt first, so a crash cannot cause repeated discovery.
	if err := replaceJSON(path, d); err != nil {
		return d, err
	}
	version, err := s.Latest(ctx, channel)
	if err == nil {
		var data, sig []byte
		data, sig, err = s.Manifest(ctx, version)
		if err == nil {
			var manifest Manifest
			manifest, _, err = Verify(data, sig, m.PublicKey, m.Platform)
			if err == nil && (manifest.Version != version || manifest.Channel != channel) {
				err = errors.New("release selection mismatch")
			}
		}
	}
	if err != nil {
		d.Error = "Release discovery failed; retry after the daily interval"
	} else {
		d.Available = version
	}
	return d, replaceJSON(path, d)
}
func replaceJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".metadata-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	err = errors.Join(err, f.Sync(), f.Close())
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}
func (d Discovery) Status(current string) string {
	if d.Error != "" {
		return "discovery unavailable"
	}
	if d.Available == "" {
		return "unknown"
	}
	if newer(d.Available, current) {
		return "available " + d.Available + " (run dirigent update)"
	}
	return "current"
}
