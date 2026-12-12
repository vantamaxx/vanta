# ode

Fixed-step RK4 and adaptive (step-doubling) integration of systems
`y' = f(t, y)` with a callback right-hand side
`fn(float, array<f64>) -> array<f64>`. The RHS must return a vector
the same length as `y` (checked on every call) and should be pure.
Forward integration only (`t1 >= t0`). Pure Vanta: runs on every
backend.

```
vanta get ode
```

## Usage

```vanta
import "ode"
import "array"

fn decay(t: float, y: array<f64>) -> array<f64> {
    return array.f64([-y[0]])
}
let y1 = ode.rk4(decay, 0.0, array.f64([1.0]), 1.0, 0.01)
print(y1[0])                                // ~0.3678794412 (e^-1)
let r = ode.integrate_adaptive(decay, 0.0, array.f64([1.0]), 1.0, 0.1, 1e-10)
print(r.y[0], r.steps, r.evals)
```

| Function | Notes |
| --- | --- |
| `rk4_step(f, t, y, h) -> array<f64>` | one classical RK4 step (4 RHS evaluations) |
| `rk4(f, t0, y0, t1, h) -> array<f64>` | fixed-step RK4; final step shortened to land on `t1` |
| `rk4_path(f, t0, y0, t1, h) -> list<Sample>` | whole trajectory (`Sample{t, y}`), initial sample first |
| `integrate_adaptive(f, t0, y0, t1, h0, tol) -> AdaptiveResult{y, steps, rejected, evals}` | step-doubling RK4: compares `h` vs `h/2+h/2`, error `\|y2-y1\|/15` against `tol + tol*\|y2\|`, Richardson-extrapolated accept, `0.9*err^(-1/5)` controller clamped to `[0.2, 5]` |

## Limits (honest)

- The adaptive integrator is **RK45-style by step doubling**, not a
  Dormand–Prince RK45 pair: it costs 12 RHS evaluations per attempted
  step. Expect roughly 3× the work of true RK45 at the same tolerance.
- Explicit methods only: stiff problems will force tiny steps (or the
  step-underflow error). No implicit/BDF solvers, no dense output, no
  event location, no backward integration.
- `tol` sets both atol and rtol to the same value. Very tight
  tolerances may hit the step-underflow guard and throw; very loose
  ones give correspondingly loose answers — always sanity-check
  against a smaller step or tighter tolerance.
