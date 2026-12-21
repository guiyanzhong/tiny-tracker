"""State-machine topology layout: ranks + coordinates derived purely from the
workflow edges, so any customized workflow.toml gets a readable map for free.

Layout model: longest-path-free BFS layering from source states (the pipeline
is near-linear, so BFS depth is a good rank). Back edges (pointing to an
equal-or-earlier rank) arc below the nodes; forward edges arc slightly above
the straight line. Side states (blocked/cancelled) are drawn in a dashed zone
without edges — drawing their implied edges would be a hairball.
"""

NODE_W = 168
NODE_H = 30
ROW_H = 17
CHIP_H = 20
GAP_X = 130  # horizontal stride — widescreen containers want a wide map
GAP_Y = 26   # vertical space between nodes in one rank
PAD = 24


def compute_ranks(states, edges, terminal):
    """Longest-path-style layering that tolerates loops: an edge may raise the
    target's rank only if the target cannot already reach the source through
    accepted forward edges — otherwise the edge is a back edge by nature and
    must not inflate the backbone. Entry is 'new' when present, else the first
    edge source. Near-linear pipelines (the intended shape) layer perfectly."""
    entry = "new" if "new" in states else (next(iter(edges), states[0]))
    rank = {entry: 0}
    adj = {}  # accepted forward edges, used for reachability tests

    def reaches(frm, to, seen=None):
        seen = seen or set()
        if frm == to:
            return True
        if frm in seen:
            return False
        seen.add(frm)
        return any(reaches(n, to, seen) for n in adj.get(frm, ()))

    for _ in range(len(states) + 1):
        changed = False
        for frm, tos in edges.items():
            if frm not in rank:
                continue
            for to in sorted(tos):
                if to in terminal or to == frm:
                    continue
                cand = rank[frm] + 1
                if rank.get(to, -1) < cand and not reaches(to, frm):
                    rank[to] = cand
                    adj.setdefault(frm, set()).add(to)
                    changed = True
        if not changed:
            break
    for s in states:
        rank.setdefault(s, 0)
    return rank


def layout(states, edges, terminal, tickets_by_state):
    """Serpentine (reading-order) layout: ranks flow left-to-right in rows of
    a few, then wrap to the next row — the way text lines work. A 16-rank
    linear pipeline is a 1D ribbon in naive layout and no aspect ratio of any
    screen can hold it; folding it into rows makes the whole machine visible
    at once, which is the entire point of a map."""
    import math
    rank = compute_ranks(states, edges, terminal)
    term_rank = max(rank.values(), default=0) + 1
    for s in terminal:
        rank[s] = term_rank
    n_ranks = term_rank + 1
    rows = max(1, math.ceil(n_ranks / 5))
    per_row = math.ceil(n_ranks / rows)

    columns = {}
    for s in states:
        if s in ("blocked", "cancelled"):
            continue  # side states live in the caption, not in the flow
        columns.setdefault(rank[s], []).append(s)
    for r in columns:
        columns[r].sort()

    max_chips = max((len(tickets_by_state.get(s, [])) for s in states), default=0)
    node_h_max = NODE_H + max_chips * ROW_H + (6 if max_chips else 0)
    rank_pitch = NODE_H + max_chips * ROW_H + (6 if max_chips else 0) + 8  # stacking within a shared rank
    row_pitch = node_h_max + 62  # room below each row for arcs

    nodes = {}
    for r, members in columns.items():
        row, col = divmod(r, per_row)
        for i, s in enumerate(members):
            chips = sorted(tickets_by_state.get(s, []), key=lambda t: t["id"])
            h = NODE_H + len(chips) * ROW_H + (6 if chips else 0)
            nodes[s] = {
                "state": s,
                "x": PAD + col * (NODE_W + GAP_X),
                "y": PAD + row * row_pitch + i * rank_pitch,
                "w": NODE_W, "h": h, "chips": chips,
                "terminal": s in terminal, "row": row,
            }

    def port(n, side):
        if side == "right":
            return n["x"] + n["w"], n["y"] + 15
        return n["x"], n["y"] + 15

    paths = []
    for frm, tos in sorted(edges.items()):
        if frm not in nodes:
            continue
        for to in sorted(tos):
            if to not in nodes or frm == to:
                continue
            x1, y1 = port(nodes[frm], "right")
            x2, y2 = port(nodes[to], "left")
            x2 -= 4  # arrowhead clearance — the tip must not dive under the node rect
            backward = rank[to] <= rank[frm]
            same_row = nodes[frm]["row"] == nodes[to]["row"]
            if backward:
                bow = 30 + 8 * min(rank[frm] - rank[to], 8)
                d = f"M {x1} {y1} C {x1 + 30} {y1 + bow}, {x2 - 30} {y2 + bow}, {x2} {y2}"
            elif same_row:
                dx = max((x2 - x1) / 2, 18)
                lift = 10 if y1 == y2 else 0
                d = f"M {x1} {y1} C {x1 + dx} {y1 - lift}, {x2 - dx} {y2 - lift}, {x2} {y2}"
            else:
                # row wrap: an S-curve diving to the next row's head
                dive = 34
                d = f"M {x1} {y1} C {x1 + 70} {y1 + dive}, {x2 - 70} {y2 - dive}, {x2} {y2}"
            paths.append({"d": d, "backward": backward})

    # the last column has no successor — charging it a full stride phantom-widens
    # the map by one GAP_X and off-centers everything
    width = PAD * 2 + per_row * NODE_W + (per_row - 1) * GAP_X
    height = PAD * 2 + rows * row_pitch + 10
    return {"nodes": nodes, "paths": paths, "width": width, "height": height,
            "side_states": [s for s in ("blocked", "cancelled") if s in states]}
