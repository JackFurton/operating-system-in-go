package shell

import (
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

var builtinNames = []string{
	"help", "uname", "uptime", "meminfo", "free", "ps", "ls", "cd", "pwd",
	"cat", "write", "touch", "mkdir", "rm", "mv", "cp", "stat", "hexdump",
	"grep", "wc", "head", "tail", "find", "echo", "env", "export", "unset",
	"sync", "spawn", "demo", "exec", "ifconfig", "ping", "nslookup", "curl",
	"cores", "nano", "edit", "run", "calc", "history", "sleep", "clear", "gui",
	"reboot", "poweroff", "shutdown", "exit", "halt",
}

func (s *Shell) dispatch(args []string, io *cmdIO) int {
	if len(args) == 0 {
		return 0
	}
	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "help", "?":
		return s.cmdHelp(io)
	case "uname":
		return s.cmdUname(io)
	case "uptime":
		return s.cmdUptime(io)
	case "meminfo", "free":
		return s.cmdMeminfo(io)
	case "ps":
		return s.cmdPS(io)
	case "ls":
		return s.cmdLS(rest, io)
	case "cd":
		return s.cmdCD(rest, io)
	case "pwd":
		io.println(s.cwd)
		return 0
	case "cat":
		return s.cmdCat(rest, io)
	case "write":
		return s.cmdWrite(rest, io)
	case "touch":
		return s.cmdTouch(rest, io)
	case "mkdir":
		return s.cmdMkdir(rest, io)
	case "rm":
		return s.cmdRM(rest, io)
	case "mv":
		return s.cmdMV(rest, io)
	case "cp":
		return s.cmdCP(rest, io)
	case "stat":
		return s.cmdStat(rest, io)
	case "hexdump":
		return s.cmdHexdump(rest, io)
	case "grep":
		return s.cmdGrep(rest, io)
	case "wc":
		return s.cmdWC(rest, io)
	case "head":
		return s.cmdHead(rest, io)
	case "tail":
		return s.cmdTail(rest, io)
	case "find":
		return s.cmdFind(rest, io)
	case "echo":
		return s.cmdEcho(rest, io)
	case "env":
		return s.cmdEnv(io)
	case "export":
		return s.cmdExport(rest, io)
	case "unset":
		return s.cmdUnset(rest)
	case "sync":
		if err := vfs.Sync(); err != nil {
			io.errPrintf("sync: %s\n", err.Error())
			return 1
		}
		return 0
	case "spawn":
		return s.cmdSpawn(rest, io)
	case "demo":
		return s.cmdDemo(io)
	case "exec":
		return s.cmdExec(rest, io)
	case "ifconfig":
		return s.cmdIfconfig(io)
	case "ping":
		return s.cmdPing(rest, io)
	case "nslookup":
		return s.cmdNslookup(rest, io)
	case "curl":
		return s.cmdCurl(rest, io)
	case "cores":
		return s.cmdCores(rest, io)
	case "nano":
		return s.cmdNano(rest, io)
	case "edit":
		return s.cmdEdit(rest, io)
	case "run":
		return s.cmdRun(rest, io)
	case "calc":
		return s.cmdCalc(rest, io)
	case "history":
		return s.cmdHistory(rest, io)
	case "sleep":
		return s.cmdSleep(rest, io)
	case "clear":
		if io.isTTY() {
			term.ResetScroll()
		}
		io.print("\x1b[2J\x1b[H")
		return 0
	case "gui":
		if s.GUILauncher != nil {
			s.GUILauncher()
			return 0
		}
		io.println("GUI subsystem not attached in this build.")
		return 1
	case "reboot":
		io.println("Rebooting GoOS via PSCI...")
		_ = vfs.Sync()
		uart.Flush()
		psci.Reboot()
		return 0
	case "poweroff", "shutdown", "exit", "halt":
		io.println("Powering off GoOS via PSCI. Goodbye!")
		_ = vfs.Sync()
		uart.Flush()
		psci.Shutdown()
		return 0
	default:
		// Search $PATH (or explicit path) for an executable ELF or .gs script.
		if target, ok := s.resolveExecutable(cmd); ok {
			return s.runExecutable(target, args, io)
		}
		if io.isTTY() {
			io.errPrintf("%sunknown command: %s%s (type 'help' for available commands)\n", ansiRed, cmd, ansiReset)
		} else {
			io.errPrintf("unknown command: %s\n", cmd)
		}
		return 127
	}
}

func (s *Shell) resolveExecutable(cmd string) (string, bool) {
	if containsByte(cmd, '/') {
		p := s.resolvePath(cmd)
		if st, err := vfs.Stat(p); err == nil && st.Type == vfs.TypeFile {
			return p, true
		}
		return "", false
	}
	for _, dir := range splitColon(s.getEnv("PATH")) {
		if dir == "" {
			continue
		}
		cand := vfs.CleanPath(dir + "/" + cmd)
		if st, err := vfs.Stat(cand); err == nil && st.Type == vfs.TypeFile {
			return cand, true
		}
	}
	return "", false
}

func (s *Shell) runExecutable(target string, args []string, io *cmdIO) int {
	data, err := vfs.ReadFile(target)
	if err != nil {
		io.errPrintf("%s: %s\n", target, err.Error())
		return 1
	}
	// Check ELF magic: 0x7F 'E' 'L' 'F'
	if len(data) >= 4 && data[0] == 0x7F && data[1] == 'E' && data[2] == 'L' && data[3] == 'F' {
		code, err := user.ExecELFIO(target, data, args, io.in, io.out, io.errOut)
		if err != nil {
			io.errPrintf("exec: %s: %s\n", target, err.Error())
			return 1
		}
		return int(code)
	}
	// Fallback: run .gs script if it ends with .gs
	if len(target) > 3 && target[len(target)-3:] == ".gs" {
		return s.execScript(target, data, args, io)
	}
	io.errPrintf("%s: not a valid ELF64 binary\n", target)
	return 126
}

