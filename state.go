package main

// Workflow as data — the state machine as a replaceable process-level
// definition. Single source of truth: workflow.example.toml next to this
// file IS the default machine — there is no hardcoded copy to drift away
// from it. Resolution order at InitDB: $TRACKER_WORKFLOW →
// <db_dir>/workflow.toml → the bundled example. States are cheap strings;
// historical events keep referencing them forever, so you can reshape the
// machine freely — the ledger never needs migrating.

import (
	_ "embed"
	"fmt"
	"os"
	"sort"
	"sync"

	"github.com/BurntSushi/toml"
)

//go:embed workflow.example.toml
var exampleWorkflowToml string

var (
	wfMu       sync.RWMutex
	wfStates   map[string]bool
	wfEdges    map[string]map[string]bool
	wfTerminal map[string]bool
)

func init() {
	states, edges, terminal, err := loadWorkflowData([]byte(exampleWorkflowToml))
	if err != nil {
		panic("tiny-tracker: bundled workflow.example.toml is broken: " + err.Error())
	}
	UseWorkflow(states, edges, terminal)
}

// UseWorkflow replaces the process-level state machine. The ledger never
// references the machine — events are cheap strings — so reshaping the
// workflow never touches history; it only governs what happens NEXT.
func UseWorkflow(states []string, edges map[string]map[string]bool, terminal map[string]bool) {
	set := make(map[string]bool, len(states))
	for _, s := range states {
		set[s] = true
	}
	wfMu.Lock()
	wfStates, wfEdges, wfTerminal = set, edges, terminal
	wfMu.Unlock()
}

// WorkflowStates returns every state the machine knows, sorted.
func WorkflowStates() []string {
	wfMu.RLock()
	defer wfMu.RUnlock()
	out := make([]string, 0, len(wfStates))
	for s := range wfStates {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// WorkflowEdges returns a copy of the legal-transition map.
func WorkflowEdges() map[string]map[string]bool {
	wfMu.RLock()
	defer wfMu.RUnlock()
	out := make(map[string]map[string]bool, len(wfEdges))
	for from, tos := range wfEdges {
		set := make(map[string]bool, len(tos))
		for t := range tos {
			set[t] = true
		}
		out[from] = set
	}
	return out
}

// WorkflowTerminal returns a copy of the terminal-state set.
func WorkflowTerminal() map[string]bool {
	wfMu.RLock()
	defer wfMu.RUnlock()
	out := make(map[string]bool, len(wfTerminal))
	for s := range wfTerminal {
		out[s] = true
	}
	return out
}

func knownState(s string) bool {
	wfMu.RLock()
	defer wfMu.RUnlock()
	return wfStates[s]
}

func edgeAllowed(from, to string) bool {
	wfMu.RLock()
	defer wfMu.RUnlock()
	return wfEdges[from][to]
}

func isTerminalState(s string) bool {
	wfMu.RLock()
	defer wfMu.RUnlock()
	return wfTerminal[s]
}

// loadWorkflowFile loads a workflow TOML (see workflow.example.toml) and
// validates it. Fail fast on any structural violation — a broken workflow
// definition must never reach production traffic.
func loadWorkflowFile(path string) ([]string, map[string]map[string]bool, map[string]bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, nil, err
	}
	return loadWorkflowData(data)
}

func loadWorkflowData(data []byte) ([]string, map[string]map[string]bool, map[string]bool, error) {
	var doc struct {
		Terminal []string            `toml:"terminal"`
		Edges    map[string][]string `toml:"edges"`
	}
	if _, err := toml.Decode(string(data), &doc); err != nil {
		return nil, nil, nil, err
	}
	edges := make(map[string]map[string]bool, len(doc.Edges))
	for from, tos := range doc.Edges {
		set := make(map[string]bool, len(tos))
		for _, t := range tos {
			set[t] = true
		}
		edges[from] = set
	}
	terminal := make(map[string]bool, len(doc.Terminal))
	for _, s := range doc.Terminal {
		terminal[s] = true
	}
	return ValidateWorkflow(edges, terminal)
}

// ValidateWorkflow checks a machine definition and returns
// (states, edges, terminal) with states sorted. Mirrors the Python
// validator rule for rule, error message for error message.
func ValidateWorkflow(edges map[string]map[string]bool, terminal map[string]bool) ([]string, map[string]map[string]bool, map[string]bool, error) {
	states := make(map[string]bool, len(terminal)+2)
	for s := range terminal {
		states[s] = true
	}
	states["blocked"] = true
	states["cancelled"] = true
	for from, tos := range edges {
		states[from] = true
		for t := range tos {
			states[t] = true
		}
		var bad []string
		if tos["blocked"] {
			bad = append(bad, "blocked")
		}
		if tos["cancelled"] {
			bad = append(bad, "cancelled")
		}
		if len(bad) > 0 {
			sort.Strings(bad)
			return nil, nil, nil, TrackerError(fmt.Sprintf(
				"side states %s must not be explicit edges — they are implied from anywhere", pyList(bad)))
		}
	}
	if !states["new"] {
		return nil, nil, nil, TrackerError("workflow must contain a 'new' state — tickets are born there")
	}
	for s := range terminal {
		if s == "cancelled" {
			continue
		}
		if len(edges[s]) > 0 {
			return nil, nil, nil, TrackerError(fmt.Sprintf("terminal state %s must not have outgoing edges", pyRepr(s)))
		}
	}
	for from := range edges {
		if !terminal[from] && len(edges[from]) == 0 {
			return nil, nil, nil, TrackerError(fmt.Sprintf("state %s is a dead end: no outgoing edges, not terminal", pyRepr(from)))
		}
	}
	// reachability from 'new' through edges (side states excluded — they lead nowhere new)
	reachable := map[string]bool{"new": true}
	frontier := []string{"new"}
	for len(frontier) > 0 {
		var next []string
		for _, s := range frontier {
			for t := range edges[s] {
				if !reachable[t] {
					reachable[t] = true
					next = append(next, t)
				}
			}
		}
		frontier = next
	}
	var unreachable []string
	for s := range states {
		if s == "blocked" || s == "cancelled" {
			continue
		}
		if !reachable[s] {
			unreachable = append(unreachable, s)
		}
	}
	if len(unreachable) > 0 {
		sort.Strings(unreachable)
		return nil, nil, nil, TrackerError(fmt.Sprintf("states unreachable from new: %s", pyList(unreachable)))
	}
	sortedStates := make([]string, 0, len(states))
	for s := range states {
		sortedStates = append(sortedStates, s)
	}
	sort.Strings(sortedStates)
	return sortedStates, edges, terminal, nil
}
