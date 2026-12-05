// Package shell implements GoOS's interactive command-line shell with line
// editing, ANSI colors, command history, working directory navigation, and
// built-in Unix-inspired system utilities.
package shell

import (
	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/net"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/script"
	"github.com/JackFurton/operating-system-in-go/pkg/smp"
	"github.com/JackFurton/operating-system-in-go/pkg/term"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
	"github.com/JackFurton/operating-system-in-go/pkg/uart"
	"github.com/JackFurton/operating-system-in-go/pkg/user"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
)

const (
	maxLineLen     = 256
	maxHistorySize = 16

	ansiReset  = "\x1b[0m"
	ansiBold   = "\x1b[1m"
	ansiCyan   = "\x1b[36m"
	ansiGreen  = "\x1b[32m"
	ansiYellow = "\x1b[33m"
	ansiBlue   = "\x1b[34m"
	ansiRed    = "\x1b[31m"
	ansiDim    = "\x1b[2m"
)

// Shell holds interactive session state.
type Shell struct {
	Version     string
	GUILauncher func()
	cwd         string
	history     [maxHistorySize]string
	histCount   int
	workerSeq   uint32
}

// New creates an interactive GoOS shell instance.
func New(version string) *Shell {
	return &Shell{
		Version: version,
		cwd:     "/",
	}
}

// Run starts the interactive Read-Eval-Print Loop.
func (s *Shell) Run() {
	if motd, err := vfs.ReadFile("/etc/motd"); err == nil {
		kfmt.Println("")
		kfmt.Print(ansiCyan)
		kfmt.Print(string(motd))
		kfmt.Print(ansiReset)
	}
	kfmt.Println("")

	for {
		s.printPrompt()
		line := s.readLine()
		if len(line) == 0 {
			continue
		}
		s.recordHistory(line)
		s.Execute(line)
	}
}

func (s *Shell) printPrompt() {
	kfmt.Printf("%s%sgoos%s:%s%s%s> ", ansiBold, ansiGreen, ansiReset, ansiCyan, s.cwd, ansiReset)
}

func (s *Shell) recordHistory(line string) {
	if s.histCount > 0 && s.history[(s.histCount-1)%maxHistorySize] == line {
		return
	}
	s.history[s.histCount%maxHistorySize] = line
	s.histCount++
}

func readKey() byte {
	for {
		if c, ok := uart.TryReadChar(); ok {
			return c
		}
		if c, ok := term.PopKey(); ok {
			return c
		}
		sched.Yield()
	}
}

func (s *Shell) readLine() string {
	var buf [maxLineLen]byte
	n := 0
	histCursor := s.histCount

	replaceLine := func(newText string) {
		// Erase current visual line.
		for n > 0 {
			kfmt.Print("\b \b")
			n--
		}
		for i := 0; i < len(newText) && n < maxLineLen-1; i++ {
			buf[n] = newText[i]
			kfmt.Printf("%c", newText[i])
			n++
		}
	}

	for {
		c := readKey()
		switch c {
		case '\r', '\n':
			kfmt.Println("")
			return string(buf[:n])

		case 0x08, 0x7F: // Backspace / DEL
			if n > 0 {
				n--
				kfmt.Print("\b \b")
			}

		case 0x03: // Ctrl-C
			kfmt.Println("^C")
			return ""

		case 0x0C: // Ctrl-L
			kfmt.Print("\x1b[2J\x1b[H")
			s.printPrompt()
			for i := 0; i < n; i++ {
				kfmt.Printf("%c", buf[i])
			}

		case 0x1B: // ANSI escape sequence (arrow keys)
			next1 := readKey()
			if next1 != '[' {
				continue
			}
			next2 := readKey()
			if next2 == 'A' { // Up arrow
				minIdx := 0
				if s.histCount > maxHistorySize {
					minIdx = s.histCount - maxHistorySize
				}
				if histCursor > minIdx {
					histCursor--
					replaceLine(s.history[histCursor%maxHistorySize])
				}
			} else if next2 == 'B' { // Down arrow
				if histCursor < s.histCount {
					histCursor++
					if histCursor == s.histCount {
						replaceLine("")
					} else {
						replaceLine(s.history[histCursor%maxHistorySize])
					}
				}
			}

		default:
			if c >= 0x20 && c < 0x7F && n < maxLineLen-1 {
				buf[n] = c
				n++
				kfmt.Printf("%c", c)
			}
		}
	}
}

