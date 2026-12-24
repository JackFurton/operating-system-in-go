#!/usr/bin/env bash
set -euo pipefail

KERNEL="${1:-build/goos.elf}"
TIMEOUT_SEC="${2:-60}"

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
import http.server, socketserver, subprocess, sys, threading, time, urllib.request

kernel, disk, timeout_s, log_path, script, check_http = (
    sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4], sys.argv[5], sys.argv[6] == "1"
)

# Optional local HTTP server reachable from QEMU SLIRP guest at http://10.0.2.2:<port>
httpd = None
host_http_port = 0
if check_http:
    class LocalHandler(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            if self.path == "/wave1":
                payload = b"GoOS-Wave1-Curl-OK\n"
                self.send_response(200)
                self.send_header("Content-Type", "text/plain")
                self.send_header("Content-Length", str(len(payload)))
                self.send_header("Connection", "close")
                self.end_headers()
                self.wfile.write(payload)
            else:
                self.send_response(404)
                self.send_header("Content-Length", "0")
                self.end_headers()
        def log_message(self, fmt, *args):
            pass

    class ReusableTCPServer(socketserver.ThreadingTCPServer):
        allow_reuse_address = True

    httpd = ReusableTCPServer(("127.0.0.1", 0), LocalHandler)
    host_http_port = httpd.server_address[1]
    t = threading.Thread(target=httpd.serve_forever, daemon=True)
    t.start()

def stop_httpd():
    if httpd is not None:
        httpd.shutdown()
        httpd.server_close()

script = script.replace("__HOST_HTTP_PORT__", str(host_http_port))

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
    "-device", "virtio-tablet-device",
    "-kernel", kernel,
]
proc = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
deadline = time.time() + timeout_s

lines = [ln for ln in script.splitlines() if ln.strip()]
time.sleep(0.9)

http_results = []
if check_http:
    for path in ("/api/status", "/proc/version", "/api/diagnostics"):
        url = f"http://127.0.0.1:18081{path}"
        ok = False
        for _ in range(10):
            try:
                with urllib.request.urlopen(url, timeout=3) as resp:
                    body = resp.read().decode("utf-8", errors="replace")
                    server_hdr = resp.headers.get("Server", "")
                    http_results.append((path, resp.status, server_hdr, body))
                    ok = True
                    break
            except Exception:
                time.sleep(0.2)
        if not ok:
            proc.kill()
            stop_httpd()
            print(f"[harness] ERROR: HTTP request to {url} failed", file=sys.stderr)
            sys.exit(2)

for ln in lines:
    if ln.startswith("__RAW__:"):
        raw = ln[len("__RAW__:"):].encode("latin-1").decode("unicode_escape").encode("latin-1")
        proc.stdin.write(raw)
        proc.stdin.flush()
        time.sleep(0.30)
        continue
    proc.stdin.write((ln + "\n").encode("ascii"))
    proc.stdin.flush()
    if ln.startswith("ping"):
        delay = 0.7
    elif ln.startswith("proctest") or ln.startswith("/bin/proctest"):
        delay = 1.4
    elif ln.startswith("/bin/ush") or ln.startswith("/bin/netcat") or "netcat " in ln or "/bin/ush " in ln:
        delay = 0.55
    elif ln.startswith("curl") or ln.startswith("httpget") or ln.startswith("cores "):
        delay = 0.5
    elif ln.startswith("nano ") or ln.startswith("edit --tui"):
        delay = 0.35
    else:
        delay = 0.18
    time.sleep(delay)
proc.stdin.close()

try:
    out, _ = proc.communicate(timeout=max(1, int(deadline - time.time())))
except subprocess.TimeoutExpired:
    proc.kill()
    out, _ = proc.communicate()
    stop_httpd()
    with open(log_path, "wb") as f:
        f.write(out)
    print(f"[harness] ERROR: QEMU timed out after {timeout_s}s", file=sys.stderr)
    sys.exit(124)

stop_httpd()

with open(log_path, "wb") as f:
    f.write(out)
    for path, status, server_hdr, body in http_results:
        if path == "/api/diagnostics":
            f.write(f"\n[host-http] GET {path} -> HTTP {status} (server={server_hdr}, bytes={len(body)})\n".encode("utf-8"))
            if len(body) <= 2048:
                print(f"[harness] ERROR: /api/diagnostics too small ({len(body)} bytes, expected >2048)", file=sys.stderr)
                sys.exit(3)
            f.write(body.encode("utf-8"))
            f.write(b"\n")
        else:
            f.write(f"\n[host-http] GET {path} -> HTTP {status} (server={server_hdr}): {body.strip()}\n".encode("utf-8"))

