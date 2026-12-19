d <- read.csv(commandArgs(trailingOnly = TRUE)[1])
micro <- function(v) format(floor(v * 1e6 + 0.5), scientific = FALSE)
slope <- coef(lm(y ~ x, data = d))[["x"]]
cat(nrow(d), micro(mean(d$x)), micro(sd(d$y)), micro(slope), sep = " ")
cat("\n")
