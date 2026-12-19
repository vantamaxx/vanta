a <- as.integer(commandArgs(trailingOnly = TRUE))
w <- a[1]; h <- a[2]
cx <- rep(-2.07 + (0:(w - 1)) / w * 2.74, times = h)
cy <- rep(-1.17 + (0:(h - 1)) / h * 2.34, each = w)
zx <- zy <- numeric(w * h)
it <- integer(w * h)
live <- seq_len(w * h)
for (k in 1:200) {
  x <- zx[live]; y <- zy[live]
  live <- live[x * x + y * y <= 4]
  if (length(live) == 0) break
  x <- zx[live]; y <- zy[live]
  zx[live] <- x * x - y * y + cx[live]
  zy[live] <- 2 * x * y + cy[live]
  it[live] <- it[live] + 1L
}
cat(format(sum(as.numeric(it)), scientific = FALSE), "\n", sep = "")