// Execute parses and runs a single command line.
func (s *Shell) Execute(line string) {
	args := splitFields(line)
	if len(args) == 0 {
		return
	}
	cmd := args[0]

	switch cmd {
	case "help", "?":
		s.cmdHelp()
	case "uname":
		s.cmdUname()
	case "uptime":
		s.cmdUptime()
	case "meminfo", "free":
		s.cmdMeminfo()
	case "ps":
		s.cmdPS()
	case "ls":
		s.cmdLS(args[1:])
	case "cd":
		s.cmdCD(args[1:])
	case "pwd":
		kfmt.Println(s.cwd)
	case "cat":
		s.cmdCat(args[1:])
	case "write":
		s.cmdWrite(args[1:])
	case "mkdir":
		s.cmdMkdir(args[1:])
	case "rm":
		s.cmdRM(args[1:])
	case "stat":
		s.cmdStat(args[1:])
	case "hexdump":
		s.cmdHexdump(args[1:])
	case "echo":
		s.cmdEcho(args[1:])
	case "spawn":
		s.cmdSpawn(args[1:])
	case "demo":
		s.cmdDemo()
	case "exec":
		s.cmdExec(args[1:])
	case "ifconfig":
		s.cmdIfconfig()
	case "ping":
		s.cmdPing(args[1:])
	case "cores":
		s.cmdCores(args[1:])
	case "edit":
		s.cmdEdit(args[1:])
	case "run":
		s.cmdRun(args[1:])
	case "calc":
		s.cmdCalc(args[1:])
	case "clear":
		kfmt.Print("\x1b[2J\x1b[H")
	case "gui":
		if s.GUILauncher != nil {
			s.GUILauncher()
		} else {
			kfmt.Println("GUI subsystem not attached in this build.")
		}
	case "reboot":
		kfmt.Println("Rebooting GoOS via PSCI...")
		uart.Flush()
		psci.Reboot()
	case "poweroff", "shutdown", "exit", "halt":
		kfmt.Println("Powering off GoOS via PSCI. Goodbye!")
		uart.Flush()
		psci.Shutdown()
	default:
		kfmt.Printf("%sunknown command: %s%s (type 'help' for available commands)\n", ansiRed, cmd, ansiReset)
	}
}

func (s *Shell) resolvePath(arg string) string {
	if len(arg) == 0 {
		return s.cwd
	}
	if arg[0] == '/' {
		return vfs.CleanPath(arg)
	}
	if s.cwd == "/" {
		return vfs.CleanPath("/" + arg)
	}
	return vfs.CleanPath(s.cwd + "/" + arg)
}

