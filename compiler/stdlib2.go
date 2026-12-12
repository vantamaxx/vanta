// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"bytes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Additional stdlib modules: crypto, url, proc (+ os path helpers).
// Shared by interpreter and VM; native mirrors live in the prelude.

func bytesOf(v Value) ([]byte, error) {
	switch t := v.(type) {
	case string:
		return []byte(t), nil
	case *VRawBuf:
		checkArenaOf(t, Span{})
		return t.B, nil
	case *VArray:
		if t.Kind == "u8" {
			b := make([]byte, len(t.I))
			for i, x := range t.I {
				b[i] = byte(x)
			}
			return b, nil
		}
	}
	return nil, RtErr(Span{}, "expected string or bytes, got %s", typeNameOf(v))
}

func cryptoModule() map[string]Value {
	members := map[string]Value{}
	hash := func(name string, h func([]byte) []byte) Value {
		return bi("crypto."+name, func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs(name, args, 1); err != nil {
				return nil, err
			}
			b, err := bytesOf(args[0])
			if err != nil {
				return nil, err
			}
			return hex.EncodeToString(h(b)), nil
		})
	}
	members["sha256_hex"] = hash("sha256_hex", func(b []byte) []byte { s := sha256.Sum256(b); return s[:] })
	members["sha1_hex"] = hash("sha1_hex", func(b []byte) []byte { s := sha1.Sum(b); return s[:] })
	members["md5_hex"] = hash("md5_hex", func(b []byte) []byte { s := md5.Sum(b); return s[:] })
	members["hmac_sha256_hex"] = bi("crypto.hmac_sha256_hex", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("hmac_sha256_hex", args, 2); err != nil {
			return nil, err
		}
		key, err := bytesOf(args[0])
		if err != nil {
			return nil, err
		}
		msg, err := bytesOf(args[1])
		if err != nil {
			return nil, err
		}
		mac := hmac.New(sha256.New, key)
		mac.Write(msg)
		return hex.EncodeToString(mac.Sum(nil)), nil
	})
	members["random_bytes"] = bi("crypto.random_bytes", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("random_bytes", args, 1); err != nil {
			return nil, err
		}
		n, err := needInt(args[0], "random_bytes size")
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, RtErr(Span{}, "random_bytes: negative size")
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(rand.Reader, b); err != nil {
			return nil, RtErr(Span{}, "random_bytes: %v", err)
		}
		return &VRawBuf{B: b}, nil
	})
	return members
}

func urlModule() map[string]Value {
	members := map[string]Value{}
	members["parse"] = bi("url.parse", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("parse", args, 1); err != nil {
			return nil, err
		}
		s, err := needString(args[0], "url.parse argument")
		if err != nil {
			return nil, err
		}
		u, err := url.Parse(s)
		if err != nil {
			return nil, RtErr(Span{}, "url.parse: %v", err)
		}
		port := int64(0)
		if ps := u.Port(); ps != "" {
			pv, _ := strconv.ParseInt(ps, 10, 64)
			port = pv
		}
		q := newDict()
		for k, vs := range u.Query() {
			if len(vs) > 0 {
				q.M[k] = vs[0]
			}
		}
		d := newDict()
		d.M["scheme"] = u.Scheme
		d.M["hostname"] = u.Hostname()
		d.M["host"] = u.Host
		d.M["port"] = port
		d.M["path"] = u.Path
		d.M["query"] = q
		d.M["fragment"] = u.Fragment
		return d, nil
	})
	members["encode_query"] = bi("url.encode_query", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("encode_query", args, 1); err != nil {
			return nil, err
		}
		d, err := needDict(args[0], "encode_query argument")
		if err != nil {
			return nil, err
		}
		vals := url.Values{}
		for k, v := range d.Snapshot() {
			ks, ok := k.(string)
			if !ok {
				return nil, RtErr(Span{}, "encode_query: keys must be strings")
			}
			vals.Set(ks, VantaStr(v))
		}
		return vals.Encode(), nil
	})
	members["decode_query"] = bi("url.decode_query", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("decode_query", args, 1); err != nil {
			return nil, err
		}
		s, err := needString(args[0], "decode_query argument")
		if err != nil {
			return nil, err
		}
		vals, err := url.ParseQuery(s)
		if err != nil {
			return nil, RtErr(Span{}, "url.decode_query: %v", err)
		}
		d := newDict()
		for k, vs := range vals {
			if len(vs) > 0 {
				d.M[k] = vs[0]
			}
		}
		return d, nil
	})
	return members
}

