package main

// State-machine topology layout: ranks + coordinates derived purely from the
// workflow edges, so any customized workflow.toml gets a readable map for free.
//
// Layout model: longest-path-free BFS layering from source states (the pipeline
// is near-linear, so BFS depth is a good rank). Back edges (pointing to an
// equal-or-earlier rank) arc below the nodes; forward edges arc slightly above
// the straight line. Side states (blocked/cancelled) are drawn in a dashed zone
// without edges — drawing their implied edges would be a hairball.

import (
	"fmt"
	"math"
	"sort"
)

const (
	topoNodeW = 168.0
	topoNodeH = 30.0
	topoRowH  = 17.0
	topoChipH = 20.0
	topoGapX  = 130.0 // horizontal stride — widescreen containers want a wide map
	topoGapY  = 26.0  // vertical space between nodes in one rank
	topoPad   = 24.0
)

// TopoChip is one ticket rendered inside its state node.
type TopoChip struct {
	ID        int64
	DisplayID string
	Type      string
	Title     string
	// Precomputed display helpers (Python sliced in the template; logic stays
	// out of Go templates).
	ShortTitle string // title truncated to 14 runes
	TitleLong  bool   // title needed truncating
	// Precomputed rect/text positions inside the node (Python computed these
	// with template arithmetic; handlers stay thin, templates stay structural).
	RectX, RectY, RectW float64
	TextX, TextY        float64
}

// TopoNode is one state box on the map.
type TopoNode struct {
	State      string
	X, Y, W, H float64
	Chips      []TopoChip
	Terminal   bool
	Row        int
	Gate       bool   // set by the UI handler: state is a ball gate
	LedClass   string // set by the UI handler: activity pulse
	// Precomputed label/led positions (see the TopoChip note).
	LabelX, LabelY float64
	LedCX, LedCY   float64
}

// TopoPath is one edge curve (SVG path data).
type TopoPath struct {
	D        string
	Backward bool
}

// TopoLayout is the full map the topology page renders.
type TopoLayout struct {
	Nodes      map[string]*TopoNode
	Paths      []TopoPath
	Width      float64
	Height     float64
	SideStates []string
}

// computeRanks is a longest-path-style layering that tolerates loops: an edge
// may raise the target's rank only if the target cannot already reach the
// source through accepted forward edges — otherwise the edge is a back edge by
// nature and must not inflate the backbone. Entry is 'new' when present, else
// the first edge source. Near-linear pipelines (the intended shape) layer
// perfectly.
func computeRanks(states []string, edges map[string]map[string]bool, terminal map[string]bool) map[string]int {
	entry := ""
	hasNew := false
	for _, s := range states {
		if s == "new" {
			hasNew = true
			break
		}
	}
	if hasNew {
		entry = "new"
	} else if len(edges) > 0 {
		sources := make([]string, 0, len(edges))
		for frm := range edges {
			sources = append(sources, frm)
		}
		sort.Strings(sources)
		entry = sources[0]
	} else if len(states) > 0 {
		entry = states[0]
	}

	rank := map[string]int{}
	if entry != "" {
		rank[entry] = 0
	}
	adj := map[string]map[string]bool{} // accepted forward edges, used for reachability

	var reaches func(frm, to string, seen map[string]bool) bool
	reaches = func(frm, to string, seen map[string]bool) bool {
		if seen == nil {
			seen = map[string]bool{}
		}
		if frm == to {
			return true
		}
		if seen[frm] {
			return false
		}
		seen[frm] = true
		for n := range adj[frm] {
			if reaches(n, to, seen) {
				return true
			}
		}
		return false
	}

	// Iterate edge sources in sorted order (Python iterated dict insertion
	// order; sorted keeps Go deterministic, same fixpoint for real workflows).
	frms := make([]string, 0, len(edges))
	for frm := range edges {
		frms = append(frms, frm)
	}
	sort.Strings(frms)

	for i := 0; i <= len(states)+1; i++ {
		changed := false
		for _, frm := range frms {
			if _, ok := rank[frm]; !ok {
				continue
			}
			tos := make([]string, 0, len(edges[frm]))
			for to := range edges[frm] {
				tos = append(tos, to)
			}
			sort.Strings(tos)
			for _, to := range tos {
				if terminal[to] || to == frm {
					continue
				}
				cand := rank[frm] + 1
				cur, has := rank[to]
				if (!has || cur < cand) && !reaches(to, frm, nil) {
					rank[to] = cand
					if adj[frm] == nil {
						adj[frm] = map[string]bool{}
					}
					adj[frm][to] = true
					changed = true
				}
			}
		}
		if !changed {
			break
		}
	}
	for _, s := range states {
		if _, ok := rank[s]; !ok {
			rank[s] = 0
		}
	}
	return rank
}

