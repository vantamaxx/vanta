# graph

Directed weighted graphs with immutable values and the classic
algorithms: BFS/DFS traversals, Dijkstra and Bellman-Ford
shortest paths, topological sort, cycle detection and connected
components.

```
vanta get graph
```

## Usage

```vanta
import "graph"

let g = graph.new_graph()
let g = graph.add_edge(g, 0, 1, 2.0)
let g = graph.add_edge(g, 1, 2, 3.0)
let sp = graph.dijkstra(g, 0)
print(sp.dist)                                  // {0: 0, 1: 2, 2: 5}
print(graph.shortest_path(sp.parent, 0, 2))     // [0, 1, 2]
```

Nodes are `int` ids; edge weights are `float`. A `Graph` is an
adjacency map treated as an immutable value: `add_node`,
`add_edge` and `add_edge_unit` return a new graph and never
mutate their input (treat the `adj` field as read-only the same
way you would a `symbolic` polynomial). Everything is
deterministic — neighbours are visited in ascending node order
and ties break toward the smaller id — so repeated runs agree
exactly.

| Area | Functions |
| --- | --- |
| build | `new_graph()`, `add_node(g, u)`, `add_edge(g, u, v, w)` (adds endpoints, replaces existing weight), `add_edge_unit(g, u, v)` (weight 1.0) |
| access | `has_node`, `has_edge`, `weight(g, u, v) -> float?`, `nodes(g)` ascending, `neighbors(g, u)` ascending, `edges(g)` sorted by `(u, v)`, `node_count`, `edge_count` |
| traversal | `bfs(g, src) -> BfsResult{order, parent, dist}` (hop counts); `dfs(g, src) -> DfsResult{order, parent, depth}` (recursive-equivalent preorder, computed iteratively) |
| shortest paths | `dijkstra(g, src)`, `bellman_ford(g, src) -> BellmanFord{dist, parent, negative_cycle}`, `shortest_path(parent, src, dst)` |
| structure | `topological_sort(g)` (smallest-available-first; throws on a cycle), `find_cycle(g)` (nodes in edge order, `[]` if acyclic), `has_cycle(g)`, `components(g)` (underlying undirected graph) |

## Contracts and limits (honest)

- **Parent maps**: `parent[source] == -1`; unreached nodes are
  absent from `dist` and `parent`. `shortest_path` returns `[]`
  for an unreachable target and `[src]` when `src == dst`.
  Unknown source nodes throw (`graph.bfs: source 99 is not in
  the graph`, etc.).
- **Dijkstra** throws if the graph contains *any* negative edge
  weight — silently answering wrong is worse. Use
  `bellman_ford` there. Bellman-Ford assumes finite weights and
  reports `negative_cycle` only for cycles *reachable* from the
  source; when the flag is set the distances are undefined.
- **Weights are `float`**: sums are subject to normal float
  rounding. For exact small-integer weights within f64's exact
  integer range this is invisible; do not use the package for
  exact rational shortest paths.
- **Topological sort** picks the smallest available node at
  each step by scanning, giving the lexicographically smallest
  valid order. Selection is O(V·(V+E)) — fine for the
  small-to-medium graphs this pure-Vanta package targets, not a
  large-graph engine.
- Self-loops count as cycles of length one in `find_cycle` and
  make `topological_sort` throw.

Tests in `graph_test.vt` cross-check distances, orders and
components against networkx (`single_source_dijkstra_path_length`,
`single_source_bellman_ford`, `bfs_edges`, `dfs_preorder_nodes`,
`topological_sort`, `simple_cycles`, `connected_components`).
