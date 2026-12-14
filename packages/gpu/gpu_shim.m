// gpu_shim.m — minimal Metal compute shim for Vanta's `gpu` package.
//
// Build (macOS, after `xcodebuild -downloadComponent MetalToolchain`):
//   clang -O2 -shared -fPIC -framework Metal -framework Foundation \
//       gpu_shim.m -o libvantagpu.dylib
//
// The kernel source is compiled at first use via newLibraryWithSource
// (requires the Metal Toolchain component). Buffers are shared-memory
// copies. f32 only: Apple GPUs have no FP64, so results are
// f32-rounded (see docs/gpu-kernels.md).
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
#include "gpu_shim.h"
#include <string.h>

static id<MTLDevice> g_dev = nil;
static id<MTLComputePipelineState> g_ps = nil;
static id<MTLCommandQueue> g_q = nil;

static BOOL ensure_init(void) {
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        g_dev = MTLCreateSystemDefaultDevice();
        if (!g_dev) return;
        NSError *err = nil;
        NSString *src =
            @"#include <metal_stdlib>\n"
            "using namespace metal;\n"
            "kernel void matmul_f32(device const float* A,"
            " device const float* B, device float* C,"
            " device const uint* Np,"
            " uint3 tid [[thread_position_in_grid]]) {"
            " uint n = *Np;"
            " uint row = tid.y;"
            " uint col = tid.x;"
            " if (row >= n || col >= n) return;"
            " float acc = 0.0;"
            " for (uint k = 0; k < n; k++) acc += A[row * n + k] * B[k * n + col];"
            " C[row * n + col] = acc;"
            "}\n";
        id<MTLLibrary> lib = [g_dev newLibraryWithSource:src
                                                 options:nil
                                                   error:&err];
        if (!lib) return;
        id<MTLFunction> fn = [lib newFunctionWithName:@"matmul_f32"];
        if (!fn) return;
        g_ps = [g_dev newComputePipelineStateWithFunction:fn error:&err];
        if (!g_ps) return;
        g_q = [g_dev newCommandQueue];
    });
    return g_ps != nil;
}

int vanta_gpu_available(void) {
    return ensure_init() ? 1 : 0;
}

int vanta_gpu_matmul_f32(const float *A, const float *B, float *C, int n) {
    if (!ensure_init()) return -1;
    if (n <= 0) return -2;
    size_t bytes = sizeof(float) * (size_t)n * (size_t)n;
    id<MTLBuffer> bA = [g_dev newBufferWithBytes:A length:bytes
                                         options:MTLResourceStorageModeShared];
    id<MTLBuffer> bB = [g_dev newBufferWithBytes:B length:bytes
                                         options:MTLResourceStorageModeShared];
    id<MTLBuffer> bC = [g_dev newBufferWithLength:bytes
                                          options:MTLResourceStorageModeShared];
    uint nval = (uint)n;
    id<MTLBuffer> bN = [g_dev newBufferWithBytes:&nval length:sizeof(nval)
                                         options:MTLResourceStorageModeShared];
    if (!bA || !bB || !bC || !bN) return -2;
    id<MTLCommandBuffer> cmd = [g_q commandBuffer];
    if (!cmd) return -2;
    id<MTLComputeCommandEncoder> enc = [cmd computeCommandEncoder];
    [enc setComputePipelineState:g_ps];
    [enc setBuffer:bA offset:0 atIndex:0];
    [enc setBuffer:bB offset:0 atIndex:1];
    [enc setBuffer:bC offset:0 atIndex:2];
    [enc setBuffer:bN offset:0 atIndex:3];
    MTLSize grid = MTLSizeMake((NSUInteger)n, (NSUInteger)n, 1);
    MTLSize block = MTLSizeMake(16, 16, 1);
    [enc dispatchThreads:grid threadsPerThreadgroup:block];
    [enc endEncoding];
    [cmd commit];
    [cmd waitUntilCompleted];
    if (cmd.error) return -2;
    memcpy(C, [bC contents], bytes);
    return 0;
}
