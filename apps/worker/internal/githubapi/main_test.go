package githubapi

import (
	"os"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	// Persistent transient fixtures exhaust bounded retries without real delays.
	TransientReadBackoff = []time.Duration{time.Millisecond, time.Millisecond}
	os.Exit(m.Run())
}
