// Package shell implements GoOS's interactive command-line shell with line
// editing, tab completion, ANSI colors, command history, pipelines, I/O
// redirection, environment variables, PATH resolution, and Unix-style utilities.
package shell

import (
	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/term"
	"github.com/JackFurton/operating-system-in-go/pkg/uart"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
)

const (
	maxLineLen     = 256
	maxHistorySize = 16
	maxEnvVars     = 32

	ansiReset  = "\x1b[0m"
	ansiBold   = "\x1b[1m"
	ansiCyan   = "\x1b[36m"
	ansiGreen  = "\x1b[32m"
	ansiYellow = "\x1b[33m"
	ansiBlue   = "\x1b[34m"
	ansiRed    = "\x1b[31m"
	ansiDim    = "\x1b[2m"
)

type envEntry struct {
	key string
	val string
}

// Shell holds interactive session state.
type Shell struct {
	Version     string
	GUILauncher func()
	cwd         string
	history     [maxHistorySize]string
	histCount   int
	workerSeq   uint32
	env         [maxEnvVars]envEntry
	envCount    int
	lastStatus  int
}

// New creates an interactive GoOS shell instance.
func New(version string) *Shell {
	sh := &Shell{
		Version: version,
		cwd:     "/",
	}
	sh.setEnv("PATH", "/bin")
	sh.setEnv("HOME", "/")
	sh.setEnv("PWD", "/")
	sh.setEnv("SHELL", "/bin/sh")
	sh.setEnv("OS", "GoOS")
	sh.setEnv("VERSION", version)
	return sh
}

func (s *Shell) getEnv(key string) string {
	if key == "?" {
		return intToStr(s.lastStatus)
	}
	for i := 0; i < s.envCount; i++ {
		if s.env[i].key == key {
			return s.env[i].val
		}
	}
	return ""
}

func (s *Shell) setEnv(key, val string) {
	if key == "" {
		return
	}
	for i := 0; i < s.envCount; i++ {
		if s.env[i].key == key {
			s.env[i].val = val
			return
		}
	}
	if s.envCount < maxEnvVars {
		s.env[s.envCount] = envEntry{key: key, val: val}
		s.envCount++
	}
}

