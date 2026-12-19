n = ARGV[0].to_i
is_prime = Array.new(n + 1, true)
is_prime[0] = is_prime[1] = false
i = 2
while i * i <= n
  if is_prime[i]
    j = i * i
    while j <= n
      is_prime[j] = false
      j += i
    end
  end
  i += 1
end
puts is_prime.count(true)