func (s *Shell) cmdHelp(io *cmdIO) int {
	if io.isTTY() {
		io.printf("%sGoOS Interactive Shell Commands:%s\n", ansiBold, ansiReset)
	} else {
		io.println("GoOS Interactive Shell Commands:")
	}
	io.println("  Shell features: pipes (|), redirect (>, >>, <), chains (;, &&), quotes, $VAR, $PATH, Tab, Ctrl-C")
	io.println("  System:")
	io.println("    help                  Show this command list")
	io.println("    uname / uptime        Kernel info, uptime, timer ticks & IRQs")
	io.println("    meminfo / ps          Memory (PMM/heap/MMU) & scheduled tasks")
	io.println("    env / export / unset  Inspect or modify environment variables")
	io.println("    history [-c]          Show or clear command history")
	io.println("    sleep <ms>            Sleep for N milliseconds (Ctrl-C interruptible)")
	io.println("    spawn [name] / demo   Spawn worker task or run IPC showcase")
	io.println("    exec <bin> [args...]  Run an ELF64 binary in EL0 (or invoke via $PATH)")
	io.println("    ifconfig / ping [ip]  Network interface stats & ICMP Echo (-c N)")
	io.println("    nslookup <host>       Resolve hostname to IPv4 via DNS (10.0.2.3)")
	io.println("    curl [-i] <url>       Fetch HTTP URL to stdout (pipe/redirect friendly)")
	io.println("    cores [bench]         Show SMP cores (or run 4-core prime bench)")
	io.println("    sync / gui / clear    Flush disk cache, launch GUI, or clear screen")
	io.println("    reboot / poweroff     Sync & reset or shut down VM via ARM PSCI")
	io.println("  Filesystem & Text:")
	io.println("    ls [path]             List directory entries (/ , /proc , /dev)")
	io.println("    cd [path] / pwd       Change or print working directory")
	io.println("    cat [file...]         Print file(s) or stdin")
	io.println("    write <file> <text>   Write text to a file")
	io.println("    touch <file>          Create an empty file if missing")
	io.println("    mkdir <dir> / rm <p>  Create directory or remove file/empty dir")
	io.println("    mv <src> <dst>        Rename or move file/directory")
	io.println("    cp <src> <dst>        Copy file (streaming 4 KiB chunks)")
	io.println("    stat <path>           Display file metadata & mtime")
	io.println("    hexdump [file]        Display hex + ASCII dump of file or stdin")
	io.println("    grep [-ivnc] pat [f]  Filter matching lines")
	io.println("    wc [-lwc] [file...]   Count lines, words, and bytes")
	io.println("    head/tail [-n N] [f]  Show first or last N lines")
	io.println("    find [dir] [-name p]  Recursively list matching paths")
	io.println("    nano <file>           Full-screen ANSI TUI editor (^S save, ^X exit, ^F find)")
	io.println("    edit [--tui] <file>   Line editor (:p,:d,:i,:r,:w,:wq,:q) or --tui for nano")
	io.println("    run <file.gs> [args]  Run a GoScript v2 file (pipe & redirect friendly)")
	io.println("    calc <expr> / echo    Evaluate GoScript expression or print arguments")
	return 0
}

func (s *Shell) cmdUname(io *cmdIO) int {
	io.printf("GoOS %s aarch64 EL%u MIDR=%p MMU=%t TinyGo-baremetal\n",
		s.Version, psci.CurrentEL(), psci.MIDR(), mm.MMUEnabled())
	return 0
}

func (s *Shell) cmdUptime(io *cmdIO) int {
	ms := timer.UptimeMs()
	sec := ms / 1000
	rem := ms % 1000
	io.printf("up %u.%03u s | ticks=%u (%u Hz) | irqs=%u | switches=%u\n",
		sec, rem, timer.Ticks(), timer.TickHz, trap.TotalIRQs(), sched.TotalSwitches())
	return 0
}

func (s *Shell) cmdMeminfo(io *cmdIO) int {
	pm := mm.Stats()
	hp := mm.GetHeapStats()
	goUsed, goCap, goChunks := mm.GoHeapStats()
	io.printf("PMM   : total=%u KiB (%u pages) | used=%u KiB | free=%u KiB\n",
		pm.TotalPages*4, pm.TotalPages, pm.UsedPages*4, pm.FreePages*4)
	io.printf("Heap  : total=%u KiB | used=%u B | free=%u B | blocks=%u (allocs=%u frees=%u)\n",
		hp.TotalBytes/1024, hp.UsedBytes, hp.FreeBytes, hp.BlockCount, hp.AllocCount, hp.FreeCount)
	io.printf("GoHeap: go_heap_used=%u B (%u KiB) | go_heap_cap=%u B (%u KiB) | go_heap_chunks=%u\n",
		goUsed, goUsed/1024, goCap, goCap/1024, goChunks)
	io.printf("MMU   : enabled=%t | TTBR0_EL1=%p\n", mm.MMUEnabled(), mm.RootTableAddr())
	return 0
}

func (s *Shell) cmdPS(io *cmdIO) int {
	if io.isTTY() {
		io.printf("%s%-4s %-14s %-9s %-8s %-10s %-8s%s\n",
			ansiBold, "TID", "NAME", "STATE", "TICKS", "SWITCHES", "STACK", ansiReset)
	} else {
		io.printf("%-4s %-14s %-9s %-8s %-10s %-8s\n",
			"TID", "NAME", "STATE", "TICKS", "SWITCHES", "STACK")
	}
	for _, t := range sched.Tasks() {
		io.printf("%-4u %-14s %-9s %-8u %-10u %u KiB\n",
			t.ID, t.Name, t.State.String(), t.TicksRun, t.Switches, t.StackBytes/1024)
	}
	return 0
}

