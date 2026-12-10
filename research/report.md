# Symplectic N-Body Galaxy Merger & Multi-Core Strong Scaling in Vanta

*100% simulated, analyzed, plotted, and typeset by a single compiled Vanta `--opt` binary ([nbody_research.vanta](nbody_research.vanta)).*

## Abstract
We evaluate Vanta's zero-GC Clang/LLVM (`--opt`) backend, first-class multi-core `par for` loops, hardware-vectorized `simd` reductions, Design-by-Contract (`requires`/`ensures`), and algebraic `enum` integrators on a direct-summation Plummer-softened Newtonian gravitational N-body benchmark suite. On an Apple Silicon workstation, a 1,024-star spiral galaxy merger (480 symplectic Velocity Verlet steps; **503.3 million** pairwise force evaluations) completes in **184.19 ms** (**2732.64 MInt/s**), while strong scaling reaches **3741.03 MInt/s** at $N=2048$ (**3.97×** multi-core speedup from adding a single `par` keyword).

## 1. Symplectic Stability (Experiment 1)
Over 600 timesteps ($\Delta t = 0.004$, $N = 128$):
- **Explicit Euler (`Integrator.Euler`)** final fractional energy drift $|\Delta E / E_0|$: **1.7111**
- **Velocity Verlet (`Integrator.VelocityVerlet`)** final fractional energy drift $|\Delta E / E_0|$: **0.000016**

![Energy and Virial](fig2_energy_virial.svg)

## 2. Two-Galaxy Spiral Merger (Experiment 2)
Two counter-approaching exponential disk galaxies ($N = 1024$ stars total) undergo close passage, form luminous tidal bridges, and relax toward virial equilibrium ($Q = 2K/|U| \approx 1.0$) in **184.19 ms**.

![Galaxy Merger](fig1_galaxy_merger.svg)

## 3. Strong-Scaling Throughput (Experiment 3)
| Bodies (N) | `rustc -O` (1 core) | Vanta `--opt` (1 core) | Vanta `--opt` (`par for`) | `par for` vs Rust 1-core |
|---:|---:|---:|---:|---:|
| 256 | 667.71 MInt/s | 925.32 MInt/s | **1610.30 MInt/s** | **2.41×** |
| 512 | 787.26 MInt/s | 935.80 MInt/s | **2720.09 MInt/s** | **3.46×** |
| 1024 | 940.90 MInt/s | 933.65 MInt/s | **3491.44 MInt/s** | **3.71×** |
| 2048 | 1133.82 MInt/s | 942.25 MInt/s | **3741.03 MInt/s** | **3.30×** |

![Scaling](fig3_scaling.svg)