func (s *Shell) unsetEnv(key string) {
	for i := 0; i < s.envCount; i++ {
		if s.env[i].key == key {
			for j := i + 1; j < s.envCount; j++ {
				s.env[j-1] = s.env[j]
			}
			s.envCount--
			s.env[s.envCount] = envEntry{}
			return
		}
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

// readLine provides full cursor-based line editing (Left/Right/Home/End/Delete,
// Up/Down history, Ctrl-A/E/K/U/L/C, and Tab completion).
func (s *Shell) readLine() string {
	var buf [maxLineLen]byte
	n := 0
	pos := 0
	histCursor := s.histCount

	moveLeft := func(count int) {
		for i := 0; i < count; i++ {
			kfmt.Print("\b")
		}
	}

	moveToEnd := func() {
		for pos < n {
			kfmt.Printf("%c", buf[pos])
			pos++
		}
	}

	replaceLine := func(newText string) {
		moveToEnd()
		for n > 0 {
			kfmt.Print("\b \b")
			n--
		}
		pos = 0
		for i := 0; i < len(newText) && n < maxLineLen-1; i++ {
			buf[n] = newText[i]
			kfmt.Printf("%c", newText[i])
			n++
			pos++
		}
	}

	insertBytes := func(text string) {
		for k := 0; k < len(text) && n < maxLineLen-1; k++ {
			c := text[k]
			// Shift tail right by 1.
			for i := n; i > pos; i-- {
				buf[i] = buf[i-1]
			}
			buf[pos] = c
			n++
			for i := pos; i < n; i++ {
				kfmt.Printf("%c", buf[i])
			}
			pos++
			moveLeft(n - pos)
		}
	}

	deleteAt := func(idx int) {
		if idx < 0 || idx >= n {
			return
		}
		for i := idx; i < n-1; i++ {
			buf[i] = buf[i+1]
		}
		n--
		for i := idx; i < n; i++ {
			kfmt.Printf("%c", buf[i])
		}
		kfmt.Print(" ")
		moveLeft(n - idx + 1)
	}

	redrawFull := func() {
		s.printPrompt()
		for i := 0; i < n; i++ {
			kfmt.Printf("%c", buf[i])
		}
		moveLeft(n - pos)
	}

	for {
		c := readKey()
		switch c {
		case '\r', '\n':
			moveToEnd()
			kfmt.Println("")
			return string(buf[:n])

		case 0x08, 0x7F: // Backspace / DEL
			if pos > 0 {
				pos--
				kfmt.Print("\b")
				deleteAt(pos)
			}

		case 0x01: // Ctrl-A (Home)
			moveLeft(pos)
			pos = 0

		case 0x05: // Ctrl-E (End)
			moveToEnd()

		case 0x0B: // Ctrl-K (kill to end of line)
			if pos < n {
				rem := n - pos
				for i := 0; i < rem; i++ {
					kfmt.Print(" ")
				}
				moveLeft(rem)
				n = pos
			}

		case 0x15: // Ctrl-U (kill entire line)
			replaceLine("")

		case 0x03: // Ctrl-C
			moveToEnd()
			kfmt.Println("^C")
			return ""

		case 0x0C: // Ctrl-L
			kfmt.Print("\x1b[2J\x1b[H")
			redrawFull()

		case 0x09: // Tab completion
			suffix, candidates := s.completeAt(string(buf[:pos]))
			if len(suffix) > 0 {
				insertBytes(suffix)
			} else if len(candidates) > 1 {
				moveToEnd()
				kfmt.Println("")
				for i, cand := range candidates {
					if i > 0 {
						kfmt.Print("  ")
					}
					kfmt.Print(cand)
				}
				kfmt.Println("")
				redrawFull()
			}

		case 0x1B: // ANSI escape sequence
			next1 := readKey()
			if next1 != '[' {
				continue
			}
			next2 := readKey()
			switch next2 {
			case 'A': // Up arrow (history back)
				minIdx := 0
				if s.histCount > maxHistorySize {
					minIdx = s.histCount - maxHistorySize
				}
				if histCursor > minIdx {
					histCursor--
					replaceLine(s.history[histCursor%maxHistorySize])
				}
			case 'B': // Down arrow (history forward)
				if histCursor < s.histCount {
					histCursor++
					if histCursor == s.histCount {
						replaceLine("")
					} else {
						replaceLine(s.history[histCursor%maxHistorySize])
					}
				}
			case 'C': // Right arrow
				if pos < n {
					kfmt.Printf("%c", buf[pos])
					pos++
				}
			case 'D': // Left arrow
				if pos > 0 {
					pos--
					kfmt.Print("\b")
				}
			case 'H': // Home
				moveLeft(pos)
				pos = 0
			case 'F': // End
				moveToEnd()
			case '1', '3', '4': // Extended CSI (1~=Home, 3~=Delete, 4~=End)
				tilde := readKey()
				if tilde == '~' {
					switch next2 {
					case '1':
						moveLeft(pos)
						pos = 0
					case '3':
						if pos < n {
							deleteAt(pos)
						}
					case '4':
						moveToEnd()
					}
				}
			}

		default:
			if c >= 0x20 && c < 0x7F && n < maxLineLen-1 {
				insertBytes(string([]byte{c}))
			}
		}
	}
}

// completeAt computes Tab-completion suffix and candidate list for the token ending at cursor.
func (s *Shell) completeAt(prefixLine string) (string, []string) {
	// Find start of current word (after space, tab, |, ;, &, <, >).
	tokStart := len(prefixLine)
	for tokStart > 0 {
		ch := prefixLine[tokStart-1]
		if ch == ' ' || ch == '\t' || ch == '|' || ch == ';' || ch == '&' || ch == '<' || ch == '>' {
			break
		}
		tokStart--
	}
	word := prefixLine[tokStart:]

	// Determine whether we are in command position (start of line or right after |, ;, &&).
	before := trimWS(prefixLine[:tokStart])
	isCmdPos := len(before) == 0
	if !isCmdPos {
		last := before[len(before)-1]
		if last == '|' || last == ';' || last == '&' {
			isCmdPos = true
		}
	}

	var matches []string
	var isDir []bool

	if isCmdPos && !containsByte(word, '/') {
		for _, name := range builtinNames {
			if hasPrefix(name, word) {
				matches = append(matches, name)
				isDir = append(isDir, false)
			}
		}
		// Also offer executables in $PATH directories.
		for _, dir := range splitColon(s.getEnv("PATH")) {
			entries, err := vfs.List(dir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if e.Type == vfs.TypeFile && hasPrefix(e.Name, word) && !containsStr(matches, e.Name) {
					matches = append(matches, e.Name)
					isDir = append(isDir, false)
				}
			}
		}
	} else {
		// VFS path completion.
		dirPrefix := ""
		basePrefix := word
		lastSlash := lastIndexByte(word, '/')
		if lastSlash >= 0 {
			dirPrefix = word[:lastSlash+1]
			basePrefix = word[lastSlash+1:]
		}
		searchDir := s.cwd
		if dirPrefix != "" {
			searchDir = s.resolvePath(dirPrefix)
		}
		entries, err := vfs.List(searchDir)
		if err == nil {
			for _, e := range entries {
				if hasPrefix(e.Name, basePrefix) {
					cand := dirPrefix + e.Name
					if e.Type == vfs.TypeDir {
						cand += "/"
						isDir = append(isDir, true)
					} else {
						isDir = append(isDir, false)
					}
					matches = append(matches, cand)
				}
			}
		}
	}

	if len(matches) == 0 {
		return "", nil
	}
	if len(matches) == 1 {
		suffix := matches[0][len(word):]
		if !isDir[0] {
			suffix += " "
		}
		return suffix, matches
	}

	// Find longest common prefix among matches.
	lcp := matches[0]
	for i := 1; i < len(matches); i++ {
		j := 0
		for j < len(lcp) && j < len(matches[i]) && lcp[j] == matches[i][j] {
			j++
		}
		lcp = lcp[:j]
	}
	if len(lcp) > len(word) {
		return lcp[len(word):], matches
	}
	return "", matches
}

// Execute parses and executes a command line with chaining (;, &&), pipelines (|),
// redirection (<, >, >>), quoting, and lazy environment variable expansion.
func (s *Shell) Execute(line string) {
	chains, err := splitChains(line)
	if err != nil {
		kfmt.Printf("%s%s%s\n", ansiRed, err.Error(), ansiReset)
		s.lastStatus = 1
		return
	}
	for _, item := range chains {
		if item.cond == "&&" && s.lastStatus != 0 {
			continue
		}
		pipelines, err := parseCommandLine(item.text, s.getEnv)
		if err != nil {
			kfmt.Printf("%s%s%s\n", ansiRed, err.Error(), ansiReset)
			s.lastStatus = 1
			return
		}
		for _, pl := range pipelines {
			s.lastStatus = s.execPipeline(pl.cmds)
		}
	}
}

func (s *Shell) execPipeline(cmds []cmdSpec) int {
	if len(cmds) == 0 {
		return 0
	}
	if len(cmds) == 1 {
		return s.execSingle(&cmds[0], nil, nil)
	}

	// Multi-stage pipeline connected by PMM-backed vfs.Pipe() ring buffers.
	n := len(cmds)
	readers := make([]vfs.File, n-1)
	writers := make([]vfs.File, n-1)
	for i := 0; i < n-1; i++ {
		readers[i], writers[i] = vfs.Pipe()
	}

	doneChans := make([]*ksync.Channel[int], n-1)
	for i := 0; i < n-1; i++ {
		idx := i
		cmdCopy := cmds[idx]
		var stageIn vfs.File
		if idx > 0 {
			stageIn = readers[idx-1]
		}
		stageOut := writers[idx]
		ch := ksync.NewChannel[int](1)
		doneChans[idx] = ch

		tid := sched.Spawn("sh-pipe", func() {
			code := s.execSingle(&cmdCopy, stageIn, stageOut)
			if stageOut != nil {
				_ = stageOut.Close()
			}
			if stageIn != nil {
				_ = stageIn.Close()
			}
			ch.Send(code)
		})
		if tid == 0 {
			// Task table full: cleanly tear down already-spawned upstream stages
			// and close all remaining pipe ends so PMM pages are freed without deadlocking.
			kfmt.Println("shell: pipeline failed (task table full)")
			if idx > 0 {
				_ = readers[idx-1].Close()
			}
			for j := idx; j < n-1; j++ {
				_ = writers[j].Close()
				_ = readers[j].Close()
			}
			for j := 0; j < idx; j++ {
				doneChans[j].Recv()
			}
			return 1
		}
	}

	// Run final stage directly in the shell task.
	lastIn := readers[n-2]
	lastCode := s.execSingle(&cmds[n-1], lastIn, nil)
	_ = lastIn.Close()

	// Wait for all upstream stages to exit cleanly.
	for i := 0; i < n-1; i++ {
		doneChans[i].Recv()
	}
	return lastCode
}

func (s *Shell) execSingle(spec *cmdSpec, pipeIn, pipeOut vfs.File) int {
	io := &cmdIO{
		in:  pipeIn,
		out: pipeOut,
	}

	var openedIn vfs.File
	var openedOut vfs.File

	if spec.inFile != "" {
		p := s.resolvePath(spec.inFile)
		f, err := vfs.Open(p, vfs.O_RDONLY)
		if err != nil {
			io.errPrintf("%s: %s\n", p, err.Error())
			return 1
		}
		openedIn = f
		io.in = f
	}

	if spec.outFile != "" {
		p := s.resolvePath(spec.outFile)
		flags := vfs.O_WRONLY | vfs.O_CREATE
		if spec.appendOut {
			flags |= vfs.O_APPEND
		} else {
			flags |= vfs.O_TRUNC
		}
		f, err := vfs.Open(p, flags)
		if err != nil {
			if openedIn != nil {
				_ = openedIn.Close()
			}
			io.errPrintf("%s: %s\n", p, err.Error())
			return 1
		}
		openedOut = f
		io.out = f
	}

	code := s.dispatch(spec.args, io)

	if openedOut != nil {
		if err := openedOut.Close(); err != nil {
			io.errPrintf("%s: %s\n", spec.outFile, err.Error())
			if code == 0 {
				code = 1
			}
		}
	}
	if openedIn != nil {
		_ = openedIn.Close()
	}
	return code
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
