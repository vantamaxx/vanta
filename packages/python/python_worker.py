#!/usr/bin/env python3
"""Vanta `python` package worker: JSON-lines bridge to a python3 process.

This is a *subprocess* bridge, not libpython embedding: Vanta spawns one
`python3 python_worker.py` process per session (see python.vt) and talks to
it over a loopback TCP connection (or stdio) using one JSON object per line.

Transports (same request/response shapes on both):
  stdio (default): read request lines from stdin, write response lines to
                   stdout until EOF.  Manual/batch use, e.g.
                   `printf '%s\\n' '{"op":"eval","expr":"1+1"}' | python3 python_worker.py`
  TCP:             --port-file PATH binds 127.0.0.1 on an ephemeral port,
                   writes the chosen port (decimal, newline-terminated) to
                   PATH, accepts ONE connection and serves it until EOF or
                   an {"op":"shutdown"} request. This is what python.vt uses
                   for long-lived sessions: one process, shared globals, so
                   state set by `exec` persists across later requests.

Requests (one JSON object per line; `id` is echoed back):
  {"op":"call","module":"math","func":"sqrt","args":[16.0],"id":1}
      import module, traverse func ("a.b.c" attribute path allowed), call
      with *args.  module may be "builtins".
  {"op":"eval","expr":"x+1","vars":{"x":1},"id":2}
      evaluate expr with the session globals as globals and vars as locals.
  {"op":"exec","code":"counter = 41","id":3}
      execute statements in the session globals (persists in a session);
      result is null.  Optional "vars" merges into the globals first.
  {"op":"shutdown","id":4}
      reply ok, then exit (TCP mode; in stdio mode EOF ends the worker).

Responses (one JSON object per line):
  {"id":1,"ok":true,"result":<value>}
  {"id":2,"ok":false,"error":{"type":"ZeroDivisionError",
                               "message":"division by zero",
                               "traceback":"..."}}

Value conversion (result values; request args arrive already JSON-native):
  None/bool/int/float/str  pass through (non-finite floats are an error:
                           JSON has no Infinity/NaN and Vanta's
                           json.stringify rejects them too)
  list/tuple               -> JSON array (recursively)
  set/frozenset            -> JSON array (order unspecified)
  dict                     -> JSON object; str keys pass, int keys become
                           their decimal string, other key types are an error
  bytes/bytearray          -> str decoded UTF-8/surrogateescape
  numpy array/scalar       -> .tolist() recursively (so np.arange(4) comes
                           back as [0, 1, 2, 3] and np.float64(1.5) as 1.5)
  anything else            -> TypeError ("unsupported Python type ..."),
                           reported as a structured error result.
Depth is capped (100) so self-referential structures error instead of
hanging.  Exceptions raised by the *called* Python code (including
BaseException subclasses such as SystemExit from exit()) are caught and
reported as structured errors; the worker keeps serving afterwards.
The worker prints nothing to its stdout except protocol responses (stdio
mode); diagnostics go to stderr.
"""

import argparse
import array as _pyarray
import base64
import importlib
import json
import math
import socket
import sys
import traceback

MAX_DEPTH = 100
MAX_TRACEBACK_CHARS = 4000


def convert(obj, depth=0):
    """Convert a Python result value to a JSON-native value (see module doc)."""
    if depth > MAX_DEPTH:
        raise TypeError("python worker: result nested too deeply "
                        "(possible self-referential structure)")
    if obj is None or isinstance(obj, (bool, int, str)):
        return obj
    if isinstance(obj, float):
        if not math.isfinite(obj):
            raise ValueError("python worker: non-finite float %r cannot "
                             "cross the JSON bridge" % (obj,))
        return obj
    if isinstance(obj, (bytes, bytearray)):
        return bytes(obj).decode("utf-8", "surrogateescape")
    if isinstance(obj, (list, tuple)):
        return [convert(v, depth + 1) for v in obj]
    if isinstance(obj, (set, frozenset)):
        return [convert(v, depth + 1) for v in obj]
    if isinstance(obj, dict):
        out = {}
        for k, v in obj.items():
            if isinstance(k, str):
                key = k
            elif isinstance(k, int) and not isinstance(k, bool):
                key = str(k)
            else:
                raise TypeError("python worker: unsupported dict key type %s "
                                "(keys must be str or int)"
                                % type(k).__name__)
            out[key] = convert(v, depth + 1)
        return out
    mod = type(obj).__module__ or ""
    if mod == "numpy" or mod.startswith("numpy."):
        # numpy scalar or ndarray: tolist() yields plain Python values.
        return convert(obj.tolist(), depth + 1)
    raise TypeError("python worker: unsupported Python type returned: %s "
                    "(return None/bool/int/float/str/bytes/list/tuple/set/"
                    "dict, or a numpy array/scalar via .tolist())"
                    % type(obj).__name__)



def _decode_buffers(obj, depth=0):
    """Decode {"__f64b64": ...} markers in request args into float64 arrays
    (numpy when available, else array.array('d')). Other values pass
    through recursively (lists/dicts)."""
    if depth > MAX_DEPTH:
        raise TypeError("python worker: request nested too deeply")
    if isinstance(obj, dict) and len(obj) == 1 and "__f64b64" in obj:
        raw = base64.b64decode(obj["__f64b64"])
        try:
            import numpy as _np
            return _np.frombuffer(raw, dtype="<f8").copy()
        except ImportError:
            a = _pyarray.array("d")
            a.frombytes(raw)
            return a
    if isinstance(obj, list):
        return [_decode_buffers(v, depth + 1) for v in obj]
    if isinstance(obj, dict):
        return {k: _decode_buffers(v, depth + 1) for k, v in obj.items()}
    return obj