func procModule() map[string]Value {
	members := map[string]Value{}
	run := func(argv []string) (Value, error) {
		if len(argv) == 0 {
			return nil, RtErr(Span{}, "proc: empty command")
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		status := int64(0)
		if err != nil {
			if exitErr, ok := err.(*exec.ExitError); ok {
				status = int64(exitErr.ExitCode())
			} else {
				return nil, RtErr(Span{}, "proc: %v", err)
			}
		}
		d := newDict()
		d.M["status"] = status
		d.M["stdout"] = stdout.String()
		d.M["stderr"] = stderr.String()
		return d, nil
	}
	members["run"] = bi("proc.run", func(c *CallCtx, args []Value) (Value, error) {
		if err := c.checkSandboxProc(); err != nil {
			return nil, err
		}
		if err := needArgs("run", args, 1); err != nil {
			return nil, err
		}
		l, err := needList(args[0], "proc.run argument")
		if err != nil {
			return nil, err
		}
		elems := l.Snapshot()
		argv := make([]string, len(elems))
		for i, e := range elems {
			s, err := needString(e, "proc.run argv element")
			if err != nil {
				return nil, err
			}
			argv[i] = s
		}
		return run(argv)
	})
	members["run_shell"] = bi("proc.run_shell", func(c *CallCtx, args []Value) (Value, error) {
		if err := c.checkSandboxProc(); err != nil {
			return nil, err
		}
		if err := needArgs("run_shell", args, 1); err != nil {
			return nil, err
		}
		s, err := needString(args[0], "proc.run_shell argument")
		if err != nil {
			return nil, err
		}
		return run([]string{"sh", "-c", s})
	})
	return members
}

// osPathMembers are merged into the "os" module.
func osPathMembers() map[string]Value {
	members := map[string]Value{}
	members["join"] = bi("os.join", func(c *CallCtx, args []Value) (Value, error) {
		parts := make([]string, len(args))
		for i, a := range args {
			s, err := needString(a, "os.join argument")
			if err != nil {
				return nil, err
			}
			parts[i] = s
		}
		return filepath.Join(parts...), nil
	})
	str1 := func(name string, f func(string) string) Value {
		return bi("os."+name, func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs(name, args, 1); err != nil {
				return nil, err
			}
			s, err := needString(args[0], name+" argument")
			if err != nil {
				return nil, err
			}
			return f(s), nil
		})
	}
	members["dirname"] = str1("dirname", filepath.Dir)
	members["basename"] = str1("basename", filepath.Base)
	members["extname"] = str1("extname", filepath.Ext)
	// exists/is_dir reveal filesystem metadata, so under a manifest
	// they are reads: a path outside the read roots is denied (the
	// denial throws, like io.read_file, rather than reporting false).
	fsBool := func(name string, f func(string) bool) Value {
		return bi("os."+name, func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs(name, args, 1); err != nil {
				return nil, err
			}
			s, err := needString(args[0], name+" argument")
			if err != nil {
				return nil, err
			}
			if err := c.checkSandboxFSRead(s); err != nil {
				return nil, err
			}
			return f(s), nil
		})
	}
	members["exists"] = fsBool("exists", func(p string) bool { _, err := os.Stat(p); return err == nil })
	members["is_dir"] = fsBool("is_dir", func(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() })
	members["list_dir"] = bi("os.list_dir", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("list_dir", args, 1); err != nil {
			return nil, err
		}
		s, err := needString(args[0], "list_dir argument")
		if err != nil {
			return nil, err
		}
		if err := c.checkSandboxFSRead(s); err != nil {
			return nil, err
		}
		entries, err := os.ReadDir(s)
		if err != nil {
			return nil, RtErr(Span{}, "os.list_dir: %v", err)
		}
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		sort.Strings(names)
		out := &VList{}
		for _, n := range names {
			out.Elems = append(out.Elems, n)
		}
		return out, nil
	})
	members["mkdir_all"] = bi("os.mkdir_all", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("mkdir_all", args, 1); err != nil {
			return nil, err
		}
		s, err := needString(args[0], "mkdir_all argument")
		if err != nil {
			return nil, err
		}
		if err := c.checkSandboxFSWritePath(s); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(s, 0755); err != nil {
			return nil, RtErr(Span{}, "os.mkdir_all: %v", err)
		}
		return true, nil
	})
	members["remove"] = bi("os.remove", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("remove", args, 1); err != nil {
			return nil, err
		}
		s, err := needString(args[0], "remove argument")
		if err != nil {
			return nil, err
		}
		if err := c.checkSandboxFSWritePath(s); err != nil {
			return nil, err
		}
		if err := os.RemoveAll(s); err != nil {
			return nil, RtErr(Span{}, "os.remove: %v", err)
		}
		return true, nil
	})
	return members
}