func (s *Shell) cmdHelp() {
	kfmt.Printf("%sGoOS Interactive Shell Commands:%s\n", ansiBold, ansiReset)
	kfmt.Println("  System:")
	kfmt.Println("    help                  Show this command list")
	kfmt.Println("    uname                 Kernel version, CPU ID, and MMU status")
	kfmt.Println("    uptime                Monotonic uptime, timer ticks, and IRQ count")
	kfmt.Println("    meminfo               Physical memory (PMM) & kernel heap stats")
	kfmt.Println("    ps                    List scheduled kernel tasks")
	kfmt.Println("    spawn [name]          Spawn a background demo worker task")
	kfmt.Println("    demo                  Run live multitasking, IPC & MMU showcase")
	kfmt.Println("    exec <bin>            Load and run an ELF64 binary in EL0 userspace")
	kfmt.Println("    ifconfig              Show VirtIO-Net IP, MAC, and HTTP server stats")
	kfmt.Println("    ping [ip]             Send ICMP Echo requests (default 10.0.2.2)")
	kfmt.Println("    cores [bench]         Show SMP cores (or run 4-core parallel prime bench)")
	kfmt.Println("    gui                   Launch graphical framebuffer desktop")
	kfmt.Println("    clear                 Clear terminal screen")
	kfmt.Println("    reboot / poweroff     Reset or shut down VM via ARM PSCI")
	kfmt.Println("  Filesystem (GoFS + /proc):")
	kfmt.Println("    ls [path]             List directory entries")
	kfmt.Println("    cd [path] / pwd       Change or print working directory")
	kfmt.Println("    cat <file>            Print file contents (try: cat /proc/meminfo)")
	kfmt.Println("    write <file> <text>   Write text to a persistent file on disk")
	kfmt.Println("    mkdir <dir>           Create a directory")
	kfmt.Println("    rm <path>             Remove a file or empty directory")
	kfmt.Println("    stat <path>           Display file metadata")
	kfmt.Println("    hexdump <file>        Display hex + ASCII dump of a file")
	kfmt.Println("    edit <file>           Interactive line editor (:p, :d, :w, :wq, :q)")
	kfmt.Println("    run <script.gs>       Run a GoScript file (try: run /scripts/demo.gs)")
	kfmt.Println("    calc <expr>           Evaluate an arithmetic expression")
	kfmt.Println("    echo <text...>        Print arguments to console")
}

func (s *Shell) cmdUname() {
	kfmt.Printf("GoOS %s aarch64 EL%u MIDR=%p MMU=%t TinyGo-baremetal\n",
		s.Version, psci.CurrentEL(), psci.MIDR(), mm.MMUEnabled())
}

func (s *Shell) cmdUptime() {
	ms := timer.UptimeMs()
	sec := ms / 1000
	rem := ms % 1000
	kfmt.Printf("up %u.%03u s | ticks=%u (%u Hz) | irqs=%u | switches=%u\n",
		sec, rem, timer.Ticks(), timer.TickHz, trap.TotalIRQs(), sched.TotalSwitches())
}

func (s *Shell) cmdMeminfo() {
	pm := mm.Stats()
	hp := mm.GetHeapStats()
	kfmt.Printf("PMM  : total=%u KiB (%u pages) | used=%u KiB | free=%u KiB\n",
		pm.TotalPages*4, pm.TotalPages, pm.UsedPages*4, pm.FreePages*4)
	kfmt.Printf("Heap : total=%u KiB | used=%u B | free=%u B | blocks=%u (allocs=%u frees=%u)\n",
		hp.TotalBytes/1024, hp.UsedBytes, hp.FreeBytes, hp.BlockCount, hp.AllocCount, hp.FreeCount)
	kfmt.Printf("MMU  : enabled=%t | TTBR0_EL1=%p\n", mm.MMUEnabled(), mm.RootTableAddr())
}

func (s *Shell) cmdPS() {
	kfmt.Printf("%s%-4s %-14s %-9s %-8s %-10s %-8s%s\n",
		ansiBold, "TID", "NAME", "STATE", "TICKS", "SWITCHES", "STACK", ansiReset)
	for _, t := range sched.Tasks() {
		kfmt.Printf("%-4u %-14s %-9s %-8u %-10u %u KiB\n",
			t.ID, t.Name, t.State.String(), t.TicksRun, t.Switches, t.StackBytes/1024)
	}
}

func (s *Shell) cmdLS(args []string) {
	target := s.cwd
	if len(args) > 0 {
		target = s.resolvePath(args[0])
	}
	entries, err := vfs.List(target)
	if err != nil {
		kfmt.Printf("ls: %s: %s\n", target, err.Error())
		return
	}
	if len(entries) == 0 {
		kfmt.Println("(empty)")
		return
	}
	for _, e := range entries {
		if e.Type == vfs.TypeDir {
			kfmt.Printf("  %s%-6s%s  %8s  %s%s/%s\n", ansiBlue, "DIR", ansiReset, "-", ansiBold, e.Name, ansiReset)
		} else {
			kfmt.Printf("  %s%-6s%s  %6u B  %s\n", ansiDim, "FILE", ansiReset, e.Size, e.Name)
		}
	}
}

