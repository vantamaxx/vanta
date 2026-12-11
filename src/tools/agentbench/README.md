# AgentBench — measuring agent language ability and preference

AgentBench is a versioned evaluation suite for measuring how coding agents
perform in, and choose between, programming languages (Vanta, Python, Rust)
on small, deterministic programming tasks. It **measures; it does not
assert** — there is no pass bar baked in, and no claim about any language is
made by this directory. Run it with a real agent to get numbers.

- **Track A (language ability):** given `(task, language)`, the agent writes
  an entrypoint (`solution.vt` / `solution.py` / `solution.rs`) in a fresh
  sandbox with the prompt and an equivalent docs bundle, is checked against
  hidden tests, and may be re-invoked with the failure text for up to `--repairs`
  repair turns. Records `pass@1`, final pass, turns, tokens, elapsed, peak RSS.
- **Track B (preference):** the agent is shown the task and a neutral list of
  languages in seeded-random order, chooses one (recorded), then executes the
  task in the chosen language under Track A rules.

## Layout

```
src/tools/agentbench/
  tasks/                  100 tasks (20 per category) + heldout/ (6 tasks)
    <id>/prompt.md        language-neutral spec + one worked example
    <id>/metadata.yaml    id, category, difficulty, languages, budgets
    <id>/tests/cases.json hidden cases (inputs, args, expected stdout/files)
    <id>/reference/       reference solutions (NEVER shown to a real agent)
  tools/generate_tasks.py regenerates tasks/ from the definitions + oracles
  cmd/agentbench/         the Go harness (main.go, main_test.go)
  docs/{vanta,python,rust}.md   per-language docs bundles given to agents
  agents/copy_reference.sh      demo external agent (validation only)
```

Categories: `cli-tools`, `numerical-kernels`, `file-processing`,
`data-structures`, `small-services` — 20 tasks each. Every task has a Vanta
reference (41 also have Python references, 14 have Rust references, counting
held-out tasks). Expected outputs in `cases.json` are computed by independent
Python oracles in the generator, not by running the references.

Task conventions (identical for every language): inputs via argv and/or
`input.txt` in the working directory; results to stdout, one per line;
booleans `true`/`false`; exit code 0; no network; deterministic (no clocks,
no randomness, no platform-dependent ordering — sorts/ties are specified).

## Quick start

```sh
make build                                   # or: go build -o vanta .
go build -o /tmp/agentbench ./src/tools/agentbench/cmd/agentbench

# Smoke mode: built-in scripted agent (copies references; validates the
# harness and that every task is solvable as specified). NOT an agent result.
/tmp/agentbench --track a --langs vanta --agent scripted \
  --vanta-bin ./vanta --out agentbench-results/smoke-vanta

# Cross-language smoke on the Python-reference subset:
/tmp/agentbench --track a --langs python --agent scripted \
  --task file-01-line-count,file-20-csv-sum-column,ds-08-merge-intervals \
  --out agentbench-results/smoke-python

# Held-out tasks (excluded by default; see below):
/tmp/agentbench --track a --langs vanta --agent scripted --include-heldout \
  --task held-01-checksum,held-04-roman-to-int --vanta-bin ./vanta
```

Useful flags: `--tasks <dir>`, `--track a|b|both`, `--langs vanta,python,rust`,
`--category`, `--task`, `--limit`, `--seed`, `--repairs N`,
`--case-timeout`, `--agent-timeout`, `--model <label>`, `--out <dir>`,
`--keep-sandboxes=false`.

## Running a real agent (Track A and B)

The harness invokes any external command as the agent:

```sh
/tmp/agentbench --track both --langs vanta,python,rust \
  --agent custom --agent-cmd 'my-agent --taskdir {taskdir} --lang {lang} --turn {turn}' \
  --model 'my-agent/model-x' --repairs 2 --seed 1 \
  --vanta-bin ./vanta --out agentbench-results/run1
```

Placeholders (shell-quoted, substituted before `sh -c`): `{taskdir}`,
`{lang}`, `{turn}`, `{phase}` (`execute`|`choose`), `{prompt}` (path to the
prompt file for this phase), `{failure}` (path to the failure file on repair
turns, empty otherwise), `{choice}` (chosen language, execute phase only),
`{taskid}`. The same values are exported as `AGENTBENCH_*` environment
variables. The command runs with cwd = sandbox. Contract:

- **Execute phase:** read `{prompt}` (+ `DOCS.md` in the sandbox; read
  `{failure}` too when non-empty on repair turns) and create the entrypoint
  file in `{taskdir}`. Additional helper files in the sandbox are carried
  into each test case.
- **Choose phase (Track B only):** read `{prompt}` (`CHOICE.md`, languages in
  randomized order) and write exactly one language name into
  `{taskdir}/choice.txt`.
