import sys
def mandel(cx, cy):
    zx = zy = 0.0
    it = 0
    while it < 200 and zx * zx + zy * zy <= 4.0:
        zx, zy = zx * zx - zy * zy + cx, 2.0 * zx * zy + cy
        it += 1
    return it
w, h = int(sys.argv[1]), int(sys.argv[2])
total = 0
for py in range(h):
    cy = -1.17 + py / h * 2.34
    for px in range(w):
        total += mandel(-2.07 + px / w * 2.74, cy)
print(total)