// topoLayout computes the serpentine (reading-order) layout: ranks flow
// left-to-right in rows of a few, then wrap to the next row — the way text
// lines work. A 16-rank linear pipeline is a 1D ribbon in naive layout and no
// aspect ratio of any screen can hold it; folding it into rows makes the whole
// machine visible at once, which is the entire point of a map.
func topoLayout(states []string, edges map[string]map[string]bool, terminal map[string]bool,
	ticketsByState map[string][]TopoChip) TopoLayout {

	rank := computeRanks(states, edges, terminal)
	maxRank := 0
	for _, r := range rank {
		if r > maxRank {
			maxRank = r
		}
	}
	termRank := maxRank + 1
	for s := range terminal {
		rank[s] = termRank
	}
	nRanks := termRank + 1
	rows := int(math.Max(1, math.Ceil(float64(nRanks)/5)))
	perRow := int(math.Ceil(float64(nRanks) / float64(rows)))

	columns := map[int][]string{}
	for _, s := range states {
		if s == "blocked" || s == "cancelled" {
			continue // side states live in the caption, not in the flow
		}
		columns[rank[s]] = append(columns[rank[s]], s)
	}
	for r := range columns {
		sort.Strings(columns[r])
	}

	maxChips := 0
	for _, s := range states {
		if n := len(ticketsByState[s]); n > maxChips {
			maxChips = n
		}
	}
	chipPad := 0.0
	if maxChips > 0 {
		chipPad = 6
	}
	nodeHMax := topoNodeH + float64(maxChips)*topoRowH + chipPad
	rankPitch := nodeHMax + 8 // stacking within a shared rank
	rowPitch := nodeHMax + 62 // room below each row for arcs

	nodes := map[string]*TopoNode{}
	for r, members := range columns {
		row, col := r/perRow, r%perRow
		for i, s := range members {
			chips := append([]TopoChip(nil), ticketsByState[s]...)
			sort.Slice(chips, func(a, b int) bool { return chips[a].ID < chips[b].ID })
			for j := range chips {
				chips[j].ShortTitle, chips[j].TitleLong = truncateRunes(chips[j].Title, 14)
			}
			h := topoNodeH + float64(len(chips))*topoRowH
			if len(chips) > 0 {
				h += 6
			}
			n := &TopoNode{
				State:    s,
				X:        topoPad + float64(col)*(topoNodeW+topoGapX),
				Y:        topoPad + float64(row)*rowPitch + float64(i)*rankPitch,
				W:        topoNodeW,
				H:        h,
				Chips:    chips,
				Terminal: terminal[s],
				Row:      row,
			}
			n.LabelX, n.LabelY = n.X+10, n.Y+19
			n.LedCX, n.LedCY = n.X+n.W-12, n.Y+15
			for j := range n.Chips {
				c := &n.Chips[j]
				c.RectX, c.RectY = n.X+6, n.Y+30+float64(j)*17
				c.RectW = n.W - 12
				c.TextX, c.TextY = n.X+11, n.Y+41+float64(j)*17
			}
			nodes[s] = n
		}
	}

	frms := make([]string, 0, len(edges))
	for frm := range edges {
		frms = append(frms, frm)
	}
	sort.Strings(frms)

	var paths []TopoPath
	for _, frm := range frms {
		nf, ok := nodes[frm]
		if !ok {
			continue
		}
		tos := make([]string, 0, len(edges[frm]))
		for to := range edges[frm] {
			tos = append(tos, to)
		}
		sort.Strings(tos)
		for _, to := range tos {
			nt, ok := nodes[to]
			if !ok || frm == to {
				continue
			}
			x1, y1 := nf.X+nf.W, nf.Y+15
			x2, y2 := nt.X, nt.Y+15
			x2 -= 4 // arrowhead clearance — the tip must not dive under the node rect
			backward := rank[to] <= rank[frm]
			sameRow := nf.Row == nt.Row
			var d string
			if backward {
				bow := 30.0 + 8*float64(min(rank[frm]-rank[to], 8))
				d = fmt.Sprintf("M %v %v C %v %v, %v %v, %v %v",
					x1, y1, x1+30, y1+bow, x2-30, y2+bow, x2, y2)
			} else if sameRow {
				dx := math.Max((x2-x1)/2, 18)
				lift := 0.0
				if y1 == y2 {
					lift = 10
				}
				d = fmt.Sprintf("M %v %v C %v %v, %v %v, %v %v",
					x1, y1, x1+dx, y1-lift, x2-dx, y2-lift, x2, y2)
			} else {
				// row wrap: an S-curve diving to the next row's head
				dive := 34.0
				d = fmt.Sprintf("M %v %v C %v %v, %v %v, %v %v",
					x1, y1, x1+70, y1+dive, x2-70, y2-dive, x2, y2)
			}
			paths = append(paths, TopoPath{D: d, Backward: backward})
		}
	}

	// the last column has no successor — charging it a full stride phantom-widens
	// the map by one GAP_X and off-centers everything
	width := topoPad*2 + float64(perRow)*topoNodeW + float64(perRow-1)*topoGapX
	height := topoPad*2 + float64(rows)*rowPitch + 10

	sideStates := []string{}
	for _, s := range []string{"blocked", "cancelled"} {
		for _, st := range states {
			if st == s {
				sideStates = append(sideStates, s)
				break
			}
		}
	}

	return TopoLayout{Nodes: nodes, Paths: paths, Width: width, Height: height, SideStates: sideStates}
}
