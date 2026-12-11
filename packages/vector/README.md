# vector

`array<f64>` vectors with dot product, norms, cosine similarity and a
deterministic top-k search over a corpus. Cosine of a zero vector with
anything is defined as `0.0` (never NaN). Top-k ties break toward the
lower corpus index, so results are stable across runs.

```
vanta get vector
```

## Usage

```vanta
import "vector"

let q = vector.from_list([1.0, 0.0])
let corpus = [vector.from_list([1.0, 0.0]), vector.from_list([0.0, 1.0])]
for h in vector.topk(q, corpus, 1) {
    print(h.index, h.score)            // 0 1
}
print(vector.topk_indices(q, corpus, 2))   // [0, 1]
```

| Function | Notes |
| --- | --- |
| `from_list(xs)`, `zeros(n)` | build an `array<f64>` buffer |
| `dot(a, b)`, `norm(a)`, `euclidean(a, b)` | length mismatches throw |
| `cosine(a, b)` | in [-1, 1]; 0.0 for zero vectors |
| `normalize(a)` | unit L2 norm; zero stays zero |
| `topk(query, corpus, k)` | `list<Hit{index, score}>`, best first, k clamped |
| `topk_indices(query, corpus, k)` | just the indices, best first |