func (s *Shell) cmdLS(args []string, io *cmdIO) int {
	target := s.cwd
	for _, a := range args {
		if len(a) > 0 && a[0] != '-' {
			target = s.resolvePath(a)
		}
	}
	entries, err := vfs.List(target)
	if err != nil {
		io.errPrintf("ls: %s: %s\n", target, err.Error())
		return 1
	}
	if len(entries) == 0 {
		io.println("(empty)")
		return 0
	}
	for _, e := range entries {
		switch e.Type {
		case vfs.TypeDir:
			if io.isTTY() {
				io.printf("  %s%-6s%s  %8s  %s%s/%s\n", ansiBlue, "DIR", ansiReset, "-", ansiBold, e.Name, ansiReset)
			} else {
				io.printf("  %-6s  %8s  %s/\n", "DIR", "-", e.Name)
			}
		case vfs.TypeChar:
			if io.isTTY() {
				io.printf("  %s%-6s%s  %8s  %s\n", ansiYellow, "CHAR", ansiReset, "-", e.Name)
			} else {
				io.printf("  %-6s  %8s  %s\n", "CHAR", "-", e.Name)
			}
		default:
			if io.isTTY() {
				io.printf("  %s%-6s%s  %6u B  %s\n", ansiDim, "FILE", ansiReset, e.Size, e.Name)
			} else {
				io.printf("  %-6s  %6u B  %s\n", "FILE", e.Size, e.Name)
			}
		}
	}
	return 0
}

func (s *Shell) cmdCD(args []string, io *cmdIO) int {
	target := s.getEnv("HOME")
	if target == "" {
		target = "/"
	}
	if len(args) > 0 {
		target = s.resolvePath(args[0])
	}
	st, err := vfs.Stat(target)
	if err != nil {
		io.errPrintf("cd: %s: %s\n", target, err.Error())
		return 1
	}
	if st.Type != vfs.TypeDir {
		io.errPrintf("cd: %s: not a directory\n", target)
		return 1
	}
	s.cwd = target
	s.setEnv("PWD", target)
	return 0
}

func (s *Shell) cmdCat(args []string, io *cmdIO) int {
	var buf [1024]byte
	copyFile := func(f vfs.File) (byte, int, bool) {
		var last byte
		total := 0
		for {
			if io.broken {
				break
			}
			if s.checkCtrlC() {
				io.errPrintln("^C")
				return last, total, true
			}
			n, err := f.Read(buf[:])
			if n > 0 {
				io.writeBytes(buf[:n])
				last = buf[n-1]
				total += n
				if io.broken {
					break
				}
			}
			if err != nil {
				if err != vfs.EOF {
					io.errPrintf("cat: %s\n", err.Error())
				}
				break
			}
		}
		return last, total, false
	}

	if len(args) == 0 {
		if io.in == nil {
			io.errPrintln("usage: cat <file...>")
			return 1
		}
		_, _, interrupted := copyFile(io.in)
		if interrupted {
			return 130
		}
		return 0
	}

	status := 0
	for _, a := range args {
		if s.checkCtrlC() {
			io.errPrintln("^C")
			return 130
		}
		p := s.resolvePath(a)
		f, err := vfs.Open(p, vfs.O_RDONLY)
		if err != nil {
			io.errPrintf("cat: %s: %s\n", p, err.Error())
			status = 1
			continue
		}
		last, total, interrupted := copyFile(f)
		_ = f.Close()
		if interrupted {
			return 130
		}
		if io.isTTY() && total > 0 && last != '\n' {
			io.println("")
		}
	}
	return status
}

func (s *Shell) cmdWrite(args []string, io *cmdIO) int {
	if len(args) < 2 {
		io.errPrintln("usage: write <file> <text...>")
		return 1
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
		io.errPrintf("write: %s: %s\n", p, err.Error())
		return 1
	}
	io.printf("wrote %d bytes to %s\n", len(content), p)
	return 0
}

func (s *Shell) cmdTouch(args []string, io *cmdIO) int {
	if len(args) == 0 {
		io.errPrintln("usage: touch <file...>")
		return 1
	}
	status := 0
	for _, a := range args {
		if s.checkCtrlC() {
			io.errPrintln("^C")
			return 130
		}
		p := s.resolvePath(a)
		f, err := vfs.Open(p, vfs.O_WRONLY|vfs.O_CREATE)
		if err != nil {
			io.errPrintf("touch: %s: %s\n", p, err.Error())
			status = 1
			continue
		}
		_ = f.Close()
	}
	return status
}

func (s *Shell) cmdMkdir(args []string, io *cmdIO) int {
	if len(args) == 0 {
		io.errPrintln("usage: mkdir <dir...>")
		return 1
	}
	status := 0
	for _, a := range args {
		if s.checkCtrlC() {
			io.errPrintln("^C")
			return 130
		}
		p := s.resolvePath(a)
		if err := vfs.Mkdir(p); err != nil {
			io.errPrintf("mkdir: %s: %s\n", p, err.Error())
			status = 1
			continue
		}
		io.printf("created directory %s\n", p)
	}
	return status
}

func (s *Shell) cmdRM(args []string, io *cmdIO) int {
	if len(args) == 0 {
		io.errPrintln("usage: rm <path...>")
		return 1
	}
	status := 0
	for _, a := range args {
		if s.checkCtrlC() {
			io.errPrintln("^C")
			return 130
		}
		p := s.resolvePath(a)
		if err := vfs.Remove(p); err != nil {
			io.errPrintf("rm: %s: %s\n", p, err.Error())
			status = 1
			continue
		}
		io.printf("removed %s\n", p)
	}
	return status
}

