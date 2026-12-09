package commandcenter_test

import (
	"os"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
)

func TestMain(m *testing.M) { os.Exit(testenv.RunWithStartupFreeShell(m)) }
