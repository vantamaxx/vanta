counts = Hash.new(0)
File.read(ARGV[0]).split.each { |w| counts[w] += 1 }
best, best_n = counts.min_by { |w, c| [-c, w] }
puts [counts.values.sum, counts.size, best, best_n].join(" ")
