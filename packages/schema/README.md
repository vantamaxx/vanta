# schema

Typed JSON validation against schema values, with a structured error list
that carries a path (`$.user.name`, `$[2]`) for every failure. Also infers
a schema from an example value, which is a handy way to bootstrap one.

```
vanta get schema
```

## Usage

```vanta
import "schema"
import "json"

let s = {"type": "object", "required": ["name", "age"], "fields": {
    "name": {"type": "string"},
    "age":  {"type": "int", "minimum": 0},
    "tags": {"type": "array", "items": {"type": "string"}},
}}
let errs = schema.validate(s, json.parse("{\"name\":\"ada\",\"age\":36}"))
// errs == []  (valid); extra fields are allowed unless "additional": false

schema.assert_valid(s, value)     // throws listing every error
schema.validate_json(s, text)     // parse + validate; parse errors land at "$"
schema.infer(example)             // {"type":"object","required":[...],...}
```

A schema is a map — or a bare type-name string like `"string"` — with a
`"type"` of `string`, `int`, `float`, `number` (int or float), `bool`,
`array`, `object`, `null` or `any`. Constraint keys: object `required`,
`fields`, `additional`; array `items`, `min_items`, `max_items`; string
`min_length`, `max_length`; number `minimum`, `maximum`. An empty map is
`any`. `int` accepts only ints (integral JSON numbers parse to int);
`float` and `number` accept both.

| Function | Returns |
| --- | --- |
| `validate(s, v)` | `list<SchemaError>` (`{path, message}`), empty when valid |
| `validate_json(s, text)` | same, after `json.parse` |
| `is_valid(s, v)` | `bool` |
| `assert_valid(s, v)` | `v`, or throws listing all errors |
| `infer(v)` | a schema value describing `v` (all map keys required) |
| `format_errors(errs)` | one `path: message` per line |
