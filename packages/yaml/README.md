# yaml

A YAML subset parser and emitter in pure Vanta. Values are plain Vanta
values: `map<string, any>` for mappings, `list<any>` for sequences, and
`string` / `int` / `float` / `bool` / `none` (null) for scalars — so
results compose with `json.stringify`, `schema`, and friends.

```
vanta get yaml
```

## Usage

```vanta
import "yaml"

let v = yaml.parse("host: localhost\nport: 8080\ntags: [web, prod]\n").unwrap()
print(v["host"], v["port"])
print(yaml.write(v))
```

## Supported subset

- Block mappings and block sequences by indentation (spaces only; tabs
  for indentation are an error). A block sequence under a mapping key may
  sit at the same indent as the key.
- Flow collections on one line: `[1, 2]`, `{a: 1}`, nested.
- Plain scalars (including folded continuation lines), single-quoted
  (`''` escape) and double-quoted scalars (with `\n`, `\xHH`, `\uHHHH`,
  `\UHHHHHHHH`, … escapes).
- Literal `|` and folded `>` block scalars with `-`/`+` chomping and
  digit indentation indicators.
- Comments (`#` at line start or after whitespace, outside quotes).
- One document: an optional leading `---` line (or `--- value`) and a
  trailing `...` line are accepted.
- Scalar typing (YAML 1.2 core): `~`/`null` spellings → none;
  `true`/`false` spellings → bool (`yes`/`no`/`on`/`off` are *strings*);
  decimal, `0x`, `0o`, `0b` integers (underscores allowed; magnitudes
  beyond 2^53 become float); floats including `.inf` and `.nan`.
  Timestamps (e.g. `2024-01-15`) stay strings, as do leading-zero
  numbers such as `0123`.
- Non-string scalar keys are stringified into the map (`1:` → `"1"`,
  `true:` → `"true"`, `2.5:` → `"2.5"`).

## Not supported (clear errors, never guesses)

Anchors, aliases and merge keys (`&a`, `*a`, `<<`), tags (`!tag`),
directives (`%YAML …`), explicit keys (`? key`), flow collections
spanning lines, multiple documents, and non-scalar mapping keys.
Duplicate keys are errors.

## Emitter

`yaml.write(v)` emits block style, two-space indents, sorted mapping
keys, and a trailing newline. Strings that would not read back as
themselves are double-quoted — including multiline strings, which are
emitted on one line with `\n` escapes (valid YAML, and it round-trips).
Empty collections emit as `[]` / `{}`.

| Function | Meaning |
| --- | --- |
| `parse(text) -> Result<any, YamlError>` | subset parse; `YamlError { line, message }`, `error_string(e)` |
| `write(value) -> string` | block-style serialization as above |

See `examples/config.vt`.
