#!/usr/bin/env bash
set -euo pipefail

KERNEL="${1:-build/goos.elf}"
TIMEOUT_SEC="${2:-20}"

if [[ ! -f "$KERNEL" ]]; then
  echo "ERROR: kernel ELF not found at $KERNEL"
  exit 1
fi

TMPDIR_TEST=$(mktemp -d)
trap 'rm -rf "$TMPDIR_TEST"' EXIT

DISK="$TMPDIR_TEST/test_disk.img"
dd if=/dev/zero of="$DISK" bs=1024 count=4096 status=none

run_shell_session() {
  local log_file="$1"
  local script="$2"
  python3 - "$KERNEL" "$DISK" "$TIMEOUT_SEC" "$log_file" "$script" <<'PY'
import subprocess, sys, time, os

kernel, disk, timeout_s, log_path, script = sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4], sys.argv[5]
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
proc = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)

output = bytearray()
deadline = time.time() + timeout_s

# Wait briefly for boot prompt, then feed commands one line at a time.
lines = [ln for ln in script.splitlines() if ln.strip()]
time.sleep(0.6)
for ln in lines:
    proc.stdin.write((ln + "\n").encode("ascii"))
    proc.stdin.flush()
    time.sleep(0.15)
proc.stdin.close()

try:
    out, _ = proc.communicate(timeout=max(1, int(deadline - time.time())))
except subprocess.TimeoutExpired:
    proc.kill()
    out, _ = proc.communicate()
    with open(log_path, "wb") as f:
        f.write(out)
    print(f"[harness] ERROR: QEMU timed out after {timeout_s}s", file=sys.stderr)
    sys.exit(124)

with open(log_path, "wb") as f:
    f.write(out)

if proc.returncode != 0:
    print(f"[harness] ERROR: QEMU exited with status {proc.returncode}", file=sys.stderr)
    sys.exit(proc.returncode)
PY
}

echo "[harness] === Session #1: Interactive shell commands + persistent file write ==="
LOG1="$TMPDIR_TEST/session1.log"
run_shell_session "$LOG1" "
uname
uptime
meminfo
ps
ls
cat /proc/version
mkdir /notes
write /notes/hello.txt Hello from GoOS interactive shell!
cat /notes/hello.txt
hexdump /notes/hello.txt
demo
poweroff
"
cat "$LOG1"

grep -q "Welcome to GoOS" "$LOG1"
grep -q "GoOS 0.6.0-m6 aarch64 EL1" "$LOG1"
grep -q "MMU=true" "$LOG1"
grep -q "heartbeat" "$LOG1"
grep -q "shell" "$LOG1"
grep -q "Hello from GoOS interactive shell!" "$LOG1"
grep -q "DEMO_OK" "$LOG1"
grep -q "Goodbye!" "$LOG1"

echo "[harness] === Session #2: Reboot & read shell-created file off VirtIO disk ==="
LOG2="$TMPDIR_TEST/session2.log"
run_shell_session "$LOG2" "
cd /notes
pwd
cat hello.txt
poweroff
"
cat "$LOG2"

grep -q "GoFS mounted existing persistent volume" "$LOG2"
grep -q "/notes" "$LOG2"
grep -q "Hello from GoOS interactive shell!" "$LOG2"

echo "[harness] SUCCESS: All Milestone 6 interactive shell & persistence assertions passed!"
