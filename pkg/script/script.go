// Package script implements GoScript, a compact expression evaluator and
// scripting interpreter running directly inside GoOS on scripts stored in GoFS.
//
// Supported statements:
//   let <name> = <expr>
//   print <"text" | expr>, ...
//   repeat <expr> ... end
//   if <expr> <==|!=|<|<=|>|>=> <expr> ... end
//   sleep <expr>
//   # comments
package script

import (
	"errors"

	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
)

const (
	maxVars  = 32
	maxSteps = 50000
)

type variable struct {
	name string
	val  int64
}

// Engine holds interpreter variable state for a script execution.
type Engine struct {
	vars  [maxVars]variable
	nVars int
	steps int
}

// New creates a fresh GoScript interpreter context.
func New() *Engine {
	return &Engine{}
}

// InstallStarterScripts writes /scripts/demo.gs onto GoFS if not already present.
func InstallStarterScripts() {
	_ = vfs.Mkdir("/scripts")
	if _, err := vfs.Stat("/scripts/demo.gs"); err != nil {
		_ = vfs.WriteFile("/scripts/demo.gs", []byte(
			"# GoScript demo running natively inside GoOS!\n"+
				"let a = 0\n"+
				"let b = 1\n"+
				"let sum = 0\n"+
				"print \"GoScript Fibonacci + Sum:\"\n"+
				"repeat 10\n"+
				"  print \"  val =\", a\n"+
				"  let sum = sum + a\n"+
				"  let next = a + b\n"+
				"  let a = b\n"+
				"  let b = next\n"+
				"end\n"+
				"print \"Total sum =\", sum\n",
		))
	}
}

func (e *Engine) getVar(name string) (int64, bool) {
	for i := 0; i < e.nVars; i++ {
		if e.vars[i].name == name {
			return e.vars[i].val, true
		}
	}
	return 0, false
}

func (e *Engine) setVar(name string, val int64) {
	for i := 0; i < e.nVars; i++ {
		if e.vars[i].name == name {
			e.vars[i].val = val
			return
		}
	}
	if e.nVars < maxVars {
		e.vars[e.nVars] = variable{name: name, val: val}
		e.nVars++
	}
}

// Eval evaluates a single arithmetic expression string with the engine's variables.
func (e *Engine) Eval(expr string) (int64, error) {
	p := exprParser{e: e, src: expr}
	val, err := p.parseAddSub()
	if err != nil {
		return 0, err
	}
	p.skipWS()
	if p.pos < len(p.src) {
		return 0, errors.New("unexpected trailing tokens in expression")
	}
	return val, nil
}

// Run executes a multi-line GoScript program.
func (e *Engine) Run(source string) error {
	lines := splitLines(source)
	return e.execBlock(lines, 0, len(lines))
}

func (e *Engine) execBlock(lines []string, start, end int) error {
	for i := start; i < end; i++ {
		e.steps++
		if e.steps > maxSteps {
			return errors.New("script exceeded step limit")
		}
		line := trimSpace(stripComment(lines[i]))
		if line == "" {
			continue
		}

		kw, rest := splitFirstWord(line)
		switch kw {
		case "let":
			eq := indexByte(rest, '=')
			if eq < 0 {
				return errors.New("let syntax: let <var> = <expr>")
			}
			name := trimSpace(rest[:eq])
			expr := trimSpace(rest[eq+1:])
			val, err := e.Eval(expr)
			if err != nil {
				return err
			}
			e.setVar(name, val)

		case "print":
			if err := e.execPrint(rest); err != nil {
				return err
			}

		case "sleep":
			val, err := e.Eval(rest)
			if err != nil {
				return err
			}
			if val > 0 {
				if val > 5000 {
					val = 5000
				}
				sched.SleepMs(uint64(val))
			}

		case "repeat":
			matchEnd, err := findMatchingEnd(lines, i, end)
			if err != nil {
				return err
			}
			count, err := e.Eval(rest)
			if err != nil {
				return err
			}
			for r := int64(0); r < count; r++ {
				if err := e.execBlock(lines, i+1, matchEnd); err != nil {
					return err
				}
			}
			i = matchEnd

		case "if":
			matchEnd, err := findMatchingEnd(lines, i, end)
			if err != nil {
				return err
			}
			cond, err := e.evalCond(rest)
			if err != nil {
				return err
			}
			if cond {
				if err := e.execBlock(lines, i+1, matchEnd); err != nil {
					return err
				}
			}
			i = matchEnd

		case "end":
			return errors.New("unexpected 'end'")

		default:
			return errors.New("unknown statement: " + kw)
		}
	}
	return nil
}

func (e *Engine) execPrint(rest string) error {
	args := splitPrintArgs(rest)
	for i, arg := range args {
		if i > 0 {
			kfmt.Print(" ")
		}
		a := trimSpace(arg)
		if len(a) >= 2 && a[0] == '"' && a[len(a)-1] == '"' {
			kfmt.Print(a[1 : len(a)-1])
		} else {
			val, err := e.Eval(a)
			if err != nil {
				return err
			}
			kfmt.Printf("%d", val)
		}
	}
	kfmt.Println("")
	return nil
}

func (e *Engine) evalCond(cond string) (bool, error) {
	ops := []string{"==", "!=", "<=", ">=", "<", ">"}
	for _, op := range ops {
		idx := indexSubstr(cond, op)
		if idx >= 0 {
			lhs, err := e.Eval(trimSpace(cond[:idx]))
			if err != nil {
				return false, err
			}
			rhs, err := e.Eval(trimSpace(cond[idx+len(op):]))
			if err != nil {
				return false, err
			}
			switch op {
			case "==":
				return lhs == rhs, nil
			case "!=":
				return lhs != rhs, nil
			case "<=":
				return lhs <= rhs, nil
			case ">=":
				return lhs >= rhs, nil
			case "<":
				return lhs < rhs, nil
			case ">":
				return lhs > rhs, nil
			}
		}
	}
	val, err := e.Eval(cond)
	return val != 0, err
}

