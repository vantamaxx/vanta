n = ARGV[0].to_i
xs = []
x = 42
n.times do
  x = x * 48271 % 2147483647
  xs << x
end
xs.sort!
puts [xs[0], xs[n / 4], xs[n / 2], xs[n - 1]].join(" ")
