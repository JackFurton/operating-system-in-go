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

def qmp_cmd(sock, payload):
    sock.sendall((json.dumps(payload) + "\n").encode("utf-8"))
    time.sleep(0.05)
    try:
        sock.recv(4096)
    except Exception:
        pass

def send_keys(sock, qcodes, delay=0.06):
    keys = [{"type": "qcode", "data": kc} for kc in qcodes]
    qmp_cmd(sock, {"execute": "send-key", "arguments": {"keys": keys}})
    time.sleep(delay)

CHAR_TO_QCODE = {
    ":": ["shift", "semicolon"],
    "/": ["slash"],
    ".": ["dot"],
    "-": ["minus"],
    "_": ["shift", "minus"],
}

def type_text(sock, text):
    for ch in text:
        if ch in CHAR_TO_QCODE:
            send_keys(sock, CHAR_TO_QCODE[ch], delay=0.04)
        else:
            send_keys(sock, [ch], delay=0.04)

try:
    # Wait for QMP socket, 4-core SMP boot, network stack, and desktop init
    time.sleep(1.8)
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    s.settimeout(2.0)
    s.connect(sock_path)
    s.recv(4096)
    qmp_cmd(s, {"execute": "qmp_capabilities"})

    # Open 7:Web Browser (Alt+7) alongside System Monitor & Terminal,
    # then navigate to http://127.0.0.1/ over the live loopback TCP/IP stack.
    send_keys(s, ["alt", "7"], delay=0.4)
    send_keys(s, ["l"], delay=0.15)
    send_keys(s, ["ctrl", "u"], delay=0.15)
    type_text(s, "http://127.0.0.1/")
    send_keys(s, ["ret"], delay=1.2)

    qmp_cmd(s, {"execute": "screendump", "arguments": {"filename": ppm_path}})
    time.sleep(0.3)
    qmp_cmd(s, {"execute": "quit"})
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