func findMatchingEnd(lines []string, openIdx, limit int) (int, error) {
	depth := 1
	for i := openIdx + 1; i < limit; i++ {
		line := trimSpace(stripComment(lines[i]))
		kw, _ := splitFirstWord(line)
		if kw == "repeat" || kw == "if" {
			depth++
		} else if kw == "end" {
			depth--
			if depth == 0 {
				return i, nil
			}
		}
	}
	return -1, errors.New("missing matching 'end'")
}

// --- Recursive-Descent Arithmetic Expression Parser ---

type exprParser struct {
	e   *Engine
	src string
	pos int
}

func (p *exprParser) skipWS() {
	for p.pos < len(p.src) && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t') {
		p.pos++
	}
}

func (p *exprParser) parseAddSub() (int64, error) {
	left, err := p.parseMulDiv()
	if err != nil {
		return 0, err
	}
	for {
		p.skipWS()
		if p.pos >= len(p.src) {
			break
		}
		op := p.src[p.pos]
		if op != '+' && op != '-' {
			break
		}
		p.pos++
		right, err := p.parseMulDiv()
		if err != nil {
			return 0, err
		}
		if op == '+' {
			left += right
		} else {
			left -= right
		}
	}
	return left, nil
}

func (p *exprParser) parseMulDiv() (int64, error) {
	left, err := p.parseUnary()
	if err != nil {
		return 0, err
	}
	for {
		p.skipWS()
		if p.pos >= len(p.src) {
			break
		}
		op := p.src[p.pos]
		if op != '*' && op != '/' && op != '%' {
			break
		}
		p.pos++
		right, err := p.parseUnary()
		if err != nil {
			return 0, err
		}
		switch op {
		case '*':
			left *= right
		case '/':
			if right == 0 {
				return 0, errors.New("division by zero")
			}
			left /= right
		case '%':
			if right == 0 {
				return 0, errors.New("modulo by zero")
			}
			left %= right
		}
	}
	return left, nil
}

func (p *exprParser) parseUnary() (int64, error) {
	p.skipWS()
	if p.pos < len(p.src) && p.src[p.pos] == '-' {
		p.pos++
		v, err := p.parseUnary()
		return -v, err
	}
	if p.pos < len(p.src) && p.src[p.pos] == '+' {
		p.pos++
		return p.parseUnary()
	}
	return p.parsePrimary()
}

func (p *exprParser) parsePrimary() (int64, error) {
	p.skipWS()
	if p.pos >= len(p.src) {
		return 0, errors.New("unexpected end of expression")
	}
	c := p.src[p.pos]
	if c == '(' {
		p.pos++
		v, err := p.parseAddSub()
		if err != nil {
			return 0, err
		}
		p.skipWS()
		if p.pos >= len(p.src) || p.src[p.pos] != ')' {
			return 0, errors.New("missing closing ')'")
		}
		p.pos++
		return v, nil
	}
	if c >= '0' && c <= '9' {
		var val int64
		for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			val = val*10 + int64(p.src[p.pos]-'0')
			p.pos++
		}
		return val, nil
	}
	if isIdentStart(c) {
		start := p.pos
		for p.pos < len(p.src) && isIdentChar(p.src[p.pos]) {
			p.pos++
		}
		name := p.src[start:p.pos]
		v, ok := p.e.getVar(name)
		if !ok {
			return 0, errors.New("undefined variable: " + name)
		}
		return v, nil
	}
	return 0, errors.New("invalid token in expression")
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isIdentChar(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == '\n' {
			ln := s[start:i]
			if len(ln) > 0 && ln[len(ln)-1] == '\r' {
				ln = ln[:len(ln)-1]
			}
			out = append(out, ln)
			start = i + 1
		}
	}
	return out
}

func stripComment(s string) string {
	inStr := false
	for i := 0; i < len(s); i++ {
		if s[i] == '"' {
			inStr = !inStr
		} else if s[i] == '#' && !inStr {
			return s[:i]
		}
	}
	return s
}

func trimSpace(s string) string {
	lo := 0
	hi := len(s)
	for lo < hi && (s[lo] == ' ' || s[lo] == '\t' || s[lo] == '\r' || s[lo] == '\n') {
		lo++
	}
	for hi > lo && (s[hi-1] == ' ' || s[hi-1] == '\t' || s[hi-1] == '\r' || s[hi-1] == '\n') {
		hi--
	}
	return s[lo:hi]
}

func splitFirstWord(s string) (string, string) {
	i := 0
	for i < len(s) && s[i] != ' ' && s[i] != '\t' {
		i++
	}
	return s[:i], trimSpace(s[i:])
}

func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}

func indexSubstr(s, sub string) int {
	if len(sub) == 0 || len(sub) > len(s) {
		return -1
	}
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func splitPrintArgs(s string) []string {
	var out []string
	inStr := false
	start := 0
	for i := 0; i <= len(s); i++ {
		if i < len(s) && s[i] == '"' {
			inStr = !inStr
		}
		if i == len(s) || (s[i] == ',' && !inStr) {
			part := trimSpace(s[start:i])
			if part != "" {
				out = append(out, part)
			}
			start = i + 1
		}
	}
	return out
}
