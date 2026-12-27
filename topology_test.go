package main

import "testing"

// Topology layout constitution: ranks, serpentine folding, edge curves —
// mirrors the guarantees topology.py's layout made.

func topoStates() ([]string, map[string]map[string]bool, map[string]bool) {
	// The bundled default workflow — loaded by the package init.
	return WorkflowStates(), WorkflowEdges(), WorkflowTerminal()
}

func TestTopoLayoutDefaultWorkflow(t *testing.T) {
	states, edges, terminal := topoStates()
	lay := topoLayout(states, edges, terminal, nil)

	if len(lay.Nodes) == 0 {
		t.Fatal("no nodes laid out")
	}
	if len(lay.Nodes) != len(states)-len(lay.SideStates) {
		t.Fatalf("node count %d != states %d minus side %d", len(lay.Nodes), len(states), len(lay.SideStates))
	}
	// every non-side state has a node with positive dims inside the canvas
	for s, n := range lay.Nodes {
		if n.W <= 0 || n.H <= 0 {
			t.Errorf("node %s has non-positive dims", s)
		}
		if n.X < 0 || n.Y < 0 || n.X+n.W > lay.Width+1 || n.Y+n.H > lay.Height+1 {
			t.Errorf("node %s outside canvas", s)
		}
	}
	// every edge between two drawn states becomes a path
	drawn := 0
	for frm, tos := range edges {
		for to := range tos {
			if _, okf := lay.Nodes[frm]; okf {
				if _, okt := lay.Nodes[to]; okt {
					drawn++
				}
			}
		}
	}
	if len(lay.Paths) != drawn {
		t.Fatalf("path count %d != drawn edges %d", len(lay.Paths), drawn)
	}
	// 'new' is the entry: rank 0, first row
	if n, ok := lay.Nodes["new"]; ok {
		if n.Y != topoPad || n.Row != 0 {
			t.Errorf("entry node new not at row 0 top: %+v", n)
		}
	}
	// side states excluded from nodes but reported
	for _, s := range lay.SideStates {
		if _, ok := lay.Nodes[s]; ok {
			t.Errorf("side state %s must not be a node", s)
		}
	}
}

func TestTopoLayoutChipsPerState(t *testing.T) {
	states, edges, terminal := topoStates()
	byState := map[string][]TopoChip{
		"new": {
			{ID: 2, DisplayID: "T-0002", Title: "second"},
			{ID: 1, DisplayID: "T-0001", Title: "first ticket with a really long title here"},
		},
	}
	lay := topoLayout(states, edges, terminal, byState)
	n := lay.Nodes["new"]
	if len(n.Chips) != 2 {
		t.Fatalf("new node chips = %d, want 2", len(n.Chips))
	}
	if n.Chips[0].ID != 1 || n.Chips[1].ID != 2 {
		t.Error("chips not sorted by ticket id")
	}
	if n.H < topoNodeH+2*topoRowH {
		t.Errorf("node height %v too small for 2 chips", n.H)
	}
	// chip display helpers: 14-rune truncation flag set for the long title
	if n.Chips[1].TitleLong || len([]rune(n.Chips[1].ShortTitle)) > 14 {
		t.Errorf("short title not truncated properly: %q", n.Chips[1].ShortTitle)
	}
	if !n.Chips[0].TitleLong {
		// long title (44 runes) must be flagged
		t.Errorf("long title not flagged: %q", n.Chips[0].ShortTitle)
	}
	if len([]rune(n.Chips[0].ShortTitle)) != 14 {
		t.Errorf("short title = %d runes, want 14", len([]rune(n.Chips[0].ShortTitle)))
	}
}

func TestTopoComputeRanks(t *testing.T) {
	// linear machine: new -> doing -> done; done is terminal
	edges := map[string]map[string]bool{
		"new":   {"doing": true},
		"doing": {"done": true},
	}
	terminal := map[string]bool{"done": true, "cancelled": true}
	states := []string{"cancelled", "done", "doing", "new"}
	rank := computeRanks(states, edges, terminal)
	if rank["new"] != 0 || rank["doing"] != 1 {
		t.Errorf("linear ranks wrong: %v", rank)
	}
	// compute_ranks never raises terminal/side states (their edges are
	// skipped); layout() bumps terminal to termRank afterwards
	if rank["done"] != 0 || rank["cancelled"] != 0 {
		t.Errorf("terminal/side must default to rank 0: %v", rank)
	}

	// loop tolerance: doing -> new (rejection loop) must not raise new's rank
	edges["doing"]["new"] = true
	rank = computeRanks(states, edges, terminal)
	if rank["new"] != 0 {
		t.Errorf("back edge inflated entry rank: %v", rank)
	}
	if rank["doing"] != 1 {
		t.Errorf("doing rank wrong with loop: %v", rank)
	}
}

func TestTopoLayoutSerpentineFolding(t *testing.T) {
	// 12-state chain folds into rows of ~5: width grows with perRow, not nRanks
	states := []string{"new"}
	edges := map[string]map[string]bool{}
	prev := "new"
	for i := 0; i < 11; i++ {
		s := string(rune('a' + i))
		states = append(states, s)
		edges[prev] = map[string]bool{s: true}
		prev = s
	}
	lay := topoLayout(states, edges, map[string]bool{}, nil)
	if len(lay.Nodes) != 12 {
		t.Fatalf("nodes = %d", len(lay.Nodes))
	}
	if lay.Width >= 12*(topoNodeW+topoGapX) {
		t.Errorf("layout not folded: width %v for 12 ranks", lay.Width)
	}
	// at least two distinct rows exist
	rows := map[int]bool{}
	for _, n := range lay.Nodes {
		rows[n.Row] = true
	}
	if len(rows) < 2 {
		t.Errorf("serpentine folding produced a single row")
	}
}
