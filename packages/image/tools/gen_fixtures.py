#!/usr/bin/env python3
"""Regenerate packages/image/testdata/*.png fixtures (run from repo root)."""
import os, struct, zlib

OUT = os.path.join(os.path.dirname(__file__), "..", "testdata")

def chunk(typ, data):
    c = struct.pack(">I", len(data)) + typ + data
    return c + struct.pack(">I", zlib.crc32(typ + data) & 0xFFFFFFFF)

def png(w, h, ctype, rows, extra=b""):
    ihdr = struct.pack(">IIBBBBB", w, h, 8, ctype, 0, 0, 0)
    raw = b"".join(bytes([f]) + row for f, row in rows)
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", ihdr) + extra +
            chunk(b"IDAT", zlib.compress(raw)) + chunk(b"IEND", b""))

# 4x2 RGB gradient, filter 0
rows = []
for y in range(2):
    row = b""
    for x in range(4):
        row += bytes([x * 60, y * 100, (x + y) * 30])
    rows.append((0, row))
open(os.path.join(OUT, "rgb.png"), "wb").write(png(4, 2, 2, rows))

# 3x3 RGB with Paeth filter on row 1 and Sub on row 2 (hand-filtered)
base = [[(10, 20, 30), (40, 50, 60), (70, 80, 90)],
        [(15, 25, 35), (45, 55, 65), (75, 85, 95)],
        [(1, 2, 3), (4, 5, 6), (7, 8, 9)]]
def paeth(a, b, c):
    p = a + b - c
    pa, pb, pc = abs(p-a), abs(p-b), abs(p-c)
    return a if (pa <= pb and pa <= pc) else (b if pb <= pc else c)
def filt(row, prev, kind):
    out = bytearray()
    for i, v in enumerate(row):
        left = row[i-3] if i >= 3 else 0
        up = prev[i] if prev else 0
        ul = prev[i-3] if (prev and i >= 3) else 0
        pred = 0 if kind == 0 else left if kind == 1 else up if kind == 2 else (left+up)//2 if kind == 3 else paeth(left, up, ul)
        out.append((v - pred) & 255)
    return bytes(out)
flat = [[px for px in row] for row in base]
rows_f = []
prev = None
for r, kind in zip(flat, [0, 4, 1]):
    rawrow = bytes(v for px in r for v in px)
    prevraw = bytes(v for px in prev for v in px) if prev else None
    rows_f.append((kind, filt(rawrow, prevraw, kind)))
    prev = r
open(os.path.join(OUT, "filtered.png"), "wb").write(png(3, 3, 2, rows_f))

# palette 2x1: red, green
plte = chunk(b"PLTE", bytes([255, 0, 0, 0, 255, 0]))
open(os.path.join(OUT, "palette.png"), "wb").write(png(2, 1, 3, [(0, bytes([0, 1]))], extra=plte))

# gray 2x2
open(os.path.join(OUT, "gray.png"), "wb").write(png(2, 2, 0, [(0, bytes([10, 200])), (0, bytes([30, 40]))]))

# zlib payloads for inflate unit vectors
open(os.path.join(OUT, "hello.zlib"), "wb").write(zlib.compress(b"Hello hello hello, inflate me! " * 20))
open(os.path.join(OUT, "rand.zlib"), "wb").write(zlib.compress(bytes((i * 37 + 11) % 256 for i in range(5000)), 9))
print("fixtures written to", OUT)
