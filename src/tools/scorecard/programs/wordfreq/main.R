invisible(Sys.setlocale("LC_COLLATE", "C"))
path <- commandArgs(trailingOnly = TRUE)[1]
words <- scan(path, what = character(), quiet = TRUE)
counts <- table(words)
top <- max(counts)
best <- min(names(counts)[counts == top])
cat(length(words), length(counts), best, top, sep = " ")
cat("\n")
