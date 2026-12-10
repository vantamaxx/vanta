# log

Leveled, structured logging with text (logfmt-style) or JSON-lines output.
Loggers are immutable values: `with`, `named`, `json`, `with_level` and
friends return a new logger, so a handler can attach request fields
without affecting anyone else. Levels and format can come from the
environment.

```
vanta get log
```

## Usage

```vanta
import "log"

let base = log.new().with_level("debug").without_time().to_stdout()
let l = base.named("api").with("port", 8080)
l.info("listening")                       // INFO  listening logger=api port=8080
l.with("path", "/users").debug("request")  // DEBUG request logger=api port=8080 path=/users
l.json().with("ms", 12.5).warn("slow")     // {"level":"warn","msg":"slow","logger":"api","port":8080,"ms":12.5}
```

`log.from_env()` reads `VANTA_LOG` (`debug`, `info`, `warn`, `error` or
`off`; default `info`) and `VANTA_LOG_FORMAT` (`text` or `json`).
`log.from_env_vars(level_var, format_var)` reads other variables.

Every level method returns the line it wrote, or `""` when the level is
filtered out, so a `silent()` logger makes output easy to test. Output goes
to stderr by default (`to_stdout()`, `to_stderr()`, `silent()` change the
sink). Values are rendered by type: strings are quoted in text output when
they contain spaces, `=` or quotes; numbers and booleans stay bare in JSON.