if proc.returncode != 0:
    print(f"[harness] ERROR: QEMU exited with status {proc.returncode}", file=sys.stderr)
    sys.exit(proc.returncode)
PY
}

echo "[harness] === Session #1: Full GoOS v2.0.0 Boot (SMP + GoHeap + Loopback/Net/HTTP/DNS/Curl + EL0 POSIX/ush/netcat + GoScript v2 + TUI + GoFS v2 + Shell + WM) ==="
LOG1="$TMPDIR_TEST/session1.log"
run_session "$LOG1" "
uname
cat /proc/version
meminfo
cat /proc/meminfo
cores bench
cat /proc/cpuinfo
ifconfig
ping 10.0.2.2
ping 127.0.0.1
nslookup 10.0.2.2
nslookup bad..host
exec /bin/hello foo bar
hello wave1 args
echo \"hello_rc=\$?\"
fib
exec /bin/fault
calc (10 + 5) * 3 - 7
run /scripts/demo.gs
edit /scripts/custom.gs
let x = 21
print \"custom =\", x * 2
:wq
run /scripts/custom.gs
mkdir /notes
write /notes/hello.txt Hello from GoOS v2.0!
cat /notes/hello.txt
export WAVE=wave1 && echo \"var=\$WAVE\"
echo alpha > /notes/pipe.txt && echo beta >> /notes/pipe.txt && echo gamma >> /notes/pipe.txt
cat /notes/pipe.txt | grep beta
cat /notes/pipe.txt | wc -l
cat /notes/pipe.txt | head -n 2 | wc -l
echo discard > /dev/null && echo \"devnull\"\"_ok\"
cat /no_such_file && echo \"short\"\"_circuit_fail\"
cp /notes/pipe.txt /notes/pipe_copy.txt && mv /notes/pipe_copy.txt /notes/pipe_moved.txt
cat /notes/pipe_moved.txt | grep gamma
curl http://10.0.2.2:__HOST_HTTP_PORT__/wave1 > /notes/curled.txt && cat /notes/curled.txt
curl https://example.com
curl http://127.0.0.1/ > /notes/lo_home.html && grep \"GoOS 2.0.0\" /notes/lo_home.html
curl http://10.0.2.15/api/diagnostics > /notes/lo_diag.txt && echo -n \"lo_diag_\"\"bytes=\" && wc -c /notes/lo_diag.txt
grep segment-line-31 /notes/lo_diag.txt
uls /bin
ucat /README.txt | uwc -l
ucat /README.txt | uwc -l > /notes/uwc.txt && echo -n \"uwc_\"\"lines=\" && cat /notes/uwc.txt
uls /bin | ugrep ucat
sysinfo > /notes/sys.txt && cat /notes/sys.txt
/bin/ush -c \"cd /etc && pwd && ucat motd\"
echo -n \"ush_\"\"pipe=\" && /bin/ush -c \"uls /bin | ugrep ush | uwc -l\"
/bin/ush -c \"ucat /README.txt > /tmp/ush.txt && ucat /tmp/ush.txt\"
/bin/netcat 127.0.0.1 80 \"GET /api/status HTTP/1.0\\r\\nHost: 127.0.0.1\\r\\n\\r\\n\"
echo \"netcat_rc=\$?\"
/bin/proctest
echo \"proctest_rc=\$?\"
httpget http://10.0.2.2:__HOST_HTTP_PORT__/wave1 > /notes/httpget.txt && echo -n \"httpget=\" && cat /notes/httpget.txt
edit /scripts/wave2.gs
fn fact(n)
  if n <= 1
    return 1
  else
    return n * fact(n - 1)
  end
end
let s = \"GS2_\" + \"concat_\" + argv(1)
let i = 0
let acc = 0
while i < 5
  i = i + 1
  if i == 3
    acc = acc + 10
  else
    acc = acc + i
  end