func (s *Shell) cmdMV(args []string, io *cmdIO) int {
	if len(args) != 2 {
		io.errPrintln("usage: mv <src> <dst>")
		return 1
	}
	src := s.resolvePath(args[0])
	dst := s.resolvePath(args[1])
	// If dst is an existing directory, move src inside it.
	if st, err := vfs.Stat(dst); err == nil && st.Type == vfs.TypeDir {
		_, base := splitDirBase(src)
		if base != "" {
			dst = vfs.CleanPath(dst + "/" + base)
		}
	}
	if err := vfs.Rename(src, dst); err != nil {
		io.errPrintf("mv: %s -> %s: %s\n", src, dst, err.Error())
		return 1
	}
	return 0
}

func (s *Shell) cmdCP(args []string, io *cmdIO) int {
	if len(args) != 2 {
		io.errPrintln("usage: cp <src> <dst>")
		return 1
	}
	src := s.resolvePath(args[0])
	dst := s.resolvePath(args[1])
	if st, err := vfs.Stat(dst); err == nil && st.Type == vfs.TypeDir {
		_, base := splitDirBase(src)
		if base != "" {
			dst = vfs.CleanPath(dst + "/" + base)
		}
	}
	if src == dst {
		io.errPrintf("cp: '%s' and '%s' are the same file\n", src, dst)
		return 1
	}
	inF, err := vfs.Open(src, vfs.O_RDONLY)
	if err != nil {
		io.errPrintf("cp: %s: %s\n", src, err.Error())
		return 1
	}
	outF, err := vfs.Open(dst, vfs.O_WRONLY|vfs.O_CREATE|vfs.O_TRUNC)
	if err != nil {
		_ = inF.Close()
		io.errPrintf("cp: %s: %s\n", dst, err.Error())
		return 1
	}

	var buf [4096]byte
	for {
		n, rerr := inF.Read(buf[:])
		if n > 0 {
			off := 0
			for off < n {
				w, werr := outF.Write(buf[off:n])
				off += w
				if werr != nil {
					_ = outF.Close()
					_ = inF.Close()
					io.errPrintf("cp: %s: %s\n", dst, werr.Error())
					return 1
				}
			}
		}
		if rerr != nil {
			if rerr != vfs.EOF {
				_ = outF.Close()
				_ = inF.Close()
				io.errPrintf("cp: %s: %s\n", src, rerr.Error())
				return 1
			}
			break
		}
	}
	_ = inF.Close()
	if err := outF.Close(); err != nil {
		io.errPrintf("cp: %s: %s\n", dst, err.Error())
		return 1
	}
	return 0
}

func (s *Shell) cmdStat(args []string, io *cmdIO) int {
	if len(args) == 0 {
		io.errPrintln("usage: stat <path>")
		return 1
	}
	p := s.resolvePath(args[0])
	st, err := vfs.Stat(p)
	if err != nil {
		io.errPrintf("stat: %s: %s\n", p, err.Error())
		return 1
	}
	kind := "file"
	if st.Type == vfs.TypeDir {
		kind = "directory"
	} else if st.Type == vfs.TypeChar {
		kind = "char-device"
	}
	io.printf("path=%s type=%s size=%u bytes mtime=%u ms\n", p, kind, st.Size, st.ModTime)
	return 0
}

func (s *Shell) cmdHexdump(args []string, io *cmdIO) int {
	var f vfs.File
	var owned bool
	if len(args) == 0 {
		if io.in == nil {
			io.errPrintln("usage: hexdump <file>")
			return 1
		}
		f = io.in
	} else {
		p := s.resolvePath(args[0])
		var err error
		f, err = vfs.Open(p, vfs.O_RDONLY)
		if err != nil {
			io.errPrintf("hexdump: %s: %s\n", p, err.Error())
			return 1
		}
		owned = true
	}
	if owned {
		defer f.Close()
	}

	var row [16]byte
	rowN := 0
	off := 0
	var chunk [512]byte

	flushRow := func() {
		if rowN == 0 {
			return
		}
		io.printf("%04x: ", off)
		for i := 0; i < 16; i++ {
			if i < rowN {
				io.printf("%02x ", row[i])
			} else {
				io.print("   ")
			}
		}
		io.print(" |")
		for i := 0; i < rowN; i++ {
			c := row[i]
			if c >= 0x20 && c < 0x7F {
				io.printf("%c", c)
			} else {
				io.print(".")
			}
		}
		io.println("|")
		off += rowN
		rowN = 0
	}

	for {
		if io.broken {
			break
		}
		if s.checkCtrlC() {
			io.errPrintln("^C")
			return 130
		}
		n, err := f.Read(chunk[:])
		for i := 0; i < n; i++ {
			row[rowN] = chunk[i]
			rowN++
			if rowN == 16 {
				flushRow()
				if io.broken {
					break
				}
			}
		}
		if err != nil {
			break
		}
	}
	flushRow()
	return 0
}

