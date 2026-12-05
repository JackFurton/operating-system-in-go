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

run_session() {
  local log_file="$1"
  local script="$2"
  python3 - "$KERNEL" "$DISK" "$TIMEOUT_SEC" "$log_file" "$script" <<'PY'
import subprocess, sys, time

kernel, disk, timeout_s, log_path, script = sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4], sys.argv[5]
cmd = [
    "qemu-system-aarch64",
    "-machine", "virt",
    "-cpu", "cortex-a53",
    "-m", "128M",
    "-display", "none",
    "-serial", "stdio",
    "-no-reboot",
    "-global", "virtio-mmio.force-legacy=false",
    "-drive", f"if=none,file={disk},format=raw,id=hd0",
    "-device", "virtio-blk-device,drive=hd0",
    "-device", "ramfb",
    "-device", "virtio-keyboard-device",
    "-kernel", kernel,
]
proc = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
deadline = time.time() + timeout_s

lines = [ln for ln in script.splitlines() if ln.strip()]
time.sleep(0.8)
for ln in lines:
    proc.stdin.write((ln + "\n").encode("ascii"))
    proc.stdin.flush()
    time.sleep(0.18)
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
    print(f"[harness] ERROR: QEMU exited with status {rc}", file=sys.stderr)
    sys.exit(proc.returncode)
PY
}

echo "[harness] === Session #1: Full GoOS Boot (EL0 ELF + MMU + Sched + VirtIO + GoFS + GUI + Shell) ==="
LOG1="$TMPDIR_TEST/session1.log"
run_session "$LOG1" "
uname
uptime
meminfo
ps
ls /bin
exec /bin/hello
exec /bin/fib
exec /bin/fault
mkdir /notes
write /notes/hello.txt Hello from GoOS v0.8!
cat /notes/hello.txt
demo
poweroff
"
cat "$LOG1"

grep -q "Welcome to GoOS" "$LOG1"
grep -q "GoOS 0.8.0 aarch64 EL1" "$LOG1"
grep -q "MMU=true" "$LOG1"
grep -q "\[gui\]  ramfb 800x600 XRGB8888 + virtio-kbd" "$LOG1"
grep -q "\[el0:/bin/hello\] Hello from unprivileged EL0 userspace!" "$LOG1"
grep -q "\[exec\] /bin/hello exited with status 0" "$LOG1"
grep -q "0 1 1 2 3 5 8 13 21 34 55 89 144 233 377 610" "$LOG1"
grep -q "\[el0-fault\] Killed user process: EC=0x24" "$LOG1"
grep -q "\[exec\] /bin/fault exited with status -11" "$LOG1"
grep -q "Hello from GoOS v0.8!" "$LOG1"
grep -q "DEMO_OK" "$LOG1"
grep -q "Goodbye!" "$LOG1"

echo "[harness] === Session #2: Reboot & verify GoFS persistence ==="
LOG2="$TMPDIR_TEST/session2.log"
run_session "$LOG2" "
cd /notes
cat hello.txt
poweroff
"
cat "$LOG2"

grep -q "GoFS mounted existing persistent volume" "$LOG2"
grep -q "Hello from GoOS v0.8!" "$LOG2"

echo "[harness] SUCCESS: All GoOS v0.8 full-stack assertions passed!"
