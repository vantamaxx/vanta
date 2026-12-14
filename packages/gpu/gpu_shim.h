/* gpu_shim.h — C ABI for the Metal matmul shim (packages/gpu). */
#ifndef VANTA_GPU_SHIM_H
#define VANTA_GPU_SHIM_H

/* 1 when a Metal device and the matmul pipeline are usable, else 0. */
int vanta_gpu_available(void);

/* C = A * B for n x n row-major f32 matrices. Returns 0 on success,
 * -1 when no device/pipeline is available, -2 on dispatch error. */
int vanta_gpu_matmul_f32(const float *A, const float *B, float *C, int n);

#endif