func (s *Shell) cmdGrep(args []string, io *cmdIO) int {
	ignoreCase := false
	invert := false
	showNum := false
	countOnly := false

	i := 0
	for i < len(args) && len(args[i]) > 1 && args[i][0] == '-' {
		for j := 1; j < len(args[i]); j++ {
			switch args[i][j] {
			case 'i':
				ignoreCase = true
			case 'v':
				invert = true
			case 'n':
				showNum = true
			case 'c':
				countOnly = true
			default:
				io.errPrintf("grep: unknown flag -%c\n", args[i][j])
				return 1
			}
		}
		i++
	}
	if i >= len(args) {
		io.errPrintln("usage: grep [-i] [-v] [-n] [-c] <pattern> [file...]")
		return 1
	}
	pat := args[i]
	files := args[i+1:]

	matchedAny := false
	interrupted := false
	grepFile := func(f vfs.File, label string) {
		lineNum := 0
		matchCount := 0
		_ = streamLines(f, func(ln []byte) bool {
			if s.checkCtrlC() {
				interrupted = true
				return false
			}
			lineNum++
			ok := containsSubstrBytes(ln, pat, ignoreCase)
			if invert {
				ok = !ok
			}
			if ok {
				matchedAny = true
				matchCount++
				if !countOnly {
					if label != "" {
						io.printf("%s:", label)
					}
					if showNum {
						io.printf("%d:", lineNum)
					}
					io.writeBytes(ln)
					io.writeBytes([]byte{'\n'})
				}
			}
			if s.checkCtrlC() {
				interrupted = true
				return false
			}
			return !io.broken
		})
		if countOnly && !interrupted {
			if label != "" {
				io.printf("%s:%d\n", label, matchCount)
			} else {
				io.printf("%d\n", matchCount)
			}
		}
	}

	if len(files) == 0 {
		if io.in == nil {
			io.errPrintln("grep: no input file or pipe")
			return 1
		}
		grepFile(io.in, "")
	} else {
		multi := len(files) > 1
		for _, fn := range files {
			if interrupted || s.checkCtrlC() {
				interrupted = true
				break
			}
			p := s.resolvePath(fn)
			f, err := vfs.Open(p, vfs.O_RDONLY)
			if err != nil {
				io.errPrintf("grep: %s: %s\n", p, err.Error())
				continue
			}
			lbl := ""
			if multi {
				lbl = fn
			}
			grepFile(f, lbl)
			_ = f.Close()
		}
	}
	if interrupted {
		io.errPrintln("^C")
		return 130
	}
	if matchedAny {
		return 0
	}
	return 1
}

func (s *Shell) cmdWC(args []string, io *cmdIO) int {
	wantL, wantW, wantC := false, false, false
	var files []string
	for _, a := range args {
		if len(a) > 1 && a[0] == '-' {
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'l':
					wantL = true
				case 'w':
					wantW = true
				case 'c':
					wantC = true
				default:
					io.errPrintf("wc: unknown flag -%c\n", a[j])
					return 1
				}
			}
		} else {
			files = append(files, a)
		}
	}
	if !wantL && !wantW && !wantC {
		wantL, wantW, wantC = true, true, true
	}

	countFile := func(f vfs.File) (lines, words, bytes uint64, interrupted bool) {
		var buf [1024]byte
		inWord := false
		for {
			if s.checkCtrlC() {
				return lines, words, bytes, true
			}
			n, err := f.Read(buf[:])
			for i := 0; i < n; i++ {
				b := buf[i]
				bytes++
				if b == '\n' {
					lines++
				}
				if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
					inWord = false
				} else if !inWord {
					inWord = true
					words++
				}
			}
			if err != nil {
				break
			}
		}
		return lines, words, bytes, false
	}

	printCounts := func(l, w, c uint64, name string) {
		first := true
		emit := func(v uint64) {
			if !first {
				io.print(" ")
			}
			io.printf("%u", v)
			first = false
		}
		if wantL {
			emit(l)
		}
		if wantW {
			emit(w)
		}
		if wantC {
			emit(c)
		}
		if name != "" {
			io.printf(" %s", name)
		}
		io.println("")
	}

	if len(files) == 0 {
		if io.in == nil {
			io.errPrintln("usage: wc [-lwc] [file...]")
			return 1
		}
		l, w, c, interrupted := countFile(io.in)
		if interrupted {
			io.errPrintln("^C")
			return 130
		}
		printCounts(l, w, c, "")
		return 0
	}

	var totL, totW, totC uint64
	status := 0
	for _, fn := range files {
		if s.checkCtrlC() {
			io.errPrintln("^C")
			return 130
		}
		p := s.resolvePath(fn)
		f, err := vfs.Open(p, vfs.O_RDONLY)
		if err != nil {
			io.errPrintf("wc: %s: %s\n", p, err.Error())
			status = 1
			continue
		}
		l, w, c, interrupted := countFile(f)
		_ = f.Close()
		if interrupted {
			io.errPrintln("^C")
			return 130
		}
		totL += l
		totW += w
		totC += c
		printCounts(l, w, c, fn)
	}
	if len(files) > 1 {
		printCounts(totL, totW, totC, "total")
	}
	return status
}

func parseLineLimit(args []string) (int, []string, bool) {
	limit := 10
	i := 0
	if i < len(args) && args[i] == "-n" && i+1 < len(args) {
		v := parseSmallInt(args[i+1])
		if v < 0 {
			return 0, nil, false
		}
		limit = v
		i += 2
	} else if i < len(args) && len(args[i]) > 1 && args[i][0] == '-' && args[i][1] >= '0' && args[i][1] <= '9' {
		v := parseSmallInt(args[i][1:])
		if v < 0 {
			return 0, nil, false
		}
		limit = v
		i++
	}
	return limit, args[i:], true
}

func (s *Shell) cmdHead(args []string, io *cmdIO) int {
	limit, files, ok := parseLineLimit(args)
	if !ok {
		io.errPrintln("usage: head [-n N] [file...]")
		return 1
	}

	headFile := func(f vfs.File) {
		if limit == 0 {
			return
		}
		seen := 0
		_ = streamLines(f, func(ln []byte) bool {
			io.writeBytes(ln)
			io.writeBytes([]byte{'\n'})
			seen++
			return seen < limit && !io.broken
		})
	}

	if len(files) == 0 {
		if io.in == nil {
			io.errPrintln("usage: head [-n N] [file...]")
			return 1
		}
		headFile(io.in)
		return 0
	}
	status := 0
	for idx, fn := range files {
		p := s.resolvePath(fn)
		f, err := vfs.Open(p, vfs.O_RDONLY)
		if err != nil {
			io.errPrintf("head: %s: %s\n", p, err.Error())
			status = 1
			continue
		}
		if len(files) > 1 {
			if idx > 0 {
				io.println("")
			}
			io.printf("==> %s <==\n", fn)
		}
		headFile(f)
		_ = f.Close()
	}
	return status
}