def _encode_result(obj):
    """Top-level result encoding: float64 buffers cross as
    {"__f64b64": ...} (raw little-endian bytes, base64) instead of a
    JSON number list; everything else goes through convert()."""
    mod = type(obj).__module__ or ""
    if mod == "numpy" or mod.startswith("numpy."):
        import numpy as _np
        arr = _np.asarray(obj)
        if arr.dtype == _np.float64:
            return {"__f64b64": base64.b64encode(arr.tobytes()).decode("ascii")}
    if isinstance(obj, _pyarray.array) and obj.typecode == "d":
        return {"__f64b64": base64.b64encode(obj.tobytes()).decode("ascii")}
    return convert(obj)


class Worker:
    def __init__(self):
        # Session globals: exec() mutations here persist across requests.
        self.globals = {"__name__": "__vanta_python__"}

    def handle(self, req):
        """Handle one request dict; return the response dict."""
        rid = req.get("id")
        op = req.get("op")
        try:
            if op == "call":
                result = self._call(req)
            elif op == "eval":
                result = self._eval(req)
            elif op == "exec":
                result = self._exec(req)
            elif op == "shutdown":
                return {"id": rid, "ok": True, "result": None}
            else:
                raise ValueError("python worker: unknown op %r (want "
                                 "call|eval|exec|shutdown)" % (op,))
            return {"id": rid, "ok": True, "result": _encode_result(result)}
        except BaseException as exc:  # keep serving after called-code errors
            return {"id": rid, "ok": False,
                    "error": {"type": type(exc).__name__,
                              "message": str(exc),
                              "traceback": traceback.format_exc()[
                                  -MAX_TRACEBACK_CHARS:]}}

    def _call(self, req):
        module_name = req.get("module")
        func = req.get("func")
        args = req.get("args", [])
        if not isinstance(module_name, str) or not module_name:
            raise ValueError("python.call: module must be a non-empty string")
        if not isinstance(func, str) or not func:
            raise ValueError("python.call: func must be a non-empty string")
        if not isinstance(args, list):
            raise TypeError("python.call: args must be a list, got %s"
                            % type(args).__name__)
        obj = importlib.import_module(module_name)
        for part in func.split("."):
            obj = getattr(obj, part)
        return obj(*_decode_buffers(args))

    def _eval(self, req):
        expr = req.get("expr")
        if not isinstance(expr, str):
            raise ValueError("python.eval: expr must be a string")
        vars_ = req.get("vars") or {}
        if not isinstance(vars_, dict):
            raise TypeError("python.eval: vars must be an object/map")
        return eval(expr, self.globals, _decode_buffers(dict(vars_)))

    def _exec(self, req):
        code = req.get("code")
        if not isinstance(code, str):
            raise ValueError("python.exec: code must be a string")
        vars_ = req.get("vars") or {}
        if not isinstance(vars_, dict):
            raise TypeError("python.exec: vars must be an object/map")
        if vars_:
            self.globals.update(vars_)
        exec(code, self.globals)
        return None


def serve_lines(readline, write_line, worker):
    """Serve requests until EOF or an explicit shutdown op. Returns reason."""
    while True:
        line = readline()
        if not line:
            return "eof"
        line = line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
            if not isinstance(req, dict):
                raise ValueError("request must be a JSON object")
        except BaseException as exc:
            resp = {"id": None, "ok": False,
                    "error": {"type": type(exc).__name__,
                              "message": "python worker: bad request line: %s" % (exc,),
                              "traceback": traceback.format_exc()[-MAX_TRACEBACK_CHARS:]}}
            write_line(json.dumps(resp))
            continue
        resp = worker.handle(req)
        write_line(json.dumps(resp, allow_nan=False))
        if req.get("op") == "shutdown":
            return "shutdown"


def serve_stdio(worker):
    out = sys.stdout

    def write_line(s):
        out.write(s + "\n")
        out.flush()

    return serve_lines(sys.stdin.readline, write_line, worker)


def serve_tcp(args, worker):
    srv = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    srv.bind((args.host, 0))
    srv.listen(1)
    port = srv.getsockname()[1]
    if args.port_file:
        with open(args.port_file, "w", encoding="utf-8") as fh:
            fh.write("%d\n" % port)
    conn, _addr = srv.accept()
    srv.close()
    try:
        rfile = conn.makefile("r", encoding="utf-8", newline="\n")
        wfile = conn.makefile("w", encoding="utf-8", newline="\n")

        def write_line(s):
            wfile.write(s + "\n")
            wfile.flush()

        return serve_lines(rfile.readline, write_line, worker)
    finally:
        conn.close()


def main():
    parser = argparse.ArgumentParser(
        description="Vanta python package worker (JSON-lines over stdio or TCP)")
    parser.add_argument("--host", default="127.0.0.1",
                        help="TCP bind host (default 127.0.0.1; loopback only)")
    parser.add_argument("--port-file", default="",
                        help="if set, serve one TCP client on an ephemeral "
                             "port and write the port to this file")
    args = parser.parse_args()
    worker = Worker()
    if args.port_file:
        serve_tcp(args, worker)
    else:
        serve_stdio(worker)
    return 0


if __name__ == "__main__":
    sys.exit(main())