func (s *Shell) cmdCD(args []string) {
	target := "/"
	if len(args) > 0 {
		target = s.resolvePath(args[0])
	}
	st, err := vfs.Stat(target)
	if err != nil {
		kfmt.Printf("cd: %s: %s\n", target, err.Error())
		return
	}
	if st.Type != vfs.TypeDir {
		kfmt.Printf("cd: %s: not a directory\n", target)
		return
	}
	s.cwd = target
}

func (s *Shell) cmdCat(args []string) {
	if len(args) == 0 {
		kfmt.Println("usage: cat <file>")
		return
	}
	p := s.resolvePath(args[0])
	data, err := vfs.ReadFile(p)
	if err != nil {
		kfmt.Printf("cat: %s: %s\n", p, err.Error())
		return
	}
	kfmt.Print(string(data))
	if len(data) > 0 && data[len(data)-1] != '\n' {
		kfmt.Println("")
	}
}

func (s *Shell) cmdWrite(args []string) {
	if len(args) < 2 {
		kfmt.Println("usage: write <file> <text...>")
		return
	}
	p := s.resolvePath(args[0])
	content := ""
	for i := 1; i < len(args); i++ {
		if i > 1 {
			content += " "
		}
		content += args[i]
	}
	content += "\n"
	if err := vfs.WriteFile(p, []byte(content)); err != nil {
		kfmt.Printf("write: %s: %s\n", p, err.Error())
		return
	}
	kfmt.Printf("wrote %d bytes to %s\n", len(content), p)
}

func (s *Shell) cmdMkdir(args []string) {
	if len(args) == 0 {
		kfmt.Println("usage: mkdir <dir>")
		return
	}
	p := s.resolvePath(args[0])
	if err := vfs.Mkdir(p); err != nil {
		kfmt.Printf("mkdir: %s: %s\n", p, err.Error())
		return
	}
	kfmt.Printf("created directory %s\n", p)
}

func (s *Shell) cmdRM(args []string) {
	if len(args) == 0 {
		kfmt.Println("usage: rm <path>")
		return
	}
	p := s.resolvePath(args[0])
	if err := vfs.Remove(p); err != nil {
		kfmt.Printf("rm: %s: %s\n", p, err.Error())
		return
	}
	kfmt.Printf("removed %s\n", p)
}

func (s *Shell) cmdStat(args []string) {
	if len(args) == 0 {
		kfmt.Println("usage: stat <path>")
		return
	}
	p := s.resolvePath(args[0])
	st, err := vfs.Stat(p)
	if err != nil {
		kfmt.Printf("stat: %s: %s\n", p, err.Error())
		return
	}
	kind := "file"
	if st.Type == vfs.TypeDir {
		kind = "directory"
	}
	kfmt.Printf("path=%s type=%s size=%u bytes\n", p, kind, st.Size)
}

func (s *Shell) cmdHexdump(args []string) {
	if len(args) == 0 {
		kfmt.Println("usage: hexdump <file>")
		return
	}
	p := s.resolvePath(args[0])
	data, err := vfs.ReadFile(p)
	if err != nil {
		kfmt.Printf("hexdump: %s: %s\n", p, err.Error())
		return
	}
	for off := 0; off < len(data); off += 16 {
		kfmt.Printf("%04x: ", off)
		for i := 0; i < 16; i++ {
			if off+i < len(data) {
				kfmt.Printf("%02x ", data[off+i])
			} else {
				kfmt.Print("   ")
			}
		}
		kfmt.Print(" |")
		for i := 0; i < 16 && off+i < len(data); i++ {
			c := data[off+i]
			if c >= 0x20 && c < 0x7F {
				kfmt.Printf("%c", c)
			} else {
				kfmt.Print(".")
			}
		}
		kfmt.Println("|")
	}
}

