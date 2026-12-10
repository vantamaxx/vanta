# router

An HTTP router on top of the `http` module: method and path patterns with
parameters (`/users/:id`) and wildcards (`/static/*path`), a middleware
chain, 404 and 405 handling (with an `Allow` header), HEAD falling back to
GET, JSON responses through the `json` module, and a 500 JSON body when a
handler throws.

```
vanta get router
```

## Usage

```vanta
import "router"
import "json"

let app = router.new()
    .get("/users/:id", fn(req: Request) -> Response {
        return router.json_response(200, {"id": req.params["id"] ?? ""})
    })
    .post("/users", fn(req: Request) -> Response {
        let body = json.parse(req.body)
        return router.json_response(201, {"created": body["name"] ?? ""})
    })
    .use(router.require_json)

// Drive it without a socket, e.g. in tests:
let resp = router.dispatch(app, router.request("GET", "/users/42", ""))
print("${resp.status} ${resp.body}")            // 200 {"id":"42"}
print(router.dispatch(app, router.request("DELETE", "/users/42", "")).status)  // 405

// Or serve it: "127.0.0.1:0" picks a free port.
let srv = router.serve(app, "127.0.0.1:0")
print("listening on " + str(srv.addr()))
srv.close()
```

Matching is segment by segment: a literal beats a `:param`, which beats a
`*wildcard`, left to right, regardless of registration order. Trailing and
repeated slashes are ignored.

| Function | Meaning |
| --- | --- |
| `new()`, `.get/.post/.put/.patch/.delete(pattern, handler)`, `.handle(method, pattern, handler)` | build a `Router` |
| `.use(mw)` | add middleware `fn(Request, fn(Request) -> Response) -> Response`; the first added is outermost |
| `dispatch(router, request)` | run middleware and handler; never throws |
| `request(method, target, body)`, `with_header`, `header` | build and inspect requests (`target` may carry a `?query`) |
| `text`, `json_response`, `error_json`, `response`, `set_header` | build responses |
| `serve(router, addr)` | start an `http.listen` server; `.addr()`, `.close()` |
| `logger_middleware`, `require_json` | ready-made middleware |

Limitations inherited from the `http` module: requests reaching `serve`
carry no query string (`req.query` is empty) and only the first value of
a repeated header.

See `examples/api.vt` for a small notes API (`vanta run examples/api.vt serve`).
