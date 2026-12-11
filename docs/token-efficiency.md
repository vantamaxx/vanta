# Token efficiency (P1) — measurement and honest findings

How much context does it cost to write a program in Vanta, learn what
you need from the docs, see an error, and fix it — compared with
Python and Rust? This document answers that with measurements, not
character-count folklore. Run it yourself:

```sh
src/bootstrap/token-efficiency.sh        # builds everything, verifies equivalence, prints the report
go run ./src/tools/tokenbench -vanta ./vanta    # report only (build vanta first: go build -o vanta .)
go test ./src/tools/tokenbench/
go run ./src/tools/tokenbench --json     # machine-readable report
go run ./src/tools/tokenbench path/to/file ...   # count arbitrary files
```

Numbers below are from a run at HEAD `b2e2370` (2026-12-11). They are
reproducible: the script rebuilds `vanta` and `tokenbench` from this
tree, checks every `.vanta` example, diffs stdout across languages,
then prints the tables pasted here.

## Principle

Compare **equivalent programs**, not character counts. Every pair in
`examples/tokeneff/` carries the same spec header and must produce
byte-identical stdout:

| program | spec | expected stdout |
|---|---|---|
| `fib` | print `fib(20)`, recursively, `fib(0)=0`, `fib(1)=1` | `6765` |
| `sieve` | primes ≤ 50 by trial division, space-separated, one line | `2 3 5 … 47` |
| `csvsum` | sum the `amount` column of an embedded CSV, splitting on commas by hand (header skipped) | `12` |
| `httpget` | GET `argv[1]` (plain http, assumed present), print `<status> <body length>`; body assumed ASCII | `200 17` against the local test server used to verify it |

And measure the whole loop, not just code: the **documentation
payload** an agent must load, the **diagnostic payload** it receives
per error, and a **repair turn** (diagnostic + patch). For small
programs the code itself is the smallest of these — that is one of
the findings.

## Methodology

**Exact counts** (always reported): bytes = UTF-8 length; chars =
Unicode code points; words = whitespace-separated fields; lines =
newline count with a final unterminated line counting as a line.

**Estimated tokens** (`est_tokens*`): a documented BPE-approximation
heuristic, `bpe-approximation/heuristic-v1` in
`src/tools/tokenbench/main.go` (`estimateTokens`): a maximal
letter/digit/underscore run costs `ceil(runes/4)` (an all-digit run
`ceil(digits/3)`); each newline costs 1; a space/tab run costs
`ceil(run/4)`; common operator digraphs (`==`, `->`, `=>`, `::`,
`//`, `..`, …) cost 1; every other rune costs 1. **This is an
approximation of BPE chunking, not a tokenizer.** tiktoken is not
available to this zero-dependency Go tool, and no number in this
document is claimed as an exact tokenizer count. Ratios between
languages are far more trustworthy than absolute `est_tokens*`
values, because the same heuristic bias applies to all three.
Byte ratios (exact) track the estimate ratios closely in every row
below, which is a sanity check on the heuristic, not a proof.

**Documentation payloads:** `AGENTS.md`, `VANTA_SPEC.md`, `llms.txt`
as shipped. An agent does not necessarily load all three; the point
is the size of each lever if it does.

**Diagnostics:** five broken sources (undefined name with a
did-you-mean, type mismatch, assignment to an immutable, syntax
error, bad operand types), each measured twice with the built
`vanta` binary: `vanta check <file>` (text) and
`vanta check --json <file>`. Files are invoked by basename from
their own directory so neither rendering is inflated by a long
absolute temp path. With no binary available the tool falls back
to embedded fixtures captured at `b2e2370` (marked `live: no`).

**Repair-turn model:** one turn = one diagnostic payload + one
patch payload, where the patch is the compact JSON edit
`{"schema":"tokenbench-patch/1","file":…,"edits":[{"old":…,"new":…}]}`
an agent would emit. The script verifies every fixture's fixed
source passes `vanta check`, so the patch modelled is one that
actually repairs. This is a **lower-bound payload model**: it
excludes the system prompt, any docs context, and model reasoning,
so a real repair turn costs more — but the diagnostic-vs-patch
split and the text-vs-JSON delta are what the model isolates.

