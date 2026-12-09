package controlroot_test

import (
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
)

func TestSourcesRecordDefaultAndLocal(t *testing.T) {
	root := localFixture(t)
	p, err := controlroot.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range controlroot.ExecutionSettings {
		if p.Source(key) != controlroot.SourceDefault {
			t.Fatalf("%s without overrides: %s", key, p.Source(key))
		}
	}
	putLocal(t, root, "[implementation]\ntimeout_seconds = 700\n[care]\nskill = 'repo:babysit-pr'\n")
	p, err = controlroot.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if p.Source("implementation.timeout_seconds") != controlroot.SourceLocal || p.Source("care.skill") != controlroot.SourceLocal || p.Source("implementation.providers") != controlroot.SourceDefault {
		t.Fatalf("local sources: %v", p.Sources)
	}
}

func TestSetSourceDoesNotAliasCopies(t *testing.T) {
	var original controlroot.Policy
	original.SetSource("care.skill", controlroot.SourceLocal)
	copied := original
	copied.SetSource("care.skill", controlroot.SourceSession)
	if original.Source("care.skill") != controlroot.SourceLocal {
		t.Fatal("copied policy changed the original's sources")
	}
}