func simdF64Slice(v Value, fn string) ([]float64, error) {
	switch t := v.(type) {
	case *VArray:
		checkArenaOf(t, Span{})
		if t.Kind == "f64" {
			return t.F, nil
		}
		out := make([]float64, len(t.I))
		for i, x := range t.I {
			out[i] = float64(x)
		}
		return out, nil
	case *VList:
		checkArenaOf(t, Span{})
		elems := t.Snapshot()
		out := make([]float64, len(elems))
		for i, e := range elems {
			f, ok := toFloat(e)
			if !ok {
				return nil, RtErr(Span{}, "simd.%s: non-numeric element %s", fn, typeNameOf(e))
			}
			out[i] = f
		}
		return out, nil
	}
	return nil, RtErr(Span{}, "simd.%s expects array or list, got %s", fn, typeNameOf(v))
}

func simdI64Slice(v Value, fn string) ([]int64, error) {
	switch t := v.(type) {
	case *VArray:
		checkArenaOf(t, Span{})
		if t.Kind != "f64" {
			return t.I, nil
		}
		out := make([]int64, len(t.F))
		for i, x := range t.F {
			out[i] = int64(x)
		}
		return out, nil
	case *VList:
		checkArenaOf(t, Span{})
		elems := t.Snapshot()
		out := make([]int64, len(elems))
		for i, e := range elems {
			n, ok := ToInt(e)
			if !ok {
				return nil, RtErr(Span{}, "simd.%s: non-int element %s", fn, typeNameOf(e))
			}
			out[i] = n
		}
		return out, nil
	}
	return nil, RtErr(Span{}, "simd.%s expects array or list, got %s", fn, typeNameOf(v))
}