**Fairness choices, stated plainly:** all three languages hand-split
the CSV (Python's `csv` module or Vanta's `csv` package would change
the counts and is a different comparison); Rust has no HTTP client
in std, so `httpget.rs` speaks HTTP/1.0 over `TcpStream` by hand —
that cost is real for std-only Rust and is discussed below, not
hidden; the identical spec header comment is included in every
file (it is part of what an agent reads/writes) and inflates all
three equally.

## Results

### Equivalent programs

| program | lang | bytes | chars | words | lines | est_tokens* | bytes/vanta | est/vanta |
|---|---|---:|---:|---:|---:|---:|---:|---:|
| csvsum | vanta | 399 | 399 | 63 | 13 | 219 | 1.00 | 1.00 |
| csvsum | python | 370 | 370 | 55 | 11 | 204 | 0.93 | 0.93 |
| csvsum | rust | 503 | 503 | 69 | 15 | 273 | 1.26 | 1.25 |
| fib | vanta | 208 | 208 | 37 | 11 | 127 | 1.00 | 1.00 |
| fib | python | 186 | 186 | 30 | 10 | 114 | 0.89 | 0.90 |
| fib | rust | 230 | 230 | 41 | 13 | 144 | 1.11 | 1.13 |
| httpget | vanta | 337 | 337 | 48 | 9 | 182 | 1.00 | 1.00 |
| httpget | python | 385 | 385 | 52 | 11 | 202 | 1.14 | 1.11 |
| httpget | rust | 1044 | 1044 | 119 | 29 | 555 | 3.10 | 3.05 |
| sieve | vanta | 393 | 393 | 75 | 18 | 217 | 1.00 | 1.00 |
| sieve | python | 377 | 377 | 69 | 14 | 214 | 0.96 | 0.99 |
| sieve | rust | 562 | 562 | 86 | 21 | 300 | 1.43 | 1.38 |

### Documentation payloads

| path | bytes | chars | words | lines | est_tokens* |
|---|---:|---:|---:|---:|---:|
| AGENTS.md | 9,238 | 9,170 | 1,255 | 160 | 4,839 |
| VANTA_SPEC.md | 18,935 | 18,913 | 2,932 | 134 | 10,245 |
| llms.txt | 3,349 | 3,334 | 356 | 39 | 1,570 |

### Diagnostics: same errors, text vs `--json` (live capture)

| error | text bytes | json bytes | json/text | text est* | json est* |
|---|---:|---:|---:|---:|---:|
| undefined | 112 | 447 | 3.99 | 63 | 248 |
| type_mismatch | 117 | 352 | 3.01 | 68 | 192 |
| immutable | 105 | 319 | 3.04 | 62 | 176 |
| syntax | 84 | 292 | 3.48 | 49 | 163 |
| operator | 135 | 328 | 2.43 | 72 | 174 |

### Repair-turn model (diagnostic + patch)

| repair | patch bytes | turn via text | turn via json | json/text | via text est* | via json est* | fixed checks |
|---|---:|---:|---:|---:|---:|---:|---|
| undefined | 111 | 223 | 558 | 2.50 | 129 | 314 | ok |
| type_mismatch | 125 | 242 | 477 | 1.97 | 147 | 271 | ok |
| immutable | 109 | 214 | 428 | 2.00 | 132 | 246 | ok |
| syntax | 99 | 183 | 391 | 2.14 | 115 | 229 | ok |
| operator | 119 | 254 | 447 | 1.76 | 154 | 256 | ok |

## Findings

**Code: Vanta loses narrowly to Python on the three algorithm
programs, beats Rust everywhere, and wins HTTP.** Python is
0.89–0.99× Vanta on fib/sieve/csvsum. The reasons are visible in
the sources: Vanta pays for `let mut` declarations, explicit
parameter/result types (`(n: int) -> int`), and braces where
Python's indentation and untyped signatures cost less; the
identical spec header dilutes all ratios toward 1.00. None of
these programs needs the types — they are there because annotated
Vanta is the idiomatic way to write the checker-friendly form an
agent would be taught. Unannotated Vanta would close most of the
fib gap, at the price of the ownership/type guarantees the
diagnostics below rely on. Rust is 1.11–1.43× Vanta on the
algorithm programs (`i64`, `Vec<String>` plumbing, `.collect()`,
`to_string()`, `println!` format strings, semicolons, `main`
boilerplate) — the usual Rust verbosity, measured rather than
asserted.