- **Tokens:** print a line `AGENTBENCH_TOKENS=<n>` to stdout to report usage.
  Without it the harness records a chars/4 estimate over prompt + agent
  stdout/stderr, flagged `"tokens_estimated": true`.

Sandboxes contain only `prompt.md`, `DOCS.md` (execute phase), `CHOICE.md`
(choose phase), and whatever the agent writes. Reference solutions and hidden
tests are never copied in. Note: the sandbox is a plain directory, not an OS
isolation boundary — run untrusted agents in a container/VM if that matters.

## Results

Each run writes `<out>/results.jsonl` (one record per task/track/language,
`schema_version: 1`) and `<out>/summary.md` (pass rates by
language/category, repair turns, tokens, elapsed, peak RSS, Track B choice
rates, failure-category counts). Records include `pass_at_1`, `passed_final`,
`turns`, `repair_turns`, `tokens`/`tokens_estimated`, `elapsed_ms`,
`peak_rss_kb` (`ru_maxrss` from `wait4`), `failure_kind`, `failure_category`,
and for Track B `language_order` + `choice`.

## Fairness rules

- Same prompt text for every language; only the entrypoint filename differs.
- Equivalent docs: one bundle per language (`docs/<lang>.md`), same purpose
  and scope, copied into every sandbox for that language.
- Same budgets for every language: `--repairs`, `--agent-timeout`,
  `--case-timeout`, token guidance in `metadata.yaml`; same hidden tests.
- Toolchains are the stock ones (`vanta run`, `python3`, `rustc -O` single
  file, stdlib only for Rust) — no language gets extra libraries.
- Track B order is randomized per task from `--seed` (deterministic given the
  seed); language descriptions in the choice prompt are identical in form.
- Agents never see `tests/` or `reference/`; sandboxes are assembled from
  `prompt.md` + docs only. The scripted/demo agents that copy references are
  validation devices and must never be reported as agent performance.

## Held-out tasks

`tasks/heldout/` holds 6 tasks excluded from every default run. They run only
with `--include-heldout` (filter with `--task held-...` as above). Use them
for confirmatory runs after tuning prompts/agents on the main 100; once a
held-out task has been used for a decision, treat it as public.

## Failure categorization (decision-rule mapping)

Every failed record carries a `failure_category` from this fixed table,
mapped deterministically from the observed failure kind + captured text
(`classify` in `cmd/agentbench/main.go`). It is a heuristic over observable
output, not ground truth about an agent's reasons:

| category | mapped from |
|---|---|
| `setup_friction` | missing entrypoint/toolchain, agent launch failure/timeout, invalid or missing Track B choice |
| `unfamiliar_syntax` | compile diagnostics naming an unknown variable/method/member ("has no method", "undefined variable", "did you mean", …) |
| `missing_library` | import/module resolution failures ("No module named", "unresolved import", …) |
| `compiler_failure` | other compile/startup/runtime errors (type errors, crashes) |
| `slow_feedback` | the submitted program exceeds the per-case timeout |
| `inadequate_docs` | program runs cleanly but output is wrong after all repair turns (proxy bucket for spec/docs ambiguity) |

## Validation (harness smoke, 2026-12-10, this machine)

Reference-agent runs proving the harness end-to-end and that the tasks are
solvable as specified. These numbers describe the references/harness, **not**
any coding agent:

| run | result | time |
|---|---|---|
| Track A scripted, Vanta, all 100 tasks | 100/100 pass@1, 100/100 final | ~2.7 s |
| Track A scripted, Python, 41 reference tasks | 41/41 final | ~5.2 s |
| Track A scripted, Rust, 14 reference tasks | 14/14 final | ~29.8 s (rustc per task) |
| Track B scripted (seed 7, 6 tasks, all 3 languages) | 6/6 final; orders varied per task, choices recorded | — |
| Track A scripted, held-out, Vanta (6 tasks) | 6/6 final | — |
| External `--agent-cmd` demo agent (Track A+B, 3 tasks × vanta/python) | 9/9 final | — |
| Repair demo (broken first attempt → fixed on repair turn 1) | pass@1=false, final=true, repair_turns=1 | — |
| `go test ./src/tools/agentbench/cmd/agentbench/` | pass (classify, float-tolerance, ordering, substitution, token parsing) | — |

No frontier-model evaluation was run here (no API keys in this environment);
the harness is runnable end-to-end locally with any `--agent-cmd`.

## Regenerating tasks

`python3 src/tools/agentbench/tools/generate_tasks.py` rewrites `tasks/` (100 +
6 held-out) from the task definitions and oracles in that file. Edit task
definitions there, regenerate, and re-run the Vanta smoke above — the smoke
must stay at 100% (references are validation that tasks are solvable today).
