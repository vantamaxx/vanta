n <- as.integer(commandArgs(trailingOnly = TRUE)[1])
xs <- numeric(n)
x <- 42
for (i in seq_len(n)) {
  x <- (x * 48271) %% 2147483647
  xs[i] <- x
}
xs <- sort(xs)
picks <- xs[c(1, n %/% 4 + 1, n %/% 2 + 1, n)]
cat(paste(format(picks, scientific = FALSE, trim = TRUE), collapse = " "), "\n", sep = "")