**HTTP is where the stdlib decides the token count.** Vanta's
`http.get(url)` makes `httpget` 9 lines; Python's
`urllib.request` needs imports plus a `with` block (Vanta 0.88×
Python by bytes — Python's `requests` library, an external
dependency, would reverse this); std-only Rust must hand-roll
HTTP/1.0 over `TcpStream` — URL split, request formatting,
response parsing — at 3.10× Vanta. That is not a Rust language
flaw, it is a stdlib-surface fact, and it is exactly the kind of
cost "token efficiency" should count: tokens spent on plumbing
that Vanta/Python clients absorb.

**Documentation dwarfs the code.** The three shipped docs total
~31.5 KB (16,654 est_tokens*); `VANTA_SPEC.md` alone (~10,245
est*) is roughly **80× the estimated size of `fib.vanta`** (127).
For programs of this size, *which docs an agent loads matters an
order of magnitude more than which syntax it writes in.* The
cheapest doc (`llms.txt`, 1,570 est*) is 15% of the spec; an agent
that can start from the index and fetch the one relevant spec
section beats any syntax-level saving measured here. This is the
strongest argument for keeping `llms.txt` small and the spec
sectioned — and a reason to treat doc payloads as a first-class
budget in agent harnesses, not a fixed overhead nobody measures.

**`--json` diagnostics cost 2.4–4.0× the text rendering — per
payload.** Key names, the duplicated span (diagnostic + edit),
and file paths dominate. In the repair model that is a 1.76–2.50×
more expensive turn. The honest counterweight: the JSON undefined-name
diagnostic carries a machine-usable `edit` (the did-you-mean
replacement) and stable codes/spans, so a *programmatic* consumer
can apply the fix without parsing prose; if that saves a whole
repair turn it pays for itself, and if the agent only needed a
human-readable message it does not. For these five single-error
fixtures the text form already contains the message, source
excerpt, caret, and (for the undefined name) the suggestion, so
text is sufficient and cheaper. Recommendation: default agent
loops to text diagnostics; offer `--json` where a tool consumes
structured edits/codes. Do not claim JSON is "more token-efficient"
in general — on this evidence it is the opposite per payload, and
only wins if it eliminates turns, which this payload model does
not measure.

**Repair turns are cheap relative to docs — if the first attempt
is close.** A modelled turn is 183–558 bytes (115–314 est*),
i.e. roughly 5–17% of loading `llms.txt` once. The token risk in a repair
loop is not the per-turn payload, it is *turn count* driven by
docs quality and diagnostic quality. That is why the undefined-name
fixture's did-you-mean (present in both renderings) and the
immutable-assignment message (`declare it with 'let mut'`) matter
more than their byte size: each names the fix.

## Limitations

- Four tiny programs. Ratios will differ for larger, idiomatic
  programs (error handling, iterators, string formatting);
  the harness — not these four rows — is the deliverable. Add a
  pair by dropping `<stem>.vanta/.py/.rs` into
  `examples/tokeneff/` (discovery is automatic) with identical
  specs and stdout, and re-run the script.
- `est_tokens*` is the heuristic-v1 approximation described above.
  Byte/char/word counts are exact; treat absolute token estimates
  as ±(heuristic error) and ratios as the result.
- Diagnostics are five single errors from `check`. Multi-error
  reports, runtime errors, and build (`--opt`) failures have
  different size profiles that this measurement does not cover.
- The repair model counts payloads only. It does not model how
  often text vs JSON actually leads to a successful patch, which
  is an agent-benchmark question (`src/tools/agentbench`), not a
  payload question.
- `httpget` equivalence was verified against a local HTTP server
  returning a fixed ASCII body (all three printed `200 17`);
  the script checks the Vanta file and diffs the offline pairs,
  and does not itself start a server.

## Files

- `src/tools/tokenbench/main.go` — the tool (`countText`,
  `estimateTokens`, fixtures, capture, report). Zero external deps.
- `src/tools/tokenbench/main_test.go` — pins the estimator by
  hand-computed cases and guards fixture patches (applying each
  patch reproduces its fixed source) and fallback JSON validity.
- `src/bootstrap/token-efficiency.sh` — builds both binaries,
  runs tool tests, verifies `check` + stdout equivalence, prints
  the text and `--json` reports.
- `examples/tokeneff/{fib,sieve,csvsum,httpget}.{vanta,python,rust}`
  — the equivalent pairs.