end
writefile(\"/notes/gs_io.txt\", s + \"_\" + str(fact(6)) + \"_\" + str(acc) + \"_argc\" + str(argc()))
print \"SKIP_LINE\"
print readfile(\"/notes/gs_io.txt\")
:wq
run /scripts/wave2.gs alpha | grep GS2_
nano /notes/nano_ok.txt
__RAW__:nano_tui_saved\x13\x18
cat /notes/nano_ok.txt
edit --tui /notes/nano_ok.txt
__RAW__:\x18
echo \"tui_\"\"smoke_ok\"
demo
poweroff
" 1
cat "$LOG1"

grep -q "Welcome to GoOS v2.0.0" "$LOG1"
grep -q "GoOS 2.0.0 aarch64 EL1" "$LOG1"
grep -q "GoOS 2.0.0 (AArch64 bare-metal, TinyGo)" "$LOG1"
grep -q "GoHeap: go_heap_used=" "$LOG1"
grep -q "go_heap_used: " "$LOG1"
grep -q "go_heap_cap: " "$LOG1"
grep -q "go_heap_chunks: " "$LOG1"
grep -q "\[smp\]  4/4 Cortex-A53 cores online" "$LOG1"
grep -q "\[smp\] Parallel primes < 100000 across 4 cores: count=9592" "$LOG1"
grep -q "\[gui\].*virtio-tablet" "$LOG1"
grep -q "CPU  STATE    MMU  TICKS    SWITCHES  SCHED_RUNS" "$LOG1"

# Verify 4-core SMP telemetry in /proc/cpuinfo: cores 0..3 all ONLINE, MMU on, ticks>0, switches>0
python3 - "$LOG1" <<'PY'
import re, sys
text = open(sys.argv[1], "r", errors="replace").read()
m = re.search(r"CPU\s+STATE\s+MMU\s+TICKS\s+SWITCHES\s+SCHED_RUNS\s+JOBS\s+LAST_PRIMES\r?\n((?:.*\r?\n){4})", text)
if not m:
    print("[harness] ERROR: /proc/cpuinfo SMP telemetry table not found", file=sys.stderr)
    sys.exit(5)
rows = [ln.strip() for ln in m.group(1).splitlines() if ln.strip()]
seen = set()
for row in rows:
    parts = row.split()
    if len(parts) < 8:
        continue
    cid, state, mmu = int(parts[0]), parts[1], parts[2]
    ticks, switches, runs = int(parts[3]), int(parts[4]), int(parts[5])
    if state != "ONLINE" or mmu != "on" or ticks <= 0 or switches <= 0:
        print(f"[harness] ERROR: Core {cid} unhealthy in /proc/cpuinfo: {row}", file=sys.stderr)
        sys.exit(6)
    seen.add(cid)
if seen != {0, 1, 2, 3}:
    print(f"[harness] ERROR: Expected cores 0..3 online in /proc/cpuinfo, got {sorted(seen)}", file=sys.stderr)
    sys.exit(7)
PY

grep -q "\[net\]  virtio-net" "$LOG1"
grep -q "64 bytes from 10.0.2.2: icmp_seq=1" "$LOG1"
grep -q "64 bytes from 127.0.0.1: icmp_seq=1" "$LOG1"
grep -q '\[host-http\] GET /api/status -> HTTP 200 (server=GoOS/2.0.0): {"os":"GoOS","version":"2.0.0"' "$LOG1"
grep -q '\[host-http\] GET /proc/version -> HTTP 200 (server=GoOS/2.0.0): GoOS 2.0.0' "$LOG1"
grep -q '\[host-http\] GET /api/diagnostics -> HTTP 200 (server=GoOS/2.0.0' "$LOG1"
grep -q "=== GoOS 2.0.0 Network & Kernel Diagnostics ===" "$LOG1"
grep -q "segment-line-31:" "$LOG1"
grep -q "<title>GoOS 2.0.0</title>" "$LOG1"
grep -q "<h1>GoOS 2.0.0 (AArch64 Bare-Metal)</h1>" "$LOG1"
python3 - "$LOG1" <<'PY'
import re, sys
text = open(sys.argv[1], "r", errors="replace").read()
m = re.search(r"lo_diag_bytes=\s*(\d+)", text)
if not m:
    print("[harness] ERROR: lo_diag_bytes not found in log", file=sys.stderr)
    sys.exit(9)
nbytes = int(m.group(1))
if nbytes <= 3900:
    print(f"[harness] ERROR: loopback /api/diagnostics too small ({nbytes} bytes, expected >3900)", file=sys.stderr)
    sys.exit(10)
PY
grep -q "Address: 10.0.2.2" "$LOG1"
grep -q "nslookup: bad..host: DNS resolution failed" "$LOG1"
grep -q "\[el0:/bin/hello\] Hello from unprivileged EL0 userspace!" "$LOG1"
grep -q "\[el0:/bin/hello\] argc=3 arg=/bin/hello arg=foo arg=bar" "$LOG1"
grep -q "\[el0:/bin/hello\] argc=3 arg=hello arg=wave1 arg=args" "$LOG1"
grep -q "\[el0:/bin/hello\] Woke up cleanly from SYS_SLEEP, exiting 0." "$LOG1"
grep -q $'^hello_rc=0\r$' "$LOG1"
grep -q "0 1 1 2 3 5 8 13 21 34 55 89 144 233 377 610" "$LOG1"
grep -q "\[el0-fault\] Killed user process: EC=0x24" "$LOG1"
grep -q $'^38\r$' "$LOG1"
grep -q "Total sum = 88" "$LOG1"
grep -q "custom = 42" "$LOG1"
grep -q "Hello from GoOS v2.0!" "$LOG1"
grep -q $'^var=wave1\r$' "$LOG1"
grep -q $'^beta\r$' "$LOG1"
grep -q $'^3\r$' "$LOG1"
grep -q $'^2\r$' "$LOG1"
grep -q $'^devnull_ok\r$' "$LOG1"
if grep -q "short_circuit_fail" "$LOG1"; then
  echo "[harness] ERROR: && short-circuit failed!" >&2
  exit 4
fi
grep -q $'^gamma\r$' "$LOG1"
grep -q "GoOS-Wave1-Curl-OK" "$LOG1"
grep -q "unsupported URL scheme" "$LOG1"

# Wave 2 & Wave 3 EL0 POSIX utilities, /bin/ush, /bin/netcat & pipes assertions
grep -q "FILE.*proctest" "$LOG1"
grep -q "FILE.*ucat" "$LOG1"
grep -q "FILE.*ush" "$LOG1"
grep -q "FILE.*netcat" "$LOG1"
grep -q $'^uwc_lines=3\r$' "$LOG1"
grep -q "=== GoOS EL0 System Information ===" "$LOG1"
grep -q -- "--- SMP CPU Info (/proc/cpuinfo) ---" "$LOG1"
grep -q $'^/etc\r$' "$LOG1"
grep -q "GoOS AArch64: Bare-Metal Operating System in Go" "$LOG1"
grep -q $'^ush_pipe=1\r$' "$LOG1"
grep -q "This file lives on a real VirtIO block disk formatted with GoFS v2." "$LOG1"
grep -q "Server: GoOS/2.0.0" "$LOG1"
grep -q '{"os":"GoOS","version":"2.0.0"' "$LOG1"
grep -q $'^netcat_rc=0\r$' "$LOG1"
grep -q "\[proctest\] ALL TESTS PASSED" "$LOG1"
grep -q $'^proctest_rc=0\r$' "$LOG1"
grep -q "httpget=GoOS-Wave1-Curl-OK" "$LOG1"

# Wave 2 GoScript v2 assertions (fact(6)=720, while/if acc=1+2+10+4+5=22, argc=2)
grep -q $'^GS2_concat_alpha_720_22_argc2\r$' "$LOG1"
if grep -q $'^SKIP_LINE\r$' "$LOG1"; then
  echo "[harness] ERROR: piped run | grep failed to filter SKIP_LINE!" >&2
  exit 8
fi

# Wave 2 nano & edit --tui smoke assertions
grep -q $'^nano_tui_saved\r$' "$LOG1"
grep -q $'^tui_smoke_ok\r$' "$LOG1"

grep -q "DEMO_OK" "$LOG1"

echo "[harness] === Session #2: Reboot & verify GoFS v2 persistence ==="
LOG2="$TMPDIR_TEST/session2.log"
run_session "$LOG2" "
cd /notes
cat hello.txt
cat pipe_moved.txt | wc -l
cat curled.txt
cat nano_ok.txt
cat gs_io.txt
run /scripts/custom.gs
poweroff
" 0
cat "$LOG2"

grep -q "GoFS mounted existing persistent volume" "$LOG2"
grep -q "Hello from GoOS v2.0!" "$LOG2"
grep -q $'^3\r$' "$LOG2"
grep -q "GoOS-Wave1-Curl-OK" "$LOG2"
grep -q $'^nano_tui_saved\r$' "$LOG2"
grep -q "GS2_concat_alpha_720_22_argc2" "$LOG2"
grep -q "custom = 42" "$LOG2"

echo "[harness] SUCCESS: All GoOS v2.0.0 Wave 3 full-stack assertions passed!"
