# llm

An OpenAI-compatible chat-completions client over the stdlib `http`
module: explicit timeout (bounded by the stdlib client's fixed 30s
per-request timeout), bounded retries on 408/429/5xx and transport
errors, and pure request/response functions that are unit-tested
without any network.

```
vanta get llm
```

## Credentials

The API key is read **only** from the environment variable you name when
building the client — `llm.new_client(base_url, model, "OPENAI_API_KEY")`
reads `OPENAI_API_KEY`, nothing else. The key is never stored on the
client, never a literal in this package, and never logged: errors name
the variable, not the value. If the variable is unset, `chat` throws
before any network call:

```
llm: API key environment variable OPENAI_API_KEY is not set (set
OPENAI_API_KEY in your environment; llm reads only that variable)
```

## Usage

```vanta
import "llm"

let cli = llm.new_client("https://api.openai.com/v1", "gpt-4o-mini", "OPENAI_API_KEY")
let cli = llm.with_retries(llm.with_timeout(cli, 20.0), 3)
let reply = llm.chat(cli, [
    llm.system("Be brief."),
    llm.user("Say hello"),
])
print(reply)
```

| Function | Notes |
| --- | --- |
| `new_client(base, model, key_env)` | timeout 30s, 2 retries |
| `with_timeout(c, s)`, `with_retries(c, n)` | copies; `0 < s <= 30` enforced |
| `message/system/user/assistant(role, text)` | wire message maps |
| `endpoint(c)`, `build_body(c, msgs)`, `auth_headers(key)` | pure |
| `parse_response(body)`, `parse_usage(body)` | pure; throws naming the missing piece |
| `is_retryable_status(s)` | 408, 429, 500, 502, 503, 504 |
| `resolve_key(c)` | env lookup, throws naming the variable |
| `chat_via(c, msgs, transport)` | testable core; transport `(url, body, headers) -> {"status","body"}` |
| `chat(c, msgs)` | `chat_via` over `http.post` |

## Tests

`llm_test.vt` uses fake transports and never touches the network. The
key-env branches need the variable set or unset respectively:
`./vanta test packages/llm` exercises the missing-key error;
`VANTA_LLM_TEST_KEY_UNSET_9f3=fake ./vanta test packages/llm` exercises
the fake-transport success/retry paths. There is no live-API test in
this package — `examples/demo.vt` shows the same fake-transport flow
end to end.
