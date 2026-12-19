xs = []
ys = []
File.foreach(ARGV[0]).drop(1).each do |line|
  x, y = line.split(",")
  xs << x.to_f
  ys << y.to_f
end
n = xs.size
mx = xs.sum / n
my = ys.sum / n
sxx = sxy = syy = 0.0
n.times do |i|
  dx = xs[i] - mx
  dy = ys[i] - my
  sxx += dx * dx
  sxy += dx * dy
  syy += dy * dy
end
micro = ->(v) { (v * 1e6 + 0.5).floor }
puts [n, micro.(mx), micro.(Math.sqrt(syy / (n - 1))), micro.(sxy / sxx)].join(" ")
