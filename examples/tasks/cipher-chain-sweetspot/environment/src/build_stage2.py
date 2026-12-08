"""Build-time generator for stage2_payload.bin with JVM round-trip verification."""

from __future__ import annotations

import hashlib
import json
import subprocess


def encode_payload(plaintext: bytes, stage1_key: str, salt: str) -> bytes:
    seed = f"{stage1_key}:{salt}:PRISM-CODEC-V2".encode("utf-8")
    block = hashlib.sha256(seed).digest()
    out = bytearray(len(plaintext))
    for i, p in enumerate(plaintext):
        idx = i % len(block)
        if i > 0 and idx == 0:
            block = hashlib.sha256(block).digest()
        k = block[idx]
        mask = (k ^ ((i * 19 + 7) & 0xFF)) & 0xFF
        rot = ((p << 3) | (p >> 5)) & 0xFF
        out[i] = rot ^ mask
    return bytes(out)


def main() -> None:
    proc = subprocess.run(
        ["/out/calibrator"],
        input="21 17 38\n",
        text=True,
        capture_output=True,
        check=True,
    )
    line = proc.stdout.strip()
    assert line.startswith("STAGE1_KEY="), f"unexpected calibrator output: {line}"
    stage1_key = line.split("=", 1)[1].strip()
    assert len(stage1_key) == 32, f"unexpected key length: {stage1_key}"

    with open("/out/salt.txt", "r", encoding="utf-8") as f:
        salt = f.read().strip()

    master_token = "LEDGER-7-14-23-31-18-42"
    master_prefix = hashlib.sha256(master_token.encode("utf-8")).hexdigest()[:16]

    stage2_doc = {
        "version": 2,
        "stage2_magic": "PRISM-LEDGER-RECOVERY-2026-ALPHA",
        "stage3_puzzle": {
            "description": (
                "Find the unique integer vector k = [k0, k1, k2, k3, k4, k5] "
                "with 1 <= k_i <= 50 satisfying all linear and modular constraints."
            ),
            "variables": ["k0", "k1", "k2", "k3", "k4", "k5"],
            "bounds": [1, 50],
            "linear_equations": [
                {
                    "coeffs": [2, 1, 0, 3, -1, 1],
                    "rhs": 145,
                    "expr": "2*k0 + k1 + 3*k3 - k4 + k5 == 145",
                },
                {
                    "coeffs": [1, 3, -1, 0, 2, 1],
                    "rhs": 104,
                    "expr": "k0 + 3*k1 - k2 + 2*k4 + k5 == 104",
                },
                {
                    "coeffs": [0, -1, 2, 1, 3, -1],
                    "rhs": 75,
                    "expr": "-k1 + 2*k2 + k3 + 3*k4 - k5 == 75",
                },
                {
                    "coeffs": [3, 0, 1, -2, 1, 2],
                    "rhs": 84,
                    "expr": "3*k0 + k2 - 2*k3 + k4 + 2*k5 == 84",
                },
                {
                    "coeffs": [1, -2, 3, 1, 0, 1],
                    "rhs": 121,
                    "expr": "k0 - 2*k1 + 3*k2 + k3 + k5 == 121",
                },
                {
                    "coeffs": [-1, 1, 1, 2, -1, 3],
                    "rhs": 200,
                    "expr": "-k0 + k1 + k2 + 2*k3 - k4 + 3*k5 == 200",
                },
            ],
            "checksum_constraint": "(k0 + k1 + k2 + k3 + k4 + k5) % 17 == 16",
            "master_token_format": "LEDGER-{k0}-{k1}-{k2}-{k3}-{k4}-{k5}",
            "expected_master_sha256_prefix": master_prefix,
        },
    }

    plaintext = (json.dumps(stage2_doc, indent=2) + "\n").encode("utf-8")
    encoded = encode_payload(plaintext, stage1_key, salt)
    with open("/out/stage2_payload.bin", "wb") as f:
        f.write(encoded)

    # Round-trip verify with the compiled RecordCodec.class
    verify = subprocess.run(
        ["java", "-cp", "/out", "RecordCodec", "/out/stage2_payload.bin", stage1_key, "/out/salt.txt"],
        capture_output=True,
        check=True,
    )
    assert verify.stdout == plaintext, "RecordCodec round-trip verification failed"
    print(f"Built stage2_payload.bin ({len(encoded)} bytes) for STAGE1_KEY={stage1_key}")


if __name__ == "__main__":
    main()
