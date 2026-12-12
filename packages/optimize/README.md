# optimize

Gradient descent (batch), Adam, Nelder–Mead simplex and
golden-section search over `array<f64>` points. Objectives are
callbacks `fn(array<f64>) -> float`, gradients
`fn(array<f64>) -> array<f64>` (length-checked on every call).
Pure Vanta: runs on every backend.

```
vanta get optimize
```

## Usage

```vanta
import "optimize"
import "array"

fn sphere(x: array<f64>) -> float { return x[0] * x[0] + x[1] * x[1] }
fn sphere_grad(x: array<f64>) -> array<f64> {
    return array.f64([2.0 * x[0], 2.0 * x[1]])
}
let r = optimize.adam(sphere, sphere_grad, array.f64([3.0, 4.0]), 0.05, 1000, 0.0)
print(r.x[0], r.x[1])                     // ~0, ~0
```

| Function | Notes |
| --- | --- |
| `gradient_descent(f, grad, x0, lr, max_iter, tol) -> OptResult` | batch GD, fixed `lr`; stops when the largest coordinate change is `<= tol` |
| `adam(f, grad, x0, lr, max_iter, tol) -> OptResult` | Adam, beta1=0.9, beta2=0.999, eps=1e-8; `tol=0` runs all iterations |
| `nelder_mead(f, x0, step, max_iter, tol) -> OptResult` | derivative-free simplex (1/2/0.5/0.5); stops when the simplex collapses to within `tol` of the best vertex |
| `golden_section(f1d, a, b, tol) -> Min1D` | 1-D search on a unimodal bracket `[a, b]` |
| `numerical_grad(f, x, h) -> array<f64>` | central-difference gradient |

`OptResult` is `{x, fx, iters, converged}`; `Min1D` is `{x, fx,
iters}`. See `examples/rosenbrock.vt` for a curved-valley run.

## Limits (honest)

- **Batch only**: the caller supplies the full gradient callback.
  No minibatching, stochastic gradients, momentum variants beyond
  Adam, line search, curvature (BFGS/Newton), bounds or constraints.
  Gradient descent diverges for too-large `lr` — reason about the
  Lipschitz constant or watch `fx`.
- Adam with fixed `lr` jitters around the minimum at scale ~lr;
  `converged` reports only the step-size test. Lower `lr` over more
  iterations for tighter minima.
- Nelder–Mead is unconstrained and can stall prematurely on curved
  valleys; `converged` means the *simplex collapsed*, not that the
  true minimum was found to tolerance.
- Golden-section assumes unimodality on `[a, b]`; multimodal brackets
  return whichever local minimum the bracket homes in on. Achievable
  x-accuracy is also limited by flatness near the minimum (~sqrt(eps)
  of the x-scale for a smooth bowl), however tight `tol` is.
