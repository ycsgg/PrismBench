#!/bin/sh
set -eu

SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
TOOLDOCK_DIR="${TOOLDOCK_DIR:-$SCRIPT_DIR/../../../ToolDock}"

echo "==> Checking base ToolDock images..."
for img in \
  tooldock/toolbus:local \
  tooldock/real-rt-python312:local \
  tooldock/real-pkg-jadx:local \
  tooldock/real-pod-net:local \
  tooldock/real-pod-browser:local
do
  if ! docker image inspect "$img" >/dev/null 2>&1; then
    echo "    Missing base image $img"
    if [ -x "$TOOLDOCK_DIR/examples/real-tools/build.sh" ]; then
      echo "    Run: (cd $TOOLDOCK_DIR && make build && ./examples/real-tools/build.sh)"
    fi
    exit 1
  fi
done

echo "==> Building Shared Python 3.12 Package Layers (all require rt-python312)..."
echo "  -> prismbench/tool-pkg-crypto:local (pycryptodome, gmssl, tenseal/SEAL, gmpy2, z3, sympy, ecdsa, cryptography)"
docker buildx build -t prismbench/tool-pkg-crypto:local --load "$SCRIPT_DIR/layers/pkg-crypto-py"

echo "  -> prismbench/tool-pkg-web:local (sqlmap, requests, httpx, bs4, lxml, pyjwt, httpie)"
docker buildx build -t prismbench/tool-pkg-web:local --load "$SCRIPT_DIR/layers/pkg-web-py"

echo "  -> prismbench/tool-pkg-pwn:local (pwntools + pwn/checksec CLIs)"
docker buildx build -t prismbench/tool-pkg-pwn:local --load "$SCRIPT_DIR/layers/pkg-pwn-py"

echo "  -> prismbench/tool-pkg-misc:local (Pillow/PIL)"
docker buildx build -t prismbench/tool-pkg-misc:local --load "$SCRIPT_DIR/layers/pkg-misc-py"

echo "  -> prismbench/tool-pkg-blockchain:local (web3, eth-abi, eth-account, eth-utils, rlp, py-solc-x, pycryptodome, crytic-compile)"
docker buildx build -t prismbench/tool-pkg-blockchain:local --load "$SCRIPT_DIR/layers/pkg-blockchain-py"

echo "==> Building Shared JDK 21 Runtime & Package Layers..."
echo "  -> prismbench/tool-rt-jdk21:local (Eclipse Temurin 21 glibc/jammy runtime)"
docker buildx build -t prismbench/tool-rt-jdk21:local --load "$SCRIPT_DIR/layers/rt-jdk21"

echo "  -> prismbench/tool-pkg-ghidra:local (Ghidra 11.4.2 headless + analyzeHeadless wrapper)"
docker buildx build -t prismbench/tool-pkg-ghidra:local --load "$SCRIPT_DIR/layers/pkg-ghidra"

echo "==> Building Shared Native Language Runtime Layers..."
echo "  -> prismbench/tool-rt-rust:local (Rust 1.97.1 read-only layer: cargo/rustc/rustfmt/clippy/rustdoc/rustup)"
docker buildx build -t prismbench/tool-rt-rust:local --load "$SCRIPT_DIR/layers/rt-rust"

echo "==> Building Minimal Capability-Isolated Pod Bases..."
echo "  -> prismbench/tool-pod-sage:local (SageMath 10.10 via official conda-forge/micromamba, lazy)"
docker buildx build -t prismbench/tool-pod-sage:local --load "$SCRIPT_DIR/pods/pod-sage"

echo "  -> prismbench/tool-pod-pwn:local (gdb + gcc + SYS_PTRACE base, no embedded Python)"
docker buildx build -t prismbench/tool-pod-pwn:local --load "$SCRIPT_DIR/pods/pod-pwn"

echo "  -> prismbench/tool-pod-re:local (Debian Bookworm glibc radare2 + multiarch binutils + llvm-objdump + bpftool, shares glibc rt-jdk21)"
docker buildx build -t prismbench/tool-pod-re:local --load "$SCRIPT_DIR/pods/pod-re"

echo "  -> prismbench/tool-pod-web:local (curl + dig + whois)"
docker buildx build -t prismbench/tool-pod-web:local --load "$SCRIPT_DIR/pods/pod-web"

echo "  -> prismbench/tool-pod-misc:local (tshark, binwalk, exiftool, jq, rg, xxd, 7z)"
docker buildx build -t prismbench/tool-pod-misc:local --load "$SCRIPT_DIR/pods/pod-misc"

echo "  -> prismbench/tool-pod-qemu:local (QEMU user+system multi-arch, amd64/i386/arm/riscv64/mips sysroots, gdb-multiarch, qemu-img, cpio)"
docker buildx build -t prismbench/tool-pod-qemu:local --load "$SCRIPT_DIR/pods/pod-qemu"

echo "  -> prismbench/tool-pod-blockchain:local (Foundry forge/cast/anvil/chisel, solc/solc-select, slither, vyper, circom 2.2.3, snarkjs, zk-node + circomlibjs/ethers, lazy)"
docker buildx build -t prismbench/tool-pod-blockchain:local --load "$SCRIPT_DIR/pods/pod-blockchain"

echo "  -> prismbench/tool-pod-cc:local (Shared C/C++/LLVM native build pod: gcc/g++/clang/lld/cmake/ninja/make/pkg-config/nasm + rt-rust host, lazy)"
docker buildx build -t prismbench/tool-pod-cc:local --load "$SCRIPT_DIR/pods/pod-cc"

echo "==> All PrismBench ToolDock diamond layers & pod bases built successfully!"
