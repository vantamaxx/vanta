// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// SecHTTPMaxBody caps HTTP bodies read into memory by the http module (64 MiB).
// A variable only so tests can lower it.
var SecHTTPMaxBody int64 = 64 << 20

// SetSecHTTPMaxBody adjusts the body-size cap (tests/frontends in
// package main reach the compiler-package variable through this setter;
// a shim var copy would silently diverge).
func SetSecHTTPMaxBody(n int64) { SecHTTPMaxBody = n }

// SecHTTPClient is used for http.get/http.post: unlike http.DefaultClient it
// gives up on a stalled server instead of hanging the program forever.
var SecHTTPClient = &http.Client{Timeout: 30 * time.Second}

// Networking stdlib helpers shared by the interpreter and VM backends.
// (The native backend has its own copies in the prelude.)

// netListenMod / netDialMod implement the "net" module members.
func netListenMod(c *CallCtx, args []Value) (Value, error) {
	if err := c.checkSandboxNet(); err != nil {
		return nil, err
	}
	if err := needArgs("listen", args, 1); err != nil {
		return nil, err
	}
	addr, err := needString(args[0], "listen address")
	if err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, RtErr(Span{}, "net.listen: %v", err)
	}
	return &VListener{L: l}, nil
}

func netDialMod(c *CallCtx, args []Value) (Value, error) {
	if err := c.checkSandboxNet(); err != nil {
		return nil, err
	}
	if err := needArgs("dial", args, 1); err != nil {
		return nil, err
	}
	addr, err := needString(args[0], "dial address")
	if err != nil {
		return nil, err
	}
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return nil, RtErr(Span{}, "net.dial: %v", err)
	}
	return &VConn{C: conn, R: bufio.NewReader(conn)}, nil
}

func writeHTTPResponse(w http.ResponseWriter, respVal Value) {
	switch r := respVal.(type) {
	case nil:
		w.WriteHeader(200)
	case string:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(200)
		fmt.Fprint(w, r)
	case *VHTTPResponse:
		for k, v := range r.Headers.Snapshot() {
			if ks, ok := k.(string); ok {
				if vs, ok := v.(string); ok {
					w.Header().Set(ks, vs)
				}
			}
		}
		status := int(r.Status)
		if status == 0 {
			status = 200
		}
		w.WriteHeader(status)
		fmt.Fprint(w, r.Body)
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(200)
		fmt.Fprint(w, VantaStr(respVal))
	}
}

func HTTPDoRequest(method, url, body string, headers *VDict) (Value, error) {
	var bodyReader io.Reader
	if method == "POST" {
		bodyReader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, bodyReader)
	if err != nil {
		return nil, RtErr(Span{}, "http: %v", err)
	}
	if headers != nil {
		for k, v := range headers.Snapshot() {
			if ks, ok := k.(string); ok {
				if vs, ok := v.(string); ok {
					req.Header.Set(ks, vs)
				}
			}
		}
	}
	resp, err := SecHTTPClient.Do(req)
	if err != nil {
		return nil, RtErr(Span{}, "http request failed: %v", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, SecHTTPMaxBody+1))
	if err != nil {
		return nil, RtErr(Span{}, "http: reading body: %v", err)
	}
	if int64(len(b)) > SecHTTPMaxBody {
		return nil, RtErr(Span{}, "http: response body exceeds %d MiB limit", SecHTTPMaxBody>>20)
	}
	hdrs := newDict()
	for k, vs := range resp.Header {
		if len(vs) > 0 {
			hdrs.M[k] = vs[0]
		}
	}
	return &VHTTPResponse{Status: int64(resp.StatusCode), Headers: hdrs, Body: string(b), Proto: resp.Proto}, nil
}

func HTTPListenMod(c *CallCtx, args []Value) (Value, error) {
	if err := c.checkSandboxNet(); err != nil {
		return nil, err
	}
	if err := needArgs("listen", args, 2); err != nil {
		return nil, err
	}
	addr, err := needString(args[0], "http.listen address")
	if err != nil {
		return nil, err
	}
	handler := args[1]
	hctxBase := c
	var handlerMu sync.Mutex
	var wg sync.WaitGroup
	mux := http.NewServeMux()
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		bodyBytes, rerr := io.ReadAll(http.MaxBytesReader(w, req.Body, SecHTTPMaxBody))
		if rerr != nil {
			var tooBig *http.MaxBytesError
			if errors.As(rerr, &tooBig) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			// other read errors keep the previous behaviour: handle what arrived
		}
		hdrs := newDict()
		for k, vs := range req.Header {
			if len(vs) > 0 {
				hdrs.M[k] = vs[0]
			}
		}
		vreq := &VHTTPRequest{Method: req.Method, Path: req.URL.Path, Headers: hdrs, Body: string(bodyBytes)}
		wg.Add(1)
		defer wg.Done()
		respVal, herr := func() (Value, error) {
			handlerMu.Lock()
			defer handlerMu.Unlock()
			hctx := hctxBase
			if hctxBase.SpawnCtx != nil {
				hctx = hctxBase.SpawnCtx()
			}
			return hctx.Call(handler, []Value{vreq})
		}()
		if herr != nil {
			w.WriteHeader(500)
			fmt.Fprint(w, herr.Error())
			return
		}
		writeHTTPResponse(w, respVal)
	})
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, RtErr(Span{}, "http.listen: %v", err)
	}
	hs := &VHTTPServer{Srv: srv, Addr: l.Addr().String(), wg: &wg}
	go srv.Serve(l)
	return hs, nil
}

func httpGetMod(c *CallCtx, args []Value) (Value, error) {
	if err := c.checkSandboxNet(); err != nil {
		return nil, err
	}
	if err := needArgs("get", args, 1); err != nil {
		return nil, err
	}
	url, err := needString(args[0], "http.get url")
	if err != nil {
		return nil, err
	}
	return HTTPDoRequest("GET", url, "", nil)
}

func httpPostMod(c *CallCtx, args []Value) (Value, error) {
	if err := c.checkSandboxNet(); err != nil {
		return nil, err
	}
	if len(args) < 2 || len(args) > 3 {
		return nil, RtErr(Span{}, "http.post expects 2-3 arguments, got %d", len(args))
	}
	url, err := needString(args[0], "http.post url")
	if err != nil {
		return nil, err
	}
	body, err := needString(args[1], "http.post body")
	if err != nil {
		return nil, err
	}
	var hdrs *VDict
	if len(args) == 3 && args[2] != nil {
		d, derr := needDict(args[2], "http.post headers")
		if derr != nil {
			return nil, derr
		}
		hdrs = d
	}
	return HTTPDoRequest("POST", url, body, hdrs)
}

func httpResponseMod(c *CallCtx, args []Value) (Value, error) {
	if len(args) < 2 || len(args) > 3 {
		return nil, RtErr(Span{}, "http.response expects 2-3 arguments, got %d", len(args))
	}
	status, err := needInt(args[0], "http.response status")
	if err != nil {
		return nil, err
	}
	body, err := needString(args[1], "http.response body")
	if err != nil {
		return nil, err
	}
	hdrs := newDict()
	if len(args) == 3 && args[2] != nil {
		d, derr := needDict(args[2], "http.response headers")
		if derr != nil {
			return nil, derr
		}
		hdrs = d
	}
	return &VHTTPResponse{Status: status, Headers: hdrs, Body: body}, nil
}