func (s *Shell) cmdEcho(args []string) {
	for i, a := range args {
		if i > 0 {
			kfmt.Print(" ")
		}
		kfmt.Print(a)
	}
	kfmt.Println("")
}

func (s *Shell) cmdSpawn(args []string) {
	s.workerSeq++
	name := "worker"
	if len(args) > 0 {
		name = args[0]
	}
	tid := sched.Spawn(name, func() {
		for i := 0; i < 20; i++ {
			sched.SleepMs(250)
		}
	})
	if tid == 0 {
		kfmt.Println("spawn: task table full")
		return
	}
	kfmt.Printf("spawned background task '%s' (TID=%u, runs for 5s)\n", name, tid)
}

func (s *Shell) cmdDemo() {
	kfmt.Printf("%s[demo] Running live GoOS multitasking + generic IPC demo...%s\n", ansiYellow, ansiReset)
	ch := ksync.NewChannel[int](4)
	done := ksync.NewChannel[int](1)

	pID := sched.Spawn("demo-prod", func() {
		for i := 1; i <= 10; i++ {
			ch.Send(i * i)
			sched.SleepMs(5)
		}
	})
	cID := sched.Spawn("demo-cons", func() {
		total := 0
		for i := 0; i < 10; i++ {
			total += ch.Recv()
		}
		done.Send(total)
	})
	res := done.Recv()
	kfmt.Printf("[demo] Producer TID=%u -> Consumer TID=%u | sum of squares 1..10 = %d (expected 385)\n",
		pID, cID, res)
	if res == 385 {
		kfmt.Printf("%s[demo] DEMO_OK%s\n", ansiGreen, ansiReset)
	}
}

func (s *Shell) cmdExec(args []string) {
	if len(args) == 0 {
		kfmt.Println("usage: exec </bin/hello | /bin/fib | /bin/fault>")
		return
	}
	target := args[0]
	if target[0] != '/' {
		if _, err := vfs.Stat(s.resolvePath(target)); err == nil {
			target = s.resolvePath(target)
		} else {
			target = "/bin/" + target
		}
	}
	elfData, err := vfs.ReadFile(target)
	if err != nil {
		kfmt.Printf("exec: %s: %s\n", target, err.Error())
		return
	}
	code, err := user.ExecELF(elfData)
	if err != nil {
		kfmt.Printf("exec: %s: %s\n", target, err.Error())
		return
	}
	kfmt.Printf("[exec] %s exited with status %d\n", target, code)
}

func (s *Shell) cmdIfconfig() {
	ns := net.Default()
	if ns == nil {
		kfmt.Println("ifconfig: no VirtIO network device attached")
		return
	}
	mac := ns.Dev.MAC()
	rx, tx := ns.Dev.Stats()
	kfmt.Printf("eth0: flags=UP,RUNNING mtu=1500\n")
	kfmt.Printf("      inet  %u.%u.%u.%u  netmask 255.255.255.0  gw %u.%u.%u.%u\n",
		net.LocalIP[0], net.LocalIP[1], net.LocalIP[2], net.LocalIP[3],
		net.GatewayIP[0], net.GatewayIP[1], net.GatewayIP[2], net.GatewayIP[3])
	kfmt.Printf("      ether %02x:%02x:%02x:%02x:%02x:%02x  slot=%d\n",
		mac[0], mac[1], mac[2], mac[3], mac[4], mac[5], ns.Dev.Slot())
	kfmt.Printf("      rx_pkts=%u  tx_pkts=%u  http_reqs=%u (listening on :80)\n",
		rx, tx, ns.HTTPRequests())
}

