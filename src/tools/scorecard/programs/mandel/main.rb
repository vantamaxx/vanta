def mandel(cx, cy)
  zx = zy = 0.0
  it = 0
  while it < 200 && zx * zx + zy * zy <= 4.0
    zx, zy = zx * zx - zy * zy + cx, 2.0 * zx * zy + cy
    it += 1
  end
  it
end
w, h = ARGV[0].to_i, ARGV[1].to_i
total = 0
h.times do |py|
  cy = -1.17 + py.to_f / h * 2.34
  w.times { |px| total += mandel(-2.07 + px.to_f / w * 2.74, cy) }
end
puts total