func simdModule() map[string]Value {
	members := map[string]Value{}
	members["f64x4"] = bi("simd.f64x4", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("f64x4", args, 4); err != nil {
			return nil, err
		}
		out := make([]float64, 4)
		for i := 0; i < 4; i++ {
			f, ok := toFloat(args[i])
			if !ok {
				return nil, RtErr(Span{}, "simd.f64x4 expects numeric args")
			}
			out[i] = f
		}
		return &VArray{Kind: "f64", F: out}, nil
	})
	members["i64x4"] = bi("simd.i64x4", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("i64x4", args, 4); err != nil {
			return nil, err
		}
		out := make([]int64, 4)
		for i := 0; i < 4; i++ {
			n, ok := ToInt(args[i])
			if !ok {
				return nil, RtErr(Span{}, "simd.i64x4 expects int args")
			}
			out[i] = n
		}
		return &VArray{Kind: "i64", I: out}, nil
	})
	members["dot"] = bi("simd.dot", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("dot", args, 2); err != nil {
			return nil, err
		}
		a, err := simdF64Slice(args[0], "dot")
		if err != nil {
			return nil, err
		}
		b, err := simdF64Slice(args[1], "dot")
		if err != nil {
			return nil, err
		}
		if len(a) != len(b) {
			return nil, RtErr(Span{}, "simd.dot: length mismatch (%d vs %d)", len(a), len(b))
		}
		// Accumulate with math.FMA explicitly (not `s += a*b`): the opt C
		// kernels call fma() because -ffp-contract=off forbids fusion there,
		// and a plain Go `s += a*b` only fuses on FMA-capable targets.
		var s0, s1, s2, s3 float64
		i := 0
		n := len(a)
		for ; i+3 < n; i += 4 {
			s0 = math.FMA(a[i], b[i], s0)
			s1 = math.FMA(a[i+1], b[i+1], s1)
			s2 = math.FMA(a[i+2], b[i+2], s2)
			s3 = math.FMA(a[i+3], b[i+3], s3)
		}
		total := (s0 + s1) + (s2 + s3)
		for ; i < n; i++ {
			total = math.FMA(a[i], b[i], total)
		}
		return total, nil
	})
	members["sum"] = bi("simd.sum", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("sum", args, 1); err != nil {
			return nil, err
		}
		a, err := simdF64Slice(args[0], "sum")
		if err != nil {
			return nil, err
		}
		var s0, s1, s2, s3 float64
		i, n := 0, len(a)
		for ; i+3 < n; i += 4 {
			s0 += a[i]
			s1 += a[i+1]
			s2 += a[i+2]
			s3 += a[i+3]
		}
		total := (s0 + s1) + (s2 + s3)
		for ; i < n; i++ {
			total += a[i]
		}
		return total, nil
	})
	binF64 := func(name string, op func(x, y float64) float64) Value {
		return bi("simd."+name, func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs(name, args, 2); err != nil {
				return nil, err
			}
			a, err := simdF64Slice(args[0], name)
			if err != nil {
				return nil, err
			}
			b, err := simdF64Slice(args[1], name)
			if err != nil {
				return nil, err
			}
			if len(a) != len(b) {
				return nil, RtErr(Span{}, "simd.%s: length mismatch (%d vs %d)", name, len(a), len(b))
			}
			out := make([]float64, len(a))
			for i := range a {
				out[i] = op(a[i], b[i])
			}
			return &VArray{Kind: "f64", F: out}, nil
		})
	}
	members["add"] = binF64("add", func(x, y float64) float64 { return x + y })
	members["sub"] = binF64("sub", func(x, y float64) float64 { return x - y })
	members["mul"] = binF64("mul", func(x, y float64) float64 { return x * y })
	members["scale"] = bi("simd.scale", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("scale", args, 2); err != nil {
			return nil, err
		}
		a, err := simdF64Slice(args[0], "scale")
		if err != nil {
			return nil, err
		}
		k, ok := toFloat(args[1])
		if !ok {
			return nil, RtErr(Span{}, "simd.scale expects numeric scalar")
		}
		out := make([]float64, len(a))
		for i, x := range a {
			out[i] = x * k
		}
		return &VArray{Kind: "f64", F: out}, nil
	})
	members["fma"] = bi("simd.fma", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("fma", args, 3); err != nil {
			return nil, err
		}
		a, err := simdF64Slice(args[0], "fma")
		if err != nil {
			return nil, err
		}
		b, err := simdF64Slice(args[1], "fma")
		if err != nil {
			return nil, err
		}
		cv, err := simdF64Slice(args[2], "fma")
		if err != nil {
			return nil, err
		}
		if len(a) != len(b) || len(a) != len(cv) {
			return nil, RtErr(Span{}, "simd.fma: length mismatch")
		}
		out := make([]float64, len(a))
		for i := range a {
			out[i] = math.FMA(a[i], b[i], cv[i])
		}
		return &VArray{Kind: "f64", F: out}, nil
	})
	members["dot_i64"] = bi("simd.dot_i64", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("dot_i64", args, 2); err != nil {
			return nil, err
		}
		a, err := simdI64Slice(args[0], "dot_i64")
		if err != nil {
			return nil, err
		}
		b, err := simdI64Slice(args[1], "dot_i64")
		if err != nil {
			return nil, err
		}
		if len(a) != len(b) {
			return nil, RtErr(Span{}, "simd.dot_i64: length mismatch")
		}
		var s0, s1, s2, s3 int64
		i, n := 0, len(a)
		for ; i+3 < n; i += 4 {
			s0 += a[i] * b[i]
			s1 += a[i+1] * b[i+1]
			s2 += a[i+2] * b[i+2]
			s3 += a[i+3] * b[i+3]
		}
		total := (s0 + s1) + (s2 + s3)
		for ; i < n; i++ {
			total += a[i] * b[i]
		}
		return total, nil
	})
	members["add_i64"] = bi("simd.add_i64", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("add_i64", args, 2); err != nil {
			return nil, err
		}
		a, err := simdI64Slice(args[0], "add_i64")
		if err != nil {
			return nil, err
		}
		b, err := simdI64Slice(args[1], "add_i64")
		if err != nil {
			return nil, err
		}
		if len(a) != len(b) {
			return nil, RtErr(Span{}, "simd.add_i64: length mismatch")
		}
		out := make([]int64, len(a))
		for i := range a {
			out[i] = a[i] + b[i]
		}
		return &VArray{Kind: "i64", I: out}, nil
	})
	members["div"] = binF64("div", func(x, y float64) float64 { return x / y })
	members["min"] = binF64("min", math.Min)
	members["max"] = binF64("max", math.Max)
	unaryF64 := func(name string, op func(x float64) float64) Value {
		return bi("simd."+name, func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs(name, args, 1); err != nil {
				return nil, err
			}
			a, err := simdF64Slice(args[0], name)
			if err != nil {
				return nil, err
			}
			out := make([]float64, len(a))
			for i, x := range a {
				out[i] = op(x)
			}
			return &VArray{Kind: "f64", F: out}, nil
		})
	}
	members["sqrt"] = unaryF64("sqrt", math.Sqrt)
	members["exp"] = unaryF64("exp", math.Exp)
	members["relu"] = unaryF64("relu", func(x float64) float64 {
		if x > 0 {
			return x
		}
		return 0
	})
	members["matmul"] = bi("simd.matmul", func(c *CallCtx, args []Value) (Value, error) {
		if err := needArgs("matmul", args, 5); err != nil {
			return nil, err
		}
		a, err := simdF64Slice(args[0], "matmul")
		if err != nil {
			return nil, err
		}
		b, err := simdF64Slice(args[1], "matmul")
		if err != nil {
			return nil, err
		}
		m, err := needInt(args[2], "matmul rows")
		if err != nil {
			return nil, err
		}
		k, err := needInt(args[3], "matmul inner")
		if err != nil {
			return nil, err
		}
		n, err := needInt(args[4], "matmul cols")
		if err != nil {
			return nil, err
		}
		mk, ok1 := checkedMul64(m, k)
		kn, ok2 := checkedMul64(k, n)
		mn, ok3 := checkedMul64(m, n)
		if m < 0 || k < 0 || n < 0 || !ok1 || !ok2 || !ok3 || int64(len(a)) != mk || int64(len(b)) != kn || mn > int64(1)<<40 {
			return nil, RtErr(Span{}, "simd.matmul: shape mismatch")
		}
		out := make([]float64, m*n)
		mi, ki, ni := int(m), int(k), int(n)
		for i := 0; i < mi; i++ {
			aRow := a[i*ki : (i+1)*ki]
			cRow := out[i*ni : (i+1)*ni]
			for p := 0; p < ki; p++ {
				av := aRow[p]
				if av == 0 {
					continue
				}
				bRow := b[p*ni : (p+1)*ni]
				for j := 0; j < ni; j++ {
					cRow[j] = math.FMA(av, bRow[j], cRow[j])
				}
			}
		}
		return &VArray{Kind: "f64", F: out}, nil
	})
	members["backend"] = bi("simd.backend", func(c *CallCtx, args []Value) (Value, error) {
		return "go-runtime", nil
	})
	members["gpu_available"] = bi("simd.gpu_available", func(c *CallCtx, args []Value) (Value, error) {
		return false, nil
	})
	return members
}

var _ = strings.TrimSpace