func (s *Shell) cmdTail(args []string, io *cmdIO) int {
	limit, files, ok := parseLineLimit(args)
	if !ok {
		io.errPrintln("usage: tail [-n N] [file...]")
		return 1
	}
	if limit > 256 {
		limit = 256
	}

	tailFile := func(f vfs.File) {
		if limit == 0 {
			return
		}
		ring := make([][]byte, limit)
		count := 0
		_ = streamLines(f, func(ln []byte) bool {
			slot := count % limit
			ring[slot] = append(ring[slot][:0], ln...)
			count++
			return true
		})
		start := 0
		if count > limit {
			start = count - limit
		}
		for i := start; i < count && !io.broken; i++ {
			io.writeBytes(ring[i%limit])
			io.writeBytes([]byte{'\n'})
		}
	}

	if len(files) == 0 {
		if io.in == nil {
			io.errPrintln("usage: tail [-n N] [file...]")
			return 1
		}
		tailFile(io.in)
		return 0
	}
	status := 0
	for idx, fn := range files {
		p := s.resolvePath(fn)
		f, err := vfs.Open(p, vfs.O_RDONLY)
		if err != nil {
			io.errPrintf("tail: %s: %s\n", p, err.Error())
			status = 1
			continue
		}
		if len(files) > 1 {
			if idx > 0 {
				io.println("")
			}
			io.printf("==> %s <==\n", fn)
		}
		tailFile(f)
		_ = f.Close()
	}
	return status
}

func (s *Shell) cmdFind(args []string, io *cmdIO) int {
	root := s.cwd
	nameFilter := ""
	i := 0
	if i < len(args) && len(args[i]) > 0 && args[i][0] != '-' {
		root = s.resolvePath(args[i])
		i++
	}
	for i < len(args) {
		if args[i] == "-name" && i+1 < len(args) {
			nameFilter = args[i+1]
			i += 2
		} else {
			io.errPrintln("usage: find [dir] [-name <substr>]")
			return 1
		}
	}

	if _, err := vfs.Stat(root); err != nil {
		io.errPrintf("find: %s: %s\n", root, err.Error())
		return 1
	}

	interrupted := false
	var walk func(path string, depth int)
	walk = func(path string, depth int) {
		if depth > 16 || io.broken || interrupted {
			return
		}
		if s.checkCtrlC() {
			interrupted = true
			return
		}
		_, base := splitDirBase(path)
		if nameFilter == "" || containsSubstr(base, nameFilter, false) {
			io.println(path)
		}
		entries, err := vfs.List(path)
		if err != nil {
			return
		}
		for _, e := range entries {
			if io.broken || interrupted {
				return
			}
			if s.checkCtrlC() {
				interrupted = true
				return
			}
			child := "/" + e.Name
			if path != "/" {
				child = path + "/" + e.Name
			}
			if e.Type == vfs.TypeDir {
				walk(child, depth+1)
			} else if nameFilter == "" || containsSubstr(e.Name, nameFilter, false) {
				io.println(child)
			}
		}
	}
	walk(root, 0)
	if interrupted {
		io.errPrintln("^C")
		return 130
	}
	return 0
}

func (s *Shell) cmdEcho(args []string, io *cmdIO) int {
	noNewline := false
	start := 0
	if len(args) > 0 && args[0] == "-n" {
		noNewline = true
		start = 1
	}
	for i := start; i < len(args); i++ {
		if i > start {
			io.print(" ")
		}
		io.print(args[i])
	}
	if !noNewline {
		io.println("")
	}
	return 0
}

func (s *Shell) cmdEnv(io *cmdIO) int {
	for i := 0; i < s.envCount; i++ {
		io.printf("%s=%s\n", s.env[i].key, s.env[i].val)
	}
	return 0
}

func (s *Shell) cmdExport(args []string, io *cmdIO) int {
	if len(args) == 0 {
		return s.cmdEnv(io)
	}
	for _, a := range args {
		eq := indexByte(a, '=')
		if eq <= 0 {
			io.errPrintf("export: invalid assignment: %s (expected KEY=VALUE)\n", a)
			return 1
		}
		s.setEnv(a[:eq], a[eq+1:])
	}
	return 0
}

func (s *Shell) cmdUnset(args []string) int {
	for _, a := range args {
		s.unsetEnv(a)
	}
	return 0
}

func (s *Shell) cmdSpawn(args []string, io *cmdIO) int {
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
		io.errPrintln("spawn: task table full")
		return 1
	}
	io.printf("spawned background task '%s' (TID=%u, runs for 5s)\n", name, tid)
	return 0
}

func (s *Shell) cmdDemo(io *cmdIO) int {
	if io.isTTY() {
		io.printf("%s[demo] Running live GoOS multitasking + generic IPC demo...%s\n", ansiYellow, ansiReset)
	} else {
		io.println("[demo] Running live GoOS multitasking + generic IPC demo...")
	}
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
	io.printf("[demo] Producer TID=%u -> Consumer TID=%u | sum of squares 1..10 = %d (expected 385)\n",
		pID, cID, res)
	if res == 385 {
		if io.isTTY() {
			io.printf("%s[demo] DEMO_OK%s\n", ansiGreen, ansiReset)
		} else {
			io.println("[demo] DEMO_OK")
		}
		return 0
	}
	return 1
}

