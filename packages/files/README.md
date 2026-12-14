# files

Recursive walks, glob matching, grep, tree summaries and copy/move
helpers, built only on the stdlib `os`/`io` modules — no shelling out
to `cp`/`mv`/`grep`, so everything goes through the same sandbox
checks as any other `os`/`io` use.

```
vanta get files
```

## Usage

```vanta
import "files"

for e in files.walk_files("src") {
    print(e.path, files.human_size(e.size))
}
for h in files.grep("src", "TODO") {
    print("${h.path}:${h.line}: ${h.text}")
}
print(files.tree("src"))
files.move_tree("old", "new")
```

| Function | Meaning |
| --- | --- |
| `walk(root) -> list<Entry>` | all entries below root, depth-first sorted; a file root yields itself; missing root throws |
| `walk_files(root)` / `walk_dirs(root)` | filtered walks |
| `summary(root) -> Summary { files, dirs, bytes }` | counts below root (root not counted) |
| `glob_match(pattern, path) -> bool` | pure matcher (below) |
| `glob(root, pattern) -> list<string>` | matching paths below root, matched against the full joined path |
| `grep(root, needle) -> list<GrepHit>` | literal substring per line; `{path, line, text}` |
| `grep_re(root, pattern)` | same with a stdlib `re` (RE2) pattern |
| `grep_file(path, needle)` | grep one file (throws if unreadable) |
| `tree(root) -> string` | `tree`-style rendering with sizes |
| `copy_file(src, dst)` | binary-safe copy, creates parent dirs |
| `copy_tree(src, dst) -> int` | recursive copy/merge; returns files copied |
| `move_file(src, dst)` / `move_tree(src, dst) -> int` | copy + remove source |
| `human_size(n) -> string` | `"999 B"`, `"1.5 KiB"`, `"2 MiB"` |

`Entry { path, name, is_dir, size }` — `size` is the byte length for
files (measured by reading, see below) and 0 for directories.

## Notes and limits

- Glob: `*`, `?` and `[...]` (ranges, `[!...]` negation) match within
  one path segment; a `**` segment matches zero or more whole segments.
  Patterns are matched against the path exactly as given — include any
  root prefix (`glob("src", "src/**/*.vt")`).
- The stdlib has no `stat()`, so sizes are measured by reading files
  (binary-safe). Walking a very large tree reads every file once.
- There is no rename in stdlib `os`: moves are copy + delete (not
  atomic, cross-filesystem safe; a failed copy leaves the source
  untouched). Copying/moving a tree into itself throws.
- Symlinks are followed as directories and not specially detected; a
  walk deeper than 100 levels throws instead of looping forever.
- `grep` skips files it cannot read and treats input as text lines;
  binary files may produce odd lines.

See `examples/survey.vt`.
