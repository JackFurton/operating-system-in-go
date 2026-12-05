#!/usr/bin/env bash
set -euo pipefail

KERNEL="${1:-build/goos.elf}"
TIMEOUT_SEC="${2:-15}"

if [[ ! -f "$KERNEL" ]]; then
  echo "ERROR: kernel ELF not found at $KERNEL"
  exit 1
fi

TMPDIR_TEST=$(mktemp -d)
trap 'rm -rf "$TMPDIR_TEST"' EXIT

DISK="$TMPDIR_TEST/test_disk.img"
dd if=/dev/zero of="$DISK" bs=1024 count=4096 status=none

run_boot() {
  local log_file="$1"
  python3 - "$KERNEL" "$DISK" "$TIMEOUT_SEC" "$log_file" <<'PY'
import subprocess, sys

kernel, disk, timeout_s, log_path = sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4]
cmd = [
    "qemu-system-aarch64",
    "-machine", "virt",
    "-cpu", "cortex-a53",
    "-m", "128M",
    "-nographic",
    "-no-reboot",
    "-global", "virtio-mmio.force-legacy=false",
    "-drive", f"if=none,file={disk},format=raw,id=hd0",
    "-device", "virtio-blk-device,drive=hd0",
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
}

echo "[harness] === Boot #1: Format fresh VirtIO disk & write persistent file ==="
LOG1="$TMPDIR_TEST/boot1.log"
run_boot "$LOG1"
cat "$LOG1"

grep -q "Welcome to GoOS" "$LOG1"
grep -q "\[virtio\] Block device" "$LOG1"
grep -q "GoFS freshly formatted" "$LOG1"
grep -q "PERSISTENCE_WRITTEN_BOOT1" "$LOG1"
grep -q "ALL M5 SELF-TESTS PASSED" "$LOG1"

echo "[harness] === Boot #2: Reboot with SAME disk & verify persistence ==="
LOG2="$TMPDIR_TEST/boot2.log"
run_boot "$LOG2"
cat "$LOG2"

grep -q "GoFS mounted existing persistent volume" "$LOG2"
grep -q "PERSISTENCE_VERIFIED_ACROSS_REBOOT" "$LOG2"
grep -q "ALL M5 SELF-TESTS PASSED" "$LOG2"

echo "[harness] SUCCESS: All Milestone 5 + persistence across reboot assertions passed!"
