package main

// Workflow-as-data tests ported from tests/test_tracker.py.

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestWorkflowResolutionOrder(t *testing.T) {
	// Single source of truth is the TOML. Resolution: $TRACKER_WORKFLOW wins,
	// then <db_dir>/workflow.toml, then the bundled example.
	tmp := t.TempDir()
	mini := "terminal = [\"done\"]\n[edges]\nnew = [\"doing\"]\ndoing = [\"done\"]\n"
	want := map[string]map[string]bool{"new": {"doing": true}, "doing": {"done": true}}

	// 1. db-dir workflow.toml is picked up by InitDB
	db := filepath.Join(tmp, "t.db")
	if err := os.WriteFile(filepath.Join(tmp, "workflow.toml"), []byte(mini), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := InitDB(db); err != nil {
		t.Fatal(err)
	}
	if got := WorkflowEdges(); !reflect.DeepEqual(got, want) {
		t.Fatalf("edges = %v, want %v", got, want)
	}

	// 2. without a db-dir file, the bundled example machine loads
	db2 := filepath.Join(tmp, "sub", "t2.db")
	if err := InitDB(db2); err != nil {
		t.Fatal(err)
	}
	if edges := WorkflowEdges(); edges["awaiting-acceptance"] == nil {
		t.Fatalf("example machine not loaded: %v", edges)
	}

	// 3. explicit env var beats both
	envf := filepath.Join(tmp, "elsewhere.toml")
	if err := os.WriteFile(envf, []byte(mini), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Setenv("TRACKER_WORKFLOW", envf); err != nil {
		t.Fatal(err)
	}
	defer os.Unsetenv("TRACKER_WORKFLOW")
	if err := InitDB(db2); err != nil {
		t.Fatal(err)
	}
	if got := WorkflowEdges(); !reflect.DeepEqual(got, want) {
		t.Fatalf("edges = %v, want %v", got, want)
	}

	// restore default for other tests
	if err := os.Unsetenv("TRACKER_WORKFLOW"); err != nil {
		t.Fatal(err)
	}
	if err := InitDB(db2); err != nil {
		t.Fatal(err)
	}
	if edges := WorkflowEdges(); edges["awaiting-acceptance"] == nil {
		t.Fatalf("example machine not restored: %v", edges)
	}
}

func TestCustomWorkflowGovernsTransitions(t *testing.T) {
	// A minimal 3-state workflow replaces the 16-state default: its edges
	// are enforced, the default chain is gone.
	db := newTestDB(t)
	states, edges, terminal, err := ValidateWorkflow(
		map[string]map[string]bool{"new": {"doing": true}, "doing": {"done": true}},
		map[string]bool{"done": true})
	if err != nil {
		t.Fatal(err)
	}
	UseWorkflow(states, edges, terminal)
	t.Cleanup(func() { // restore the default machine (monkeypatch auto-restore)
		if err := InitDB(filepath.Join(t.TempDir(), "restore.db")); err != nil {
			t.Errorf("restore default workflow: %v", err)
		}
	})
	tid := mk(t, db)
	wantTrackerError(t, Transition(db, tid, "triaged", "y", "human", "")) // default chain gone
	ok(t, Transition(db, tid, "doing", "y", "human", ""))
	ok(t, Transition(db, tid, "done", "y", "human", ""))
	wantTrackerError(t, Transition(db, tid, "doing", "y", "human", "")) // terminal is final
}

func TestWorkflowValidationRejectsBrokenMachines(t *testing.T) {
	// terminal with outgoing edges
	_, _, _, err := ValidateWorkflow(
		map[string]map[string]bool{"new": {"done": true}, "done": {"new": true}},
		map[string]bool{"done": true})
	wantTrackerError(t, err)
	// unreachable state
	_, _, _, err = ValidateWorkflow(
		map[string]map[string]bool{"new": {"done": true}},
		map[string]bool{"done": true, "limbo": true})
	wantTrackerError(t, err)
	// missing 'new'
	_, _, _, err = ValidateWorkflow(
		map[string]map[string]bool{"start": {"done": true}},
		map[string]bool{"done": true})
	wantTrackerError(t, err)
	// explicit side-state edges forbidden (they are implied)
	_, _, _, err = ValidateWorkflow(
		map[string]map[string]bool{"new": {"done": true, "blocked": true}},
		map[string]bool{"done": true})
	wantTrackerError(t, err)
}