func (s *Shell) cmdExec(args []string, io *cmdIO) int {
	if len(args) == 0 {
		io.errPrintln("usage: exec </bin/hello | /bin/fib | /bin/fault> [args...]")
		return 1
	}
	target := args[0]
	if target[0] != '/' {
		if _, err := vfs.Stat(s.resolvePath(target)); err == nil {
			target = s.resolvePath(target)
		} else if resolved, ok := s.resolveExecutable(target); ok {
			target = resolved
		} else {
			target = "/bin/" + target
		}
	}
	elfData, err := vfs.ReadFile(target)
	if err != nil {
		io.errPrintf("exec: %s: %s\n", target, err.Error())
		return 1
	}
	code, err := user.ExecELFIO(target, elfData, args, io.in, io.out, io.errOut)
	if err != nil {
		io.errPrintf("exec: %s: %s\n", target, err.Error())
		return 1
	}
	if io.isTTY() {
		io.printf("[exec] %s exited with status %d\n", target, code)
	}
	return int(code)
}

func (s *Shell) cmdIfconfig(io *cmdIO) int {
	ns := net.Default()
	if ns == nil {
		io.errPrintln("ifconfig: no VirtIO network device attached")
		return 1
	}
	mac := ns.Dev.MAC()
	rx, tx := ns.Dev.Stats()
	io.printf("eth0: flags=UP,RUNNING mtu=1500\n")
	io.printf("      inet  %u.%u.%u.%u  netmask 255.255.255.0  gw %u.%u.%u.%u\n",
		net.LocalIP[0], net.LocalIP[1], net.LocalIP[2], net.LocalIP[3],
		net.GatewayIP[0], net.GatewayIP[1], net.GatewayIP[2], net.GatewayIP[3])
	io.printf("      ether %02x:%02x:%02x:%02x:%02x:%02x  slot=%d\n",
		mac[0], mac[1], mac[2], mac[3], mac[4], mac[5], ns.Dev.Slot())
	io.printf("      rx_pkts=%u  tx_pkts=%u  http_reqs=%u (listening on :80)\n",
		rx, tx, ns.HTTPRequests())
	return 0
}

func (s *Shell) cmdPing(args []string, io *cmdIO) int {
	ns := net.Default()
	if ns == nil {
		io.errPrintln("ping: no VirtIO network device attached")
		return 1
	}
	count := 3
	target := net.GatewayIP
	hasTarget := false
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" && i+1 < len(args) {
			v := parseSmallInt(args[i+1])
			if v <= 0 {
				io.errPrintf("ping: invalid count: %s\n", args[i+1])
				return 1
			}
			count = v
			i++
		} else if !hasTarget {
			if ip, ok := parseIPv4(args[i]); ok {
				target = ip
				hasTarget = true
			} else {
				io.errPrintf("ping: invalid IPv4 address: %s\n", args[i])
				return 1
			}
		} else {
			io.errPrintln("usage: ping [-c count] [ipv4]")
			return 1
		}
	}
	io.printf("PING %u.%u.%u.%u: 64 data bytes\n", target[0], target[1], target[2], target[3])
	sent, recv := 0, 0
	interrupted := false
	for seq := 1; seq <= count; seq++ {
		if s.checkCtrlC() {
			interrupted = true
			io.errPrintln("^C")
			break
		}
		sent++
		rtt, ok := ns.Ping(target, uint16(seq))
		if ok {
			recv++
			io.printf("64 bytes from %u.%u.%u.%u: icmp_seq=%u time=%u ms\n",
				target[0], target[1], target[2], target[3], seq, rtt)
		} else {
			io.printf("Request timeout for icmp_seq=%u\n", seq)
		}
		if seq < count {
			if s.sleepInterruptible(100) {
				interrupted = true
				io.errPrintln("^C")
				break
			}
		}
	}
	io.printf("--- %u.%u.%u.%u ping statistics: %d transmitted, %d received ---\n",
		target[0], target[1], target[2], target[3], sent, recv)
	if interrupted {
		return 130
	}
	if recv > 0 {
		return 0
	}
	return 1
}

func (s *Shell) cmdNslookup(args []string, io *cmdIO) int {
	if len(args) != 1 {
		io.errPrintln("usage: nslookup <hostname>")
		return 1
	}
	host := args[0]
	ip, err := net.ResolveDNS(host)
	if err != nil {
		io.errPrintf("nslookup: %s: %s\n", host, err.Error())
		return 1
	}
	io.printf("Name:    %s\nAddress: %s\n", host, net.FormatIPv4(ip))
	return 0
}

