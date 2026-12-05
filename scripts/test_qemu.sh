#!/usr/bin/env bash
set -euo pipefail

KERNEL="${1:-build/goos.elf}"
TIMEOUT_SEC="${2:-25}"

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
  local check_http="$3"
  python3 - "$KERNEL" "$DISK" "$TIMEOUT_SEC" "$log_file" "$script" "$check_http" <<'PY'
import subprocess, sys, time, urllib.request

kernel, disk, timeout_s, log_path, script, check_http = (
    sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4], sys.argv[5], sys.argv[6] == "1"
)
cmd = [
    "qemu-system-aarch64",
    "-machine", "virt",
    "-cpu", "cortex-a53",
    "-smp", "4",
    "-m", "128M",
    "-display", "none",
    "-serial", "stdio",
    "-no-reboot",
    "-global", "virtio-mmio.force-legacy=false",
    "-drive", f"if=none,file={disk},format=raw,id=hd0",
    "-device", "virtio-blk-device,drive=hd0",
    "-netdev", "user,id=net0,hostfwd=tcp:127.0.0.1:18081-:80",
    "-device", "virtio-net-device,netdev=net0",
    "-device", "ramfb",
    "-device", "virtio-keyboard-device",
    "-kernel", kernel,
]
proc = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
deadline = time.time() + timeout_s

lines = [ln for ln in script.splitlines() if ln.strip()]
time.sleep(0.9)

http_results = []
if check_http:
    for path in ("/api/status", "/proc/version"):
        url = f"http://127.0.0.1:18081{path}"
        ok = False
        for _ in range(10):
            try:
                with urllib.request.urlopen(url, timeout=2) as resp:
                    body = resp.read().decode("utf-8", errors="replace").strip()
                    http_results.append((path, resp.status, body))
                    ok = True
                    break
            except Exception:
                time.sleep(0.2)
        if not ok:
            proc.kill()
            print(f"[harness] ERROR: HTTP request to {url} failed", file=sys.stderr)
            sys.exit(2)

for ln in lines:
    proc.stdin.write((ln + "\n").encode("ascii"))
    proc.stdin.flush()
    delay = 0.7 if ln.startswith("ping") else 0.18
    time.sleep(delay)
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
    for path, status, body in http_results:
        f.write(f"\n[host-http] GET {path} -> HTTP {status}: {body}\n".encode("utf-8"))

if proc.returncode != 0:
    print(f"[harness] ERROR: QEMU exited with status {proc.returncode}", file=sys.stderr)
    sys.exit(proc.returncode)
PY
}

echo "[harness] === Session #1: Full GoOS Boot (Net+HTTP + EL0 + MMU + Sched + VirtIO + GoFS + GUI) ==="
LOG1="$TMPDIR_TEST/session1.log"
run_session "$LOG1" "
uname
cores bench
ifconfig
ping 10.0.2.2
exec /bin/hello
exec /bin/fib
exec /bin/fault
calc (10 + 5) * 3 - 7
run /scripts/demo.gs
edit /scripts/custom.gs
let x = 21
print \"custom =\", x * 2
:wq
run /scripts/custom.gs
mkdir /notes
write /notes/hello.txt Hello from GoOS v1.0!
cat /notes/hello.txt
demo
poweroff
" 1
cat "$LOG1"

grep -q "Welcome to GoOS" "$LOG1"
grep -q "GoOS 1.0.0 aarch64 EL1" "$LOG1"
grep -q "\[smp\]  4/4 Cortex-A53 cores online" "$LOG1"
grep -q "\[smp\] Parallel primes < 100000 across 4 cores: count=9592" "$LOG1"
grep -q "\[net\]  virtio-net" "$LOG1"
grep -q "64 bytes from 10.0.2.2: icmp_seq=1" "$LOG1"
grep -q '\[host-http\] GET /api/status -> HTTP 200: {"os":"GoOS","version":"1.0.0"' "$LOG1"
grep -q '\[host-http\] GET /proc/version -> HTTP 200: GoOS 1.0.0' "$LOG1"
grep -q "\[el0:/bin/hello\] Hello from unprivileged EL0 userspace!" "$LOG1"
grep -q "0 1 1 2 3 5 8 13 21 34 55 89 144 233 377 610" "$LOG1"
grep -q "\[el0-fault\] Killed user process: EC=0x24" "$LOG1"
grep -q "^38" "$LOG1"
grep -q "Total sum = 88" "$LOG1"
grep -q "custom = 42" "$LOG1"
grep -q "Hello from GoOS v1.0!" "$LOG1"
grep -q "DEMO_OK" "$LOG1"

echo "[harness] === Session #2: Reboot & verify GoFS persistence ==="
LOG2="$TMPDIR_TEST/session2.log"
run_session "$LOG2" "
cd /notes
cat hello.txt
run /scripts/custom.gs
poweroff
" 0
cat "$LOG2"

grep -q "GoFS mounted existing persistent volume" "$LOG2"
grep -q "Hello from GoOS v1.0!" "$LOG2"
grep -q "custom = 42" "$LOG2"

echo "[harness] SUCCESS: All GoOS v1.0.0 full-stack assertions passed!"
