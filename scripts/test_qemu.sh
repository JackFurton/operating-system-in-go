#!/usr/bin/env bash
set -euo pipefail

KERNEL="${1:-build/goos.elf}"
TIMEOUT_SEC="${2:-15}"

if [[ ! -f "$KERNEL" ]]; then
  echo "ERROR: kernel ELF not found at $KERNEL"
  exit 1
fi

LOG=$(mktemp)
trap 'rm -f "$LOG"' EXIT

echo "[harness] Booting $KERNEL in QEMU (timeout ${TIMEOUT_SEC}s)..."

# Run QEMU with a hard timeout so a hang never stalls CI.
python3 - "$KERNEL" "$TIMEOUT_SEC" "$LOG" <<'PY'
import subprocess, sys

kernel, timeout_s, log_path = sys.argv[1], int(sys.argv[2]), sys.argv[3]
cmd = [
    "qemu-system-aarch64",
    "-machine", "virt",
    "-cpu", "cortex-a53",
    "-m", "128M",
    "-nographic",
    "-no-reboot",
    "-kernel", kernel,
]
with open(log_path, "wb") as f:
    try:
        proc = subprocess.run(cmd, stdout=f, stderr=subprocess.STDOUT, timeout=timeout_s)
        rc = proc.returncode
    except subprocess.TimeoutExpired:
        print(f"[harness] ERROR: QEMU timed out after {timeout_s}s", file=sys.stderr)
        sys.exit(124)

if rc != 0:
    print(f"[harness] ERROR: QEMU exited with status {rc}", file=sys.stderr)
    sys.exit(rc)
PY

cat "$LOG"

# Verify expected Milestone 1 + 2 + 3 boot output.
grep -q "Welcome to GoOS" "$LOG"
grep -q "\[boot\] Exception Level : EL1" "$LOG"
grep -q "\[mm\]   AArch64 MMU     : enabled=true" "$LOG"
grep -q "\[irq\]  GICv2 initialized" "$LOG"
grep -q "ALL M3 SELF-TESTS PASSED" "$LOG"

echo "[harness] SUCCESS: All Milestone 3 assertions passed!"
