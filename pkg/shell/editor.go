package shell

import (
	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
)

// cmdEdit launches GoOS's interactive line-oriented file editor on a GoFS file.
// Works cleanly over both serial terminals and the built-in GUI terminal.
func (s *Shell) cmdEdit(args []string) {
	if len(args) == 0 {
		kfmt.Println("usage: edit <file>")
		return
	}
	path := s.resolvePath(args[0])

	var lines []string
	if data, err := vfs.ReadFile(path); err == nil {
		start := 0
		for i := 0; i <= len(data); i++ {
			if i == len(data) || data[i] == '\n' {
				if i == len(data) && start == i {
					break
				}
				ln := string(data[start:i])
				if len(ln) > 0 && ln[len(ln)-1] == '\r' {
					ln = ln[:len(ln)-1]
				}
				lines = append(lines, ln)
				start = i + 1
			}
		}
	}

	kfmt.Printf("%sGoOS Editor: %s (%d lines)%s\n", ansiCyan, path, len(lines), ansiReset)
	kfmt.Println("Commands: :p (print), :d <n> (delete), :i <n> <text> (insert), :r <n> <text> (replace), :c (clear), :w (save), :wq (save & quit), :q (quit)")
	kfmt.Println("Any other text appends a new line.")

	printBuf := func() {
		if len(lines) == 0 {
			kfmt.Println("  (empty buffer)")
			return
		}
		for i, ln := range lines {
			kfmt.Printf("  %s%2d%s | %s\n", ansiDim, i+1, ansiReset, ln)
		}
	}

	saveBuf := func() bool {
		// Pre-size single buffer instead of O(N^2) string concatenation.
		total := 0
		for _, ln := range lines {
			total += len(ln) + 1
		}
		out := make([]byte, 0, total)
		for _, ln := range lines {
			out = append(out, ln...)
			out = append(out, '\n')
		}
		if err := vfs.WriteFile(path, out); err != nil {
			kfmt.Printf("%sedit: save failed: %s%s\n", ansiRed, err.Error(), ansiReset)
			return false
		}
		kfmt.Printf("%ssaved %d bytes (%d lines) to %s%s\n", ansiGreen, len(out), len(lines), path, ansiReset)
		return true
	}

	printBuf()

	for {
		kfmt.Printf("%sedit[%d]> %s", ansiYellow, len(lines)+1, ansiReset)
		line := s.readLine()
		switch {
		case line == ":p":
			printBuf()
		case line == ":c":
			lines = nil
			kfmt.Println("buffer cleared")
		case line == ":w":
			saveBuf()
		case line == ":wq":
			if saveBuf() {
				return
			}
		case line == ":q":
			return
		case len(line) >= 3 && line[:3] == ":d ":
			idx := parseSmallInt(trimWS(line[3:]))
			if idx < 1 || idx > len(lines) {
				kfmt.Println("edit: invalid line number")
			} else {
				lines = append(lines[:idx-1], lines[idx:]...)
				kfmt.Printf("deleted line %d\n", idx)
			}
		case len(line) >= 3 && line[:3] == ":i ":
			rest := trimWS(line[3:])
			sp := indexByte(rest, ' ')
			if sp <= 0 {
				kfmt.Println("usage: :i <line> <text>")
				continue
			}
			idx := parseSmallInt(rest[:sp])
			txt := rest[sp+1:]
			if idx < 1 || idx > len(lines)+1 {
				kfmt.Println("edit: invalid line number")
			} else {
				lines = append(lines, "")
				for j := len(lines) - 1; j > idx-1; j-- {
					lines[j] = lines[j-1]
				}
				lines[idx-1] = txt
				kfmt.Printf("inserted line %d\n", idx)
			}
		case len(line) >= 3 && line[:3] == ":r ":
			rest := trimWS(line[3:])
			sp := indexByte(rest, ' ')
			if sp <= 0 {
				kfmt.Println("usage: :r <line> <text>")
				continue
			}
			idx := parseSmallInt(rest[:sp])
			txt := rest[sp+1:]
			if idx < 1 || idx > len(lines) {
				kfmt.Println("edit: invalid line number")
			} else {
				lines[idx-1] = txt
				kfmt.Printf("replaced line %d\n", idx)
			}
		default:
			lines = append(lines, line)
		}
	}
}

func parseSmallInt(s string) int {
	if len(s) == 0 {
		return -1
	}
	val := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return -1
		}
		val = val*10 + int(s[i]-'0')
	}
	return val
}
