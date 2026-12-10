# cli

Command-line parsing for Vanta programs: typed flags (bool, int, float,
string) with long and short names, positionals (required, optional and
variadic), subcommands, defaults, required flags, generated `--help`, and
clear error messages with conventional exit codes (0 for `--help` and
`--version`, 2 for usage errors).

```
vanta get cli
```

## Usage

```vanta
import "cli"

fn main() {
    let app = cli.command("greet", "Print a greeting")
        .with_version("1.0.0")
        .flag_bool("shout", "s", "Upper-case the greeting")
        .flag_int("times", "n", 1, "How many times to greet")
        .flag_str("greeting", "g", "hello", "The word to use")
        .arg("name", "Who to greet")
    let p = cli.run(app, ["--times=2", "-s", "ada"])  // use os.args in a real program
    let mut line = "${p.get_str("greeting")}, ${p.arg("name")}"
    if p.get_bool("shout") {
        line = line.upper()
    }
    for _ in 0..p.get_int("times") {
        print(line)
    }
}

main()
```

`cli.run` prints help or an error and exits; `cli.parse` returns a
`Result<Parsed, CliError>` instead, for programs (and tests) that want to
handle errors themselves. `cli.help(cmd)` renders the help text.

Accepted syntax: `--name value`, `--name=value`, `-n value`, `-nvalue`,
`-n=value`, bundled short bools (`-abc`), `--no-<bool>`, `--` to end flag
parsing, and negative numbers as values. Flags of a parent command stay
valid after a subcommand name. Unknown flags and commands get a
"did you mean" hint.

| Builder (on `Command`) | Meaning |
| --- | --- |
| `flag_bool(name, short, help)` | `--name` / `-s`, false by default |
| `flag_int` / `flag_float` / `flag_str(name, short, default, help)` | typed value flags |
| `require(name)` | the flag must be given |
| `arg(name, help)` / `opt_arg(name, default, help)` / `rest_args(name, help)` | positionals |
| `sub(command)` | add a subcommand |
| `with_version(v)` | enable `--version` |

Read results with `get_bool`, `get_int`, `get_float`, `get_str`, `has`
(was the flag given explicitly), `arg(name)`, `p.rest` and `p.command()`
(the subcommand path, e.g. `"todo add"`).

See `examples/todo.vt` for a program with subcommands.
