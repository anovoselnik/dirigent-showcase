package workerapi

import (
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

// The first coordinator request runs under a short deadline. Parsing the
// embedded contract inside it once spent that deadline before the request
// was sent on a busy machine, so the client parses it when it is built.
func TestClientLoadsContractBeforeFirstRequest(t *testing.T) {
	original := loadWorkerSpec
	t.Cleanup(func() { loadWorkerSpec = original })
	loaded := false
	loadWorkerSpec = func() (*openapi3.T, error) {
		loaded = true
		return original()
	}
	if _, err := NewClient("http://127.0.0.1:1", "project-secret"); err != nil {
		t.Fatal(err)
	}
	if !loaded {
		t.Fatal("worker API client left the contract to its first request")
	}
}