func (s *Shell) cmdPing(args []string) {
	ns := net.Default()
	if ns == nil {
		kfmt.Println("ping: no VirtIO network device attached")
		return
	}
	target := net.GatewayIP
	if len(args) > 0 {
		if ip, ok := parseIPv4(args[0]); ok {
			target = ip
		} else {
			kfmt.Printf("ping: invalid IPv4 address: %s\n", args[0])
			return
		}
	}
	kfmt.Printf("PING %u.%u.%u.%u: 64 data bytes\n", target[0], target[1], target[2], target[3])
	sent, recv := 0, 0
	for seq := uint16(1); seq <= 3; seq++ {
		sent++
		rtt, ok := ns.Ping(target, seq)
		if ok {
			recv++
			kfmt.Printf("64 bytes from %u.%u.%u.%u: icmp_seq=%u time=%u ms\n",
				target[0], target[1], target[2], target[3], seq, rtt)
		} else {
			kfmt.Printf("Request timeout for icmp_seq=%u\n", seq)
		}
		if seq < 3 {
			sched.SleepMs(100)
		}
	}
	kfmt.Printf("--- %u.%u.%u.%u ping statistics: %d transmitted, %d received ---\n",
		target[0], target[1], target[2], target[3], sent, recv)
}

func parseIPv4(s string) ([4]byte, bool) {
	var out [4]byte
	part := 0
	val := 0
	digits := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == '.' {
			if digits == 0 || val > 255 || part >= 4 {
				return out, false
			}
			out[part] = byte(val)
			part++
			val = 0
			digits = 0
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			return out, false
		}
		val = val*10 + int(s[i]-'0')
		digits++
	}
	return out, part == 4
}

func (s *Shell) cmdCores(args []string) {
	if len(args) > 0 && args[0] == "bench" {
		total, ms, n := smp.RunPrimeBench(100000)
		kfmt.Printf("[smp] Parallel primes < 100000 across %d cores: count=%u in %u ms\n", n, total, ms)
	}
	snap := smp.Snapshot()
	kfmt.Printf("%s%-4s %-8s %-4s %-18s %-6s %-10s%s\n",
		ansiBold, "CPU", "STATE", "MMU", "MIDR_EL1", "JOBS", "PRIMES", ansiReset)
	for i := 0; i < smp.MaxCores; i++ {
		st := "OFFLINE"
		if snap[i].Online != 0 {
			st = "ONLINE"
		}
		mmu := "off"
		if snap[i].MMUOn != 0 {
			mmu = "on"
		}
		kfmt.Printf("%-4d %-8s %-4s %p %-6u %u\n",
			i, st, mmu, snap[i].MIDR, snap[i].JobsDone, snap[i].LastPrimes)
	}
}

func (s *Shell) cmdRun(args []string) {
	if len(args) == 0 {
		kfmt.Println("usage: run <script.gs> (try: run /scripts/demo.gs)")
		return
	}
	p := s.resolvePath(args[0])
	data, err := vfs.ReadFile(p)
	if err != nil {
		kfmt.Printf("run: %s: %s\n", p, err.Error())
		return
	}
	eng := script.New()
	if err := eng.Run(string(data)); err != nil {
		kfmt.Printf("%srun: %s: %s%s\n", ansiRed, p, err.Error(), ansiReset)
	}
}

func (s *Shell) cmdCalc(args []string) {
	if len(args) == 0 {
		kfmt.Println("usage: calc <expression> (example: calc (10 + 5) * 3 - 7)")
		return
	}
	expr := ""
	for i, a := range args {
		if i > 0 {
			expr += " "
		}
		expr += a
	}
	eng := script.New()
	val, err := eng.Eval(expr)
	if err != nil {
		kfmt.Printf("%scalc: %s%s\n", ansiRed, err.Error(), ansiReset)
		return
	}
	kfmt.Printf("%d\n", val)
}

func splitFields(s string) []string {
	var out []string
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			break
		}
		start := i
		for i < len(s) && s[i] != ' ' && s[i] != '\t' {
			i++
		}
		out = append(out, s[start:i])
	}
	return out
}
