#!/bin/sh
# Build the Metal matmul shim (macOS). Requires the Metal Toolchain
# component:  xcodebuild -downloadComponent MetalToolchain
# The dylib gets an absolute install name (this checkout's path) so
# --opt binaries find it without DYLD_* env vars; rebuild it in place
# after moving the checkout.
set -eu
cd "$(dirname "$0")"
clang -O2 -shared -fPIC -framework Metal -framework Foundation \
  -Wl,-install_name,"$PWD/libvantagpu.dylib" \
  gpu_shim.m -o libvantagpu.dylib
echo "built libvantagpu.dylib (link with LIBRARY_PATH=$PWD)"
