#!/usr/bin/env python3
"""Draws the Nomi icon (nomi.svg is the same drawing) and writes nomi.ico and
nomi-256.png with only the standard library. Run: python3 make-icon.py"""
import struct, zlib, os

def inside(poly, x, y):
    n, c, j = len(poly), False, len(poly) - 1
    for i in range(n):
        xi, yi = poly[i]; xj, yj = poly[j]
        if (yi > y) != (yj > y) and x < (xj - xi) * (y - yi) / (yj - yi) + xi:
            c = not c
        j = i
    return c

def rrect(x, y, r):  # rounded square 0..1
    x, y = abs(x - .5), abs(y - .5)
    cx, cy = x - (.5 - r), y - (.5 - r)
    if cx <= 0 or cy <= 0: return x <= .5 and y <= .5
    return cx * cx + cy * cy <= r * r

# The N, as polygons in 0..1 space.
N = [[(.27, .72), (.27, .28), (.37, .28), (.37, .72)],
     [(.63, .72), (.63, .28), (.73, .28), (.73, .72)],
     [(.27, .28), (.37, .28), (.73, .72), (.63, .72)]]

def pixel(x, y):
    """RGBA at (x, y) in 0..1."""
    if not rrect(x, y, .22): return (0, 0, 0, 0)
    t = y  # vertical gradient, navy to a slightly lighter navy
    r, g, b = int(14 + 14 * t), int(22 + 22 * t), int(48 + 40 * t)
    if any(inside(p, x, y) for p in N): r, g, b = 236, 242, 255
    dx, dy = x - .77, y - .77  # status dot
    if dx * dx + dy * dy <= .075 ** 2: r, g, b = 52, 211, 153
    elif dx * dx + dy * dy <= .105 ** 2: r, g, b = 14, 22, 48
    return (r, g, b, 255)

def render(size, ss=3):
    rows = []
    for py in range(size):
        row = bytearray([0])
        for px in range(size):
            acc = [0, 0, 0, 0]
            for sy in range(ss):
                for sx in range(ss):
                    p = pixel((px + (sx + .5) / ss) / size, (py + (sy + .5) / ss) / size)
                    a = p[3]
                    acc[0] += p[0] * a; acc[1] += p[1] * a; acc[2] += p[2] * a; acc[3] += a
            if acc[3]:
                row += bytes([acc[0] // acc[3], acc[1] // acc[3], acc[2] // acc[3], acc[3] // (ss * ss)])
            else:
                row += bytes(4)
        rows.append(bytes(row))
    return rows

def png(size):
    raw = b"".join(render(size))
    def chunk(t, d):
        c = struct.pack(">I", len(d)) + t + d
        return c + struct.pack(">I", zlib.crc32(t + d) & 0xffffffff)
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", size, size, 8, 6, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(raw, 9)) + chunk(b"IEND", b""))

here = os.path.dirname(os.path.abspath(__file__))
sizes = [16, 24, 32, 48, 64, 128, 256]
imgs = [png(s) for s in sizes]
open(os.path.join(here, "nomi-256.png"), "wb").write(imgs[-1])
ico = struct.pack("<HHH", 0, 1, len(sizes))
off = 6 + 16 * len(sizes)
for s, d in zip(sizes, imgs):
    ico += struct.pack("<BBBBHHII", s % 256, s % 256, 0, 0, 1, 32, len(d), off); off += len(d)
open(os.path.join(here, "nomi.ico"), "wb").write(ico + b"".join(imgs))
print("wrote nomi.ico (%s) and nomi-256.png" % ", ".join(map(str, sizes)))
