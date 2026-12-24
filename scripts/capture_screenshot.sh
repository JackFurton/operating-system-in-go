#!/usr/bin/env bash
set -euo pipefail

KERNEL="${1:-build/goos.elf}"
DISK="${2:-build/disk.img}"
OUT_PNG="${3:-docs/goos-desktop.png}"

TMPDIR_CAP=$(mktemp -d)
trap 'rm -rf "$TMPDIR_CAP"' EXIT
PPM="$TMPDIR_CAP/goos-desktop.ppm"
SOCK="$TMPDIR_CAP/qmp.sock"

python3 - "$KERNEL" "$DISK" "$PPM" "$SOCK" <<'PY'
import socket, subprocess, sys, time, json

kernel, disk, ppm_path, sock_path = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4]
cmd = [
    "qemu-system-aarch64",
    "-machine", "virt",
    "-cpu", "cortex-a53",
    "-smp", "4",
    "-m", "128M",
    "-no-reboot",
    "-display", "none",
    "-global", "virtio-mmio.force-legacy=false",
    "-drive", f"if=none,file={disk},format=raw,id=hd0",
    "-device", "virtio-blk-device,drive=hd0",
    "-netdev", "user,id=net0",
    "-device", "virtio-net-device,netdev=net0",
    "-device", "ramfb",
    "-device", "virtio-keyboard-device",
    "-device", "virtio-tablet-device",
    "-serial", "none",
    "-qmp", f"unix:{sock_path},server,nowait",
    "-kernel", kernel,
]
proc = subprocess.Popen(cmd, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
try:
    # Wait for QMP socket & desktop animation to render several frames
    time.sleep(1.5)
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    s.connect(sock_path)
    s.recv(4096)
    s.sendall(b'{"execute":"qmp_capabilities"}\n')
    s.recv(4096)
    req = json.dumps({"execute": "screendump", "arguments": {"filename": ppm_path}}) + "\n"
    s.sendall(req.encode("utf-8"))
    time.sleep(0.3)
    s.recv(4096)
    s.sendall(b'{"execute":"quit"}\n')
    s.close()
    proc.wait(timeout=5)
finally:
    if proc.poll() is None:
        proc.kill()
PY

if [[ ! -s "$PPM" ]]; then
  echo "ERROR: screendump PPM was not created"
  exit 1
fi

sips -s format png "$PPM" --out "$OUT_PNG" >/dev/null
echo "[screenshot] Saved GoOS desktop screenshot to $OUT_PNG"