func (s *Shell) cmdCurl(args []string, io *cmdIO) int {
	includeStatus := false
	rawURL := ""
	for _, a := range args {
		if a == "-i" {
			includeStatus = true
		} else if len(a) > 0 && a[0] == '-' {
			io.errPrintf("curl: unknown flag %s\n", a)
			return 1
		} else if rawURL == "" {
			rawURL = a
		} else {
			io.errPrintln("usage: curl [-i] <http://host[:port]/path>")
			return 1
		}
	}
	if rawURL == "" {
		io.errPrintln("usage: curl [-i] <http://host[:port]/path>")
		return 1
	}
	status, body, err := net.HTTPGet(rawURL)
	if err != nil {
		io.errPrintf("curl: %s: %s\n", rawURL, err.Error())
		return 1
	}
	if includeStatus {
		io.printf("HTTP %d (%d bytes)\n", status, len(body))
	}
	if len(body) > 0 {
		io.writeBytes(body)
		if io.isTTY() && body[len(body)-1] != '\n' {
			io.println("")
		}
	}
	if status < 200 || status >= 400 {
		return 1
	}
	return 0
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

func (s *Shell) cmdCores(args []string, io *cmdIO) int {
	if len(args) > 0 && args[0] == "bench" {
		total, ms, n := smp.RunPrimeBench(100000)
		io.printf("[smp] Parallel primes < 100000 across %d cores: count=%u in %u ms\n", n, total, ms)
	}
	snap := smp.Snapshot()
	if io.isTTY() {
		io.printf("%s%-4s %-8s %-4s %-8s %-9s %-9s %-5s %-8s%s\n",
			ansiBold, "CPU", "STATE", "MMU", "TICKS", "SWITCHES", "RUNS", "JOBS", "PRIMES", ansiReset)
	} else {
		io.printf("%-4s %-8s %-4s %-8s %-9s %-9s %-5s %-8s\n",
			"CPU", "STATE", "MMU", "TICKS", "SWITCHES", "RUNS", "JOBS", "PRIMES")
	}
	for i := 0; i < smp.MaxCores; i++ {
		st := "OFFLINE"
		if snap[i].Online != 0 {
			st = "ONLINE"
		}
		mmu := "off"
		if snap[i].MMUOn != 0 {
			mmu = "on"
		}
		io.printf("%-4d %-8s %-4s %-8u %-9u %-9u %-5u %u\n",
			i, st, mmu, snap[i].Ticks, snap[i].Switches, snap[i].SchedRuns, snap[i].JobsDone, snap[i].LastPrimes)
	}
	return 0
}

func (s *Shell) execScript(path string, data []byte, args []string, io *cmdIO) int {
	eng := script.New()
	eng.SetOutput(io.print)
	eng.SetArgs(args)
	eng.SetPathResolver(s.resolvePath)
	eng.SetInterrupt(s.checkCtrlC)
	if err := eng.Run(string(data)); err != nil {
		if err == script.ErrInterrupted {
			io.errPrintln("^C")
			return 130
		}
		io.errPrintf("run: %s: %s\n", path, err.Error())
		return 1
	}
	return 0
}

func (s *Shell) cmdRun(args []string, io *cmdIO) int {
	if len(args) == 0 {
		io.errPrintln("usage: run <script.gs> [args...] (try: run /scripts/demo.gs)")
		return 1
	}
	p := s.resolvePath(args[0])
	data, err := vfs.ReadFile(p)
	if err != nil {
		io.errPrintf("run: %s: %s\n", p, err.Error())
		return 1
	}
	scriptArgs := make([]string, len(args))
	scriptArgs[0] = p
	for i := 1; i < len(args); i++ {
		scriptArgs[i] = args[i]
	}
	return s.execScript(p, data, scriptArgs, io)
}

func (s *Shell) cmdCalc(args []string, io *cmdIO) int {
	if len(args) == 0 {
		io.errPrintln("usage: calc <expression> (example: calc (10 + 5) * 3 - 7)")
		return 1
	}
	expr := ""
	for i, a := range args {
		if i > 0 {
			expr += " "
		}
		expr += a
	}
	eng := script.New()
	eng.SetPathResolver(s.resolvePath)
	val, err := eng.EvalValue(expr)
	if err != nil {
		io.errPrintf("calc: %s\n", err.Error())
		return 1
	}
	io.println(val.String())
	return 0
}

func (s *Shell) cmdHistory(args []string, io *cmdIO) int {
	if len(args) > 0 && args[0] == "-c" {
		for i := range s.history {
			s.history[i] = ""
		}
		s.histCount = 0
		return 0
	}
	start := 0
	if s.histCount > maxHistorySize {
		start = s.histCount - maxHistorySize
	}
	for i := start; i < s.histCount; i++ {
		io.printf("%4d  %s\n", i+1, s.history[i%maxHistorySize])
	}
	return 0
}

func (s *Shell) cmdSleep(args []string, io *cmdIO) int {
	if len(args) != 1 {
		io.errPrintln("usage: sleep <ms>")
		return 1
	}
	ms := parseSmallInt(args[0])
	if ms < 0 {
		io.errPrintf("sleep: invalid duration: %s\n", args[0])
		return 1
	}
	if s.sleepInterruptible(uint64(ms)) {
		io.errPrintln("^C")
		return 130
	}
	return 0
}

// --- String helper utilities (zero stdlib bloat) ---

func intToStr(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func trimWS(s string) string {
	lo, hi := 0, len(s)
	for lo < hi && (s[lo] == ' ' || s[lo] == '\t') {
		lo++
	}
	for hi > lo && (s[hi-1] == ' ' || s[hi-1] == '\t') {
		hi--
	}
	return s[lo:hi]
}

func hasPrefix(s, pfx string) bool {
	return len(s) >= len(pfx) && s[:len(pfx)] == pfx
}

func containsByte(s string, b byte) bool {
	return indexByte(s, b) >= 0
}

func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}

func lastIndexByte(s string, b byte) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == b {
			return i
		}
	}
	return -1
}

func containsStr(list []string, target string) bool {
	for _, x := range list {
		if x == target {
			return true
		}
	}
	return false
}

func splitColon(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ':' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return out
}

func splitDirBase(clean string) (string, string) {
	if clean == "/" {
		return "/", ""
	}
	last := lastIndexByte(clean, '/')
	if last <= 0 {
		return "/", clean[1:]
	}
	return clean[:last], clean[last+1:]
}

func lowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

func containsSubstr(s, pat string, ignoreCase bool) bool {
	if len(pat) == 0 {
		return true
	}
	if len(pat) > len(s) {
		return false
	}
	for i := 0; i <= len(s)-len(pat); i++ {
		match := true
		for j := 0; j < len(pat); j++ {
			a, b := s[i+j], pat[j]
			if ignoreCase {
				a = lowerASCII(a)
				b = lowerASCII(b)
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func containsSubstrBytes(s []byte, pat string, ignoreCase bool) bool {
	if len(pat) == 0 {
		return true
	}
	if len(pat) > len(s) {
		return false
	}
	for i := 0; i <= len(s)-len(pat); i++ {
		match := true
		for j := 0; j < len(pat); j++ {
			a, b := s[i+j], pat[j]
			if ignoreCase {
				a = lowerASCII(a)
				b = lowerASCII(b)
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
