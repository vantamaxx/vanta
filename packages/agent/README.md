# agent

A pure task-graph runner: named tasks with dependencies, deterministic
topological execution, per-task retries, a cooperative cancellation
token, and aggregated per-task results. No I/O beyond what your handlers
do.

```
vanta get agent
```

## Usage

```vanta
import "agent"

let tasks = [
    agent.task("fetch", [], fn(_deps: any) -> any { return "data" }),
    agent.task("upper", ["fetch"], fn(deps: any) -> any {
        return str(deps["fetch"]).upper()
    }),
]
let r = agent.run(tasks, agent.new_token())
print(r.ok())                       // true
print(r.get("upper"))               // DATA
```

- `agent.task(name, deps, handler)`; `agent.task_with_retries(name,
  deps, n, handler)` or `agent.with_retries(t, n)` for a retry budget
  (attempts = retries + 1). The handler receives a map of its declared
  dependencies' values — nothing else.
- `agent.topo_order(tasks)` validates the graph (duplicate names,
  unknown dependencies and cycles throw, naming the offenders) and
  returns dependency-first order, registration order breaking ties.
- `agent.run(tasks, token)`: a task whose dependency did not succeed is
  `skipped` (handler never runs); a throwing handler is retried, then
  `failed`; the token is checked before every task and between retries,
  after which remaining tasks are `cancelled`. Tokens are values:
  `agent.cancel(t)` returns a cancelled copy.
- `RunResult` has `order` and `results` (`{name, status, value, error,
  attempts}`), plus `ok()`, `names_with_status(s)`, `get(name)`
  (throws naming the status when the task did not succeed) and
  `report()`.
