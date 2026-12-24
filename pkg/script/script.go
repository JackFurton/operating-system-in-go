// Package script implements GoScript v2, a compact typed scripting language
// and expression evaluator running natively inside GoOS on scripts stored in GoFS.
//
// Supported features:
//   - Types: 64-bit signed integers and strings (with "+" concatenation)
//   - Variables: let <name> = <expr>  (and reassignment <name> = <expr>)
//   - Output: print <expr>, ...
//   - Control flow: if / elif / else if / else / end, while <cond> ... end,
//     repeat <n> ... end, break, continue, sleep <ms>
//   - Operators: ||, &&, !, ==, !=, <, <=, >, >=, +, -, *, /, %, unary +/-
//   - Functions: fn name(a, b) ... return [expr] ... end (local scopes, recursion)
//   - Builtins: len, substr, str, int, argc, argv, readfile, writefile,
//     exists, uptime, httpget, dns
//   - Comments: # ...
package script

import (
	"errors"

	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/net"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
)

const (
	maxVarsPerFrame = 32
	maxFuncs        = 32
	maxParams       = 8
	maxCallDepth    = 32
	maxEvalDepth    = 48
	maxIfBranches   = 16
	maxStrLen       = 32768
	maxStepsNoInt   = 200000
)

// ErrInterrupted is returned when a script is interrupted (e.g. by Ctrl-C).
var ErrInterrupted = errors.New("interrupted")

// ValueKind identifies the runtime type of a GoScript Value.
type ValueKind uint8

const (
	ValInt ValueKind = iota
	ValStr
)

// Value is a GoScript runtime value (int64 or string).
type Value struct {
	Kind ValueKind
	Int  int64
	Str  string
}

// IntVal constructs an integer Value.
func IntVal(n int64) Value {
	return Value{Kind: ValInt, Int: n}
}

// StrVal constructs a string Value.
func StrVal(s string) Value {
	return Value{Kind: ValStr, Str: s}
}

// BoolVal constructs a boolean integer Value (1 or 0).
func BoolVal(b bool) Value {
	if b {
		return IntVal(1)
	}
	return IntVal(0)
}

// Truthy reports whether v evaluates to true in boolean/conditional contexts.
func (v Value) Truthy() bool {
	if v.Kind == ValStr {
		return len(v.Str) != 0
	}
	return v.Int != 0
}

// String renders v as a decimal integer or string.
func (v Value) String() string {
	if v.Kind == ValStr {
		return v.Str
	}
	return int64ToStr(v.Int)
}

type variable struct {
	name string
	val  Value
}

type scopeFrame struct {
	vars  [maxVarsPerFrame]variable
	nVars int
}

type funcDef struct {
	name      string
	params    [maxParams]string
	nParams   int
	bodyStart int
	bodyEnd   int
}

type execSignal uint8

const (
	sigNone execSignal = iota
	sigBreak
	sigContinue
	sigReturn
)

// Engine holds interpreter state for a GoScript execution.
// Pre-allocated parser and argument stacks ensure zero heap churn in tight loops
// (critical under TinyGo's bare-metal leaking allocator).
type Engine struct {
	frames      []scopeFrame
	callDepth   int
	evalDepth   int
	argDepth    int
	parsers     [maxEvalDepth]exprParser
	callArgs    [maxEvalDepth][maxParams]Value
	funcs       [maxFuncs]funcDef
	nFuncs      int
	lines       []string
	steps       int
	args        []string
	outFn       func(string)
	interruptFn func() bool
	resolveFn   func(string) string
}

// New creates a fresh GoScript v2 interpreter context.
func New() *Engine {
	return &Engine{
		frames: make([]scopeFrame, 1),
	}
}

// SetOutput routes print output to fn (nil falls back to kfmt.Print).
func (e *Engine) SetOutput(fn func(string)) {
	e.outFn = fn
}

// SetArgs sets script command-line arguments exposed via argc() and argv(i).
func (e *Engine) SetArgs(args []string) {
	e.args = args
}

// SetInterrupt registers a polling callback checked during execution and sleep.
func (e *Engine) SetInterrupt(fn func() bool) {
	e.interruptFn = fn
}

// SetPathResolver registers a path resolver (e.g. shell cwd resolution) for file builtins.
func (e *Engine) SetPathResolver(fn func(string) string) {
	e.resolveFn = fn
}

func (e *Engine) emit(s string) {
	if e.outFn != nil {
		e.outFn(s)
		return
	}
	kfmt.Print(s)
}

func (e *Engine) resolvePath(p string) string {
	if e.resolveFn != nil {
		return e.resolveFn(p)
	}
	return vfs.CleanPath(p)
}

func (e *Engine) isInterrupted() bool {
	return e.interruptFn != nil && e.interruptFn()
}

func (e *Engine) tickStep() error {
	e.steps++
	if e.interruptFn != nil {
		if e.steps&0x1F == 0 {
			if e.interruptFn() {
				return ErrInterrupted
			}
		}
		if e.steps&0xFF == 0 {
			sched.Yield()
			if e.interruptFn() {
				return ErrInterrupted
			}
		}
		return nil
	}
	if e.steps > maxStepsNoInt {
		return errors.New("script exceeded step limit")
	}
	return nil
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

func (e *Engine) ensureFrames() {
	if len(e.frames) == 0 {
		e.frames = make([]scopeFrame, 1)
	}
}

func (e *Engine) getVar(name string) (Value, bool) {
	e.ensureFrames()
	if e.callDepth > 0 {
		f := &e.frames[e.callDepth]
		for i := 0; i < f.nVars; i++ {
			if f.vars[i].name == name {
				return f.vars[i].val, true
			}
		}
	}
	g := &e.frames[0]
	for i := 0; i < g.nVars; i++ {
		if g.vars[i].name == name {
			return g.vars[i].val, true
		}
	}
	return Value{}, false
}

// setLocalVar binds or updates a variable in the current scope frame.
func (e *Engine) setLocalVar(name string, val Value) error {
	e.ensureFrames()
	f := &e.frames[e.callDepth]
	for i := 0; i < f.nVars; i++ {
		if f.vars[i].name == name {
			f.vars[i].val = val
			return nil
		}
	}
	if f.nVars >= maxVarsPerFrame {
		return errors.New("too many variables in scope")
	}
	f.vars[f.nVars] = variable{name: name, val: val}
	f.nVars++
	return nil
}

// assignVar updates an existing variable in local or global scope, or defines in current scope.
func (e *Engine) assignVar(name string, val Value) error {
	e.ensureFrames()
	if e.callDepth > 0 {
		f := &e.frames[e.callDepth]
		for i := 0; i < f.nVars; i++ {
			if f.vars[i].name == name {
				f.vars[i].val = val
				return nil
			}
		}
		g := &e.frames[0]
		for i := 0; i < g.nVars; i++ {
			if g.vars[i].name == name {
				g.vars[i].val = val
				return nil
			}
		}
	}
	return e.setLocalVar(name, val)
}

func (e *Engine) findFunc(name string) *funcDef {
	for i := 0; i < e.nFuncs; i++ {
		if e.funcs[i].name == name {
			return &e.funcs[i]
		}
	}
	return nil
}

// Eval evaluates a single expression string and returns its integer value.
// Backwards-compatible with GoScript v1 and shell `calc`.
func (e *Engine) Eval(expr string) (int64, error) {
	v, err := e.EvalValue(expr)
	if err != nil {
		return 0, err
	}
	if v.Kind == ValInt {
		return v.Int, nil
	}
	return parseInt64(v.Str)
}

// EvalValue evaluates a single GoScript v2 expression and returns a typed Value.
func (e *Engine) EvalValue(expr string) (Value, error) {
	if e.evalDepth >= maxEvalDepth {
		return Value{}, errors.New("expression evaluation depth exceeded")
	}
	p := &e.parsers[e.evalDepth]
	e.evalDepth++
	p.e = e
	p.src = expr
	p.pos = 0
	p.skipEval = false
	p.nestDepth = 0

	val, err := p.parseOr()
	if err == nil {
		p.skipWS()
		if p.pos < len(p.src) {
			err = errors.New("unexpected trailing tokens in expression")
		}
	}
	p.src = ""
	e.evalDepth--
	if err != nil {
		return Value{}, err
	}
	return val, nil
}

// Run executes a multi-line GoScript v2 program.
func (e *Engine) Run(source string) error {
	e.ensureFrames()
	e.lines = splitLines(source)
	e.nFuncs = 0
	e.callDepth = 0
	e.evalDepth = 0
	e.argDepth = 0
	e.steps = 0

	if err := e.collectFunctions(); err != nil {
		return err
	}
	_, _, err := e.execBlock(e.lines, 0, len(e.lines), false)
	return err
}

func (e *Engine) collectFunctions() error {
	for i := 0; i < len(e.lines); i++ {
		line := trimSpace(stripComment(e.lines[i]))
		if line == "" {
			continue
		}
		kw, rest := splitFirstWord(line)
		if kw != "fn" {
			continue
		}
		matchEnd, err := findMatchingEnd(e.lines, i, len(e.lines))
		if err != nil {
			return err
		}
		def, err := parseFnHeader(rest, i+1, matchEnd)
		if err != nil {
			return err
		}
		replaced := false
		for j := 0; j < e.nFuncs; j++ {
			if e.funcs[j].name == def.name {
				e.funcs[j] = def
				replaced = true
				break
			}
		}
		if !replaced {
			if e.nFuncs >= maxFuncs {
				return errors.New("too many function definitions")
			}
			e.funcs[e.nFuncs] = def
			e.nFuncs++
		}
		i = matchEnd
	}
	return nil
}

func parseFnHeader(rest string, bodyStart, bodyEnd int) (funcDef, error) {
	var def funcDef
	lp := indexByte(rest, '(')
	rp := lastIndexByte(rest, ')')
	if lp <= 0 || rp <= lp || trimSpace(rest[rp+1:]) != "" {
		return def, errors.New("fn syntax: fn <name>(<params...>)")
	}
	name := trimSpace(rest[:lp])
	if !isValidIdent(name) {
		return def, errors.New("invalid function name: " + name)
	}
	def.name = name
	def.bodyStart = bodyStart
	def.bodyEnd = bodyEnd

	paramStr := trimSpace(rest[lp+1 : rp])
	if paramStr != "" {
		pos := 0
		for pos < len(paramStr) {
			end := nextTopLevelComma(paramStr, pos)
			p := trimSpace(paramStr[pos:end])
			if p != "" {
				if def.nParams >= maxParams {
					return def, errors.New("too many function parameters")
				}
				if !isValidIdent(p) {
					return def, errors.New("invalid parameter name: " + p)
				}
				def.params[def.nParams] = p
				def.nParams++
			}
			pos = end + 1
		}
	}
	return def, nil
}

func (e *Engine) execBlock(lines []string, start, end int, inLoop bool) (execSignal, Value, error) {
	for i := start; i < end; i++ {
		if err := e.tickStep(); err != nil {
			return sigNone, Value{}, err
		}
		line := trimSpace(stripComment(lines[i]))
		if line == "" {
			continue
		}

		kw, rest := splitFirstWord(line)
		switch kw {
		case "let":
			eq := indexByte(rest, '=')
			if eq <= 0 {
				return sigNone, Value{}, errors.New("let syntax: let <var> = <expr>")
			}
			name := trimSpace(rest[:eq])
			if !isValidIdent(name) {
				return sigNone, Value{}, errors.New("invalid variable name: " + name)
			}
			expr := trimSpace(rest[eq+1:])
			val, err := e.EvalValue(expr)
			if err != nil {
				return sigNone, Value{}, err
			}
			if err := e.setLocalVar(name, val); err != nil {
				return sigNone, Value{}, err
			}

		case "print":
			if err := e.execPrint(rest); err != nil {
				return sigNone, Value{}, err
			}

		case "sleep":
			val, err := e.Eval(rest)
			if err != nil {
				return sigNone, Value{}, err
			}
			if val > 0 {
				if val > 60000 {
					val = 60000
				}
				rem := uint64(val)
				for rem > 0 {
					if e.isInterrupted() {
						return sigNone, Value{}, ErrInterrupted
					}
					chunk := uint64(10)
					if rem < chunk {
						chunk = rem
					}
					sched.SleepMs(chunk)
					rem -= chunk
				}
			}

		case "repeat":
			matchEnd, err := findMatchingEnd(lines, i, end)
			if err != nil {
				return sigNone, Value{}, err
			}
			count, err := e.Eval(rest)
			if err != nil {
				return sigNone, Value{}, err
			}
			for r := int64(0); r < count; r++ {
				if err := e.tickStep(); err != nil {
					return sigNone, Value{}, err
				}
				sig, retVal, err := e.execBlock(lines, i+1, matchEnd, true)
				if err != nil {
					return sigNone, Value{}, err
				}
				if sig == sigReturn {
					return sigReturn, retVal, nil
				}
				if sig == sigBreak {
					break
				}
			}
			i = matchEnd

		case "while":
			matchEnd, err := findMatchingEnd(lines, i, end)
			if err != nil {
				return sigNone, Value{}, err
			}
			for {
				if err := e.tickStep(); err != nil {
					return sigNone, Value{}, err
				}
				cond, err := e.EvalValue(rest)
				if err != nil {
					return sigNone, Value{}, err
				}
				if !cond.Truthy() {
					break
				}
				sig, retVal, err := e.execBlock(lines, i+1, matchEnd, true)
				if err != nil {
					return sigNone, Value{}, err
				}
				if sig == sigReturn {
					return sigReturn, retVal, nil
				}
				if sig == sigBreak {
					break
				}
			}
			i = matchEnd

		case "if":
			branches, nBr, matchEnd, err := findIfBranches(lines, i, end, rest)
			if err != nil {
				return sigNone, Value{}, err
			}
			for b := 0; b < nBr; b++ {
				br := branches[b]
				take := br.isElse
				if !take {
					cond, err := e.EvalValue(br.cond)
					if err != nil {
						return sigNone, Value{}, err
					}
					take = cond.Truthy()
				}
				if take {
					sig, retVal, err := e.execBlock(lines, br.start, br.end, inLoop)
					if err != nil {
						return sigNone, Value{}, err
					}
					if sig != sigNone {
						return sig, retVal, nil
					}
					break
				}
			}
			i = matchEnd

		case "fn":
			matchEnd, err := findMatchingEnd(lines, i, end)
			if err != nil {
				return sigNone, Value{}, err
			}
			i = matchEnd

		case "return":
			if e.callDepth == 0 {
				return sigNone, Value{}, errors.New("'return' outside function")
			}
			if rest == "" {
				return sigReturn, IntVal(0), nil
			}
			val, err := e.EvalValue(rest)
			if err != nil {
				return sigNone, Value{}, err
			}
			return sigReturn, val, nil

		case "break":
			if !inLoop {
				return sigNone, Value{}, errors.New("'break' outside loop")
			}
			return sigBreak, Value{}, nil

		case "continue":
			if !inLoop {
				return sigNone, Value{}, errors.New("'continue' outside loop")
			}
			return sigContinue, Value{}, nil

		case "else", "elif":
			return sigNone, Value{}, errors.New("unexpected '" + kw + "'")

		case "end":
			return sigNone, Value{}, errors.New("unexpected 'end'")

		default:
			// Support bare assignment: <ident> = <expr>
			if isValidIdent(kw) && len(rest) > 0 && rest[0] == '=' && (len(rest) == 1 || rest[1] != '=') {
				val, err := e.EvalValue(trimSpace(rest[1:]))
				if err != nil {
					return sigNone, Value{}, err
				}
				if err := e.assignVar(kw, val); err != nil {
					return sigNone, Value{}, err
				}
				continue
			}
			// Support bare assignment without spaces around '=': x=10
			if eq := findBareAssign(line); eq > 0 {
				name := trimSpace(line[:eq])
				if isValidIdent(name) {
					val, err := e.EvalValue(trimSpace(line[eq+1:]))
					if err != nil {
						return sigNone, Value{}, err
					}
					if err := e.assignVar(name, val); err != nil {
						return sigNone, Value{}, err
					}
					continue
				}
			}
			// Support bare function call statements: writefile(...), foo(...)
			if indexByte(line, '(') > 0 {
				if _, err := e.EvalValue(line); err != nil {
					return sigNone, Value{}, err
				}
				continue
			}
			return sigNone, Value{}, errors.New("unknown statement: " + kw)
		}
	}
	return sigNone, Value{}, nil
}

func (e *Engine) execPrint(rest string) error {
	if rest == "" {
		e.emit("\n")
		return nil
	}
	pos := 0
	argIdx := 0
	for pos < len(rest) {
		end := nextTopLevelComma(rest, pos)
		part := trimSpace(rest[pos:end])
		if part != "" {
			if argIdx > 0 {
				e.emit(" ")
			}
			val, err := e.EvalValue(part)
			if err != nil {
				return err
			}
			e.emit(val.String())
			argIdx++
		}
		pos = end + 1
	}
	e.emit("\n")
	return nil
}

type ifBranch struct {
	cond   string
	isElse bool
	start  int
	end    int
}

func findIfBranches(lines []string, openIdx, limit int, firstCond string) (branches [maxIfBranches]ifBranch, nBr int, matchEnd int, err error) {
	branches[0] = ifBranch{cond: firstCond, start: openIdx + 1}
	nBr = 1
	depth := 1
	sawElse := false

	for i := openIdx + 1; i < limit; i++ {
		line := trimSpace(stripComment(lines[i]))
		kw, rest := splitFirstWord(line)
		switch kw {
		case "if", "while", "repeat", "fn":
			depth++
		case "end":
			depth--
			if depth == 0 {
				branches[nBr-1].end = i
				return branches, nBr, i, nil
			}
		case "elif":
			if depth == 1 {
				if sawElse {
					return branches, 0, -1, errors.New("'elif' after 'else'")
				}
				if nBr >= maxIfBranches {
					return branches, 0, -1, errors.New("too many elif branches")
				}
				branches[nBr-1].end = i
				branches[nBr] = ifBranch{cond: rest, start: i + 1}
				nBr++
			}
		case "else":
			if depth == 1 {
				if sawElse {
					return branches, 0, -1, errors.New("duplicate 'else'")
				}
				if nBr >= maxIfBranches {
					return branches, 0, -1, errors.New("too many else branches")
				}
				branches[nBr-1].end = i
				subKW, subRest := splitFirstWord(rest)
				if subKW == "if" {
					branches[nBr] = ifBranch{cond: subRest, start: i + 1}
					nBr++
				} else if rest == "" {
					sawElse = true
					branches[nBr] = ifBranch{isElse: true, start: i + 1}
					nBr++
				} else {
					return branches, 0, -1, errors.New("invalid 'else' syntax")
				}
			}
		}
	}
	return branches, 0, -1, errors.New("missing matching 'end'")
}

func findMatchingEnd(lines []string, openIdx, limit int) (int, error) {
	depth := 1
	for i := openIdx + 1; i < limit; i++ {
		line := trimSpace(stripComment(lines[i]))
		kw, _ := splitFirstWord(line)
		if kw == "repeat" || kw == "if" || kw == "while" || kw == "fn" {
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

func (e *Engine) callFunction(name string, args *[maxParams]Value, nArgs int) (Value, error) {
	// Built-in functions first.
	switch name {
	case "len":
		if nArgs != 1 {
			return Value{}, errors.New("len() expects 1 argument")
		}
		return IntVal(int64(len(args[0].String()))), nil

	case "substr":
		if nArgs != 2 && nArgs != 3 {
			return Value{}, errors.New("substr() expects 2 or 3 arguments")
		}
		s := args[0].String()
		if args[1].Kind != ValInt {
			return Value{}, errors.New("substr() start must be int")
		}
		start := args[1].Int
		if start < 0 {
			start = 0
		}
		if start >= int64(len(s)) {
			return StrVal(""), nil
		}
		if nArgs == 2 {
			return StrVal(s[start:]), nil
		}
		if args[2].Kind != ValInt {
			return Value{}, errors.New("substr() length must be int")
		}
		n := args[2].Int
		if n <= 0 {
			return StrVal(""), nil
		}
		rem := int64(len(s)) - start
		if n > rem {
			n = rem
		}
		return StrVal(s[start : start+n]), nil

	case "str":
		if nArgs != 1 {
			return Value{}, errors.New("str() expects 1 argument")
		}
		return StrVal(args[0].String()), nil

	case "int":
		if nArgs != 1 {
			return Value{}, errors.New("int() expects 1 argument")
		}
		if args[0].Kind == ValInt {
			return args[0], nil
		}
		n, err := parseInt64(trimSpace(args[0].Str))
		if err != nil {
			return Value{}, err
		}
		return IntVal(n), nil

	case "argc":
		if nArgs != 0 {
			return Value{}, errors.New("argc() expects 0 arguments")
		}
		return IntVal(int64(len(e.args))), nil

	case "argv":
		if nArgs != 1 || args[0].Kind != ValInt {
			return Value{}, errors.New("argv() expects 1 int argument")
		}
		idx := int(args[0].Int)
		if idx < 0 || idx >= len(e.args) {
			return StrVal(""), nil
		}
		return StrVal(e.args[idx]), nil

	case "readfile":
		if nArgs != 1 {
			return Value{}, errors.New("readfile() expects 1 argument")
		}
		p := e.resolvePath(args[0].String())
		data, err := vfs.ReadFile(p)
		if err != nil {
			return Value{}, err
		}
		return StrVal(string(data)), nil

	case "writefile":
		if nArgs != 2 {
			return Value{}, errors.New("writefile() expects 2 arguments")
		}
		p := e.resolvePath(args[0].String())
		txt := args[1].String()
		if err := vfs.WriteFile(p, []byte(txt)); err != nil {
			return Value{}, err
		}
		return IntVal(int64(len(txt))), nil

	case "exists":
		if nArgs != 1 {
			return Value{}, errors.New("exists() expects 1 argument")
		}
		p := e.resolvePath(args[0].String())
		if _, err := vfs.Stat(p); err == nil {
			return IntVal(1), nil
		}
		return IntVal(0), nil

	case "uptime":
		if nArgs != 0 {
			return Value{}, errors.New("uptime() expects 0 arguments")
		}
		return IntVal(int64(timer.UptimeMs())), nil

	case "httpget":
		if nArgs != 1 {
			return Value{}, errors.New("httpget() expects 1 argument")
		}
		_, body, err := net.HTTPGet(args[0].String())
		if err != nil {
			return Value{}, err
		}
		return StrVal(string(body)), nil

	case "dns":
		if nArgs != 1 {
			return Value{}, errors.New("dns() expects 1 argument")
		}
		ip, err := net.ResolveDNS(args[0].String())
		if err != nil {
			return Value{}, err
		}
		return StrVal(net.FormatIPv4(ip)), nil
	}

	// User-defined function.
	fn := e.findFunc(name)
	if fn == nil {
		return Value{}, errors.New("undefined function: " + name)
	}
	if nArgs != fn.nParams {
		return Value{}, errors.New("wrong argument count for " + name)
	}
	if e.callDepth >= maxCallDepth {
		return Value{}, errors.New("max call depth exceeded")
	}

	e.callDepth++
	if e.callDepth >= len(e.frames) {
		e.frames = append(e.frames, scopeFrame{})
	}
	frame := &e.frames[e.callDepth]
	frame.nVars = 0
	for i := 0; i < fn.nParams; i++ {
		frame.vars[i] = variable{name: fn.params[i], val: args[i]}
	}
	frame.nVars = fn.nParams

	sig, retVal, err := e.execBlock(e.lines, fn.bodyStart, fn.bodyEnd, false)

	for i := 0; i < frame.nVars; i++ {
		frame.vars[i] = variable{}
	}
	frame.nVars = 0
	e.callDepth--

	if err != nil {
		return Value{}, err
	}
	if sig == sigReturn {
		return retVal, nil
	}
	return IntVal(0), nil
}

// --- Recursive-Descent Expression Parser ---

type exprParser struct {
	e         *Engine
	src       string
	pos       int
	skipEval  bool
	nestDepth int
}

func (p *exprParser) skipWS() {
	for p.pos < len(p.src) && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t') {
		p.pos++
	}
}

func (p *exprParser) peekStr(s string) bool {
	return p.pos+len(s) <= len(p.src) && p.src[p.pos:p.pos+len(s)] == s
}

func (p *exprParser) parseOr() (Value, error) {
	left, err := p.parseAnd()
	if err != nil {
		return Value{}, err
	}
	for {
		p.skipWS()
		if !p.peekStr("||") {
			break
		}
		p.pos += 2
		prevSkip := p.skipEval
		if !prevSkip && left.Truthy() {
			p.skipEval = true
		}
		right, err := p.parseAnd()
		p.skipEval = prevSkip
		if err != nil {
			return Value{}, err
		}
		if !p.skipEval {
			left = BoolVal(left.Truthy() || right.Truthy())
		}
	}
	return left, nil
}

func (p *exprParser) parseAnd() (Value, error) {
	left, err := p.parseEquality()
	if err != nil {
		return Value{}, err
	}
	for {
		p.skipWS()
		if !p.peekStr("&&") {
			break
		}
		p.pos += 2
		prevSkip := p.skipEval
		if !prevSkip && !left.Truthy() {
			p.skipEval = true
		}
		right, err := p.parseEquality()
		p.skipEval = prevSkip
		if err != nil {
			return Value{}, err
		}
		if !p.skipEval {
			left = BoolVal(left.Truthy() && right.Truthy())
		}
	}
	return left, nil
}

func (p *exprParser) parseEquality() (Value, error) {
	left, err := p.parseRelational()
	if err != nil {
		return Value{}, err
	}
	for {
		p.skipWS()
		var op string
		if p.peekStr("==") {
			op = "=="
			p.pos += 2
		} else if p.peekStr("!=") {
			op = "!="
			p.pos += 2
		} else {
			break
		}
		right, err := p.parseRelational()
		if err != nil {
			return Value{}, err
		}
		if p.skipEval {
			continue
		}
		var eq bool
		if left.Kind == right.Kind {
			if left.Kind == ValInt {
				eq = left.Int == right.Int
			} else {
				eq = left.Str == right.Str
			}
		}
		if op == "==" {
			left = BoolVal(eq)
		} else {
			left = BoolVal(!eq)
		}
	}
	return left, nil
}

func (p *exprParser) parseRelational() (Value, error) {
	left, err := p.parseAddSub()
	if err != nil {
		return Value{}, err
	}
	for {
		p.skipWS()
		var op string
		switch {
		case p.peekStr("<="):
			op = "<="
			p.pos += 2
		case p.peekStr(">="):
			op = ">="
			p.pos += 2
		case p.pos < len(p.src) && p.src[p.pos] == '<':
			op = "<"
			p.pos++
		case p.pos < len(p.src) && p.src[p.pos] == '>':
			op = ">"
			p.pos++
		default:
			return left, nil
		}
		right, err := p.parseAddSub()
		if err != nil {
			return Value{}, err
		}
		if p.skipEval {
			continue
		}
		if left.Kind == ValInt && right.Kind == ValInt {
			switch op {
			case "<":
				left = BoolVal(left.Int < right.Int)
			case "<=":
				left = BoolVal(left.Int <= right.Int)
			case ">":
				left = BoolVal(left.Int > right.Int)
			case ">=":
				left = BoolVal(left.Int >= right.Int)
			}
		} else if left.Kind == ValStr && right.Kind == ValStr {
			switch op {
			case "<":
				left = BoolVal(left.Str < right.Str)
			case "<=":
				left = BoolVal(left.Str <= right.Str)
			case ">":
				left = BoolVal(left.Str > right.Str)
			case ">=":
				left = BoolVal(left.Str >= right.Str)
			}
		} else {
			return Value{}, errors.New("cannot compare int and string with " + op)
		}
	}
}

func (p *exprParser) parseAddSub() (Value, error) {
	left, err := p.parseMulDiv()
	if err != nil {
		return Value{}, err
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
			return Value{}, err
		}
		if p.skipEval {
			continue
		}
		if op == '+' {
			if left.Kind == ValStr || right.Kind == ValStr {
				ls := left.String()
				rs := right.String()
				if len(ls)+len(rs) > maxStrLen {
					return Value{}, errors.New("string length limit exceeded")
				}
				left = StrVal(ls + rs)
			} else {
				left = IntVal(left.Int + right.Int)
			}
		} else {
			if left.Kind != ValInt || right.Kind != ValInt {
				return Value{}, errors.New("'-' requires integer operands")
			}
			left = IntVal(left.Int - right.Int)
		}
	}
	return left, nil
}

func (p *exprParser) parseMulDiv() (Value, error) {
	left, err := p.parseUnary()
	if err != nil {
		return Value{}, err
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
			return Value{}, err
		}
		if p.skipEval {
			continue
		}
		if left.Kind != ValInt || right.Kind != ValInt {
			return Value{}, errors.New("arithmetic operator requires integer operands")
		}
		switch op {
		case '*':
			left = IntVal(left.Int * right.Int)
		case '/':
			if right.Int == 0 {
				return Value{}, errors.New("division by zero")
			}
			left = IntVal(left.Int / right.Int)
		case '%':
			if right.Int == 0 {
				return Value{}, errors.New("modulo by zero")
			}
			left = IntVal(left.Int % right.Int)
		}
	}
	return left, nil
}

func (p *exprParser) parseUnary() (Value, error) {
	p.skipWS()
	if p.pos < len(p.src) {
		switch p.src[p.pos] {
		case '!':
			if p.nestDepth >= maxEvalDepth {
				return Value{}, errors.New("expression nesting depth exceeded")
			}
			p.pos++
			p.nestDepth++
			v, err := p.parseUnary()
			p.nestDepth--
			if err != nil {
				return Value{}, err
			}
			if p.skipEval {
				return IntVal(0), nil
			}
			return BoolVal(!v.Truthy()), nil
		case '-':
			if p.nestDepth >= maxEvalDepth {
				return Value{}, errors.New("expression nesting depth exceeded")
			}
			p.pos++
			p.nestDepth++
			v, err := p.parseUnary()
			p.nestDepth--
			if err != nil {
				return Value{}, err
			}
			if p.skipEval {
				return IntVal(0), nil
			}
			if v.Kind != ValInt {
				return Value{}, errors.New("unary '-' requires integer")
			}
			return IntVal(-v.Int), nil
		case '+':
			if p.nestDepth >= maxEvalDepth {
				return Value{}, errors.New("expression nesting depth exceeded")
			}
			p.pos++
			p.nestDepth++
			v, err := p.parseUnary()
			p.nestDepth--
			if err != nil {
				return Value{}, err
			}
			if p.skipEval {
				return IntVal(0), nil
			}
			if v.Kind != ValInt {
				return Value{}, errors.New("unary '+' requires integer")
			}
			return v, nil
		}
	}
	return p.parsePrimary()
}

func (p *exprParser) parsePrimary() (Value, error) {
	p.skipWS()
	if p.pos >= len(p.src) {
		return Value{}, errors.New("unexpected end of expression")
	}
	c := p.src[p.pos]

	if c == '(' {
		if p.nestDepth >= maxEvalDepth {
			return Value{}, errors.New("expression nesting depth exceeded")
		}
		p.pos++
		p.nestDepth++
		v, err := p.parseOr()
		p.nestDepth--
		if err != nil {
			return Value{}, err
		}
		p.skipWS()
		if p.pos >= len(p.src) || p.src[p.pos] != ')' {
			return Value{}, errors.New("missing closing ')'")
		}
		p.pos++
		return v, nil
	}

	if c == '"' {
		return p.parseString()
	}

	if c >= '0' && c <= '9' {
		var val int64
		for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			val = val*10 + int64(p.src[p.pos]-'0')
			p.pos++
		}
		return IntVal(val), nil
	}

	if isIdentStart(c) {
		start := p.pos
		for p.pos < len(p.src) && isIdentChar(p.src[p.pos]) {
			p.pos++
		}
		name := p.src[start:p.pos]

		p.skipWS()
		if p.pos < len(p.src) && p.src[p.pos] == '(' {
			return p.parseCall(name)
		}

		if p.skipEval {
			return IntVal(0), nil
		}
		if v, ok := p.e.getVar(name); ok {
			return v, nil
		}
		if name == "true" {
			return IntVal(1), nil
		}
		if name == "false" {
			return IntVal(0), nil
		}
		return Value{}, errors.New("undefined variable: " + name)
	}

	return Value{}, errors.New("invalid token in expression")
}

func (p *exprParser) parseCall(name string) (Value, error) {
	p.pos++ // skip '('
	if p.e.argDepth >= maxEvalDepth {
		return Value{}, errors.New("max call depth exceeded")
	}
	argBuf := &p.e.callArgs[p.e.argDepth]
	p.e.argDepth++
	nArgs := 0

	p.skipWS()
	if p.pos < len(p.src) && p.src[p.pos] == ')' {
		p.pos++
	} else {
		for {
			if nArgs >= maxParams {
				p.e.argDepth--
				return Value{}, errors.New("too many arguments in call to " + name)
			}
			argVal, err := p.parseOr()
			if err != nil {
				p.e.argDepth--
				return Value{}, err
			}
			argBuf[nArgs] = argVal
			nArgs++
			p.skipWS()
			if p.pos < len(p.src) && p.src[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.pos >= len(p.src) || p.src[p.pos] != ')' {
				p.e.argDepth--
				return Value{}, errors.New("missing ')' in call to " + name)
			}
			p.pos++
			break
		}
	}

	var res Value
	var err error
	if !p.skipEval {
		res, err = p.e.callFunction(name, argBuf, nArgs)
	} else {
		res = IntVal(0)
	}
	for i := 0; i < nArgs; i++ {
		argBuf[i] = Value{}
	}
	p.e.argDepth--
	return res, err
}

func (p *exprParser) parseString() (Value, error) {
	p.pos++ // skip opening '"'
	start := p.pos
	hasEsc := false
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c == '"' {
			raw := p.src[start:p.pos]
			p.pos++
			if !hasEsc {
				return StrVal(raw), nil
			}
			return StrVal(unescapeString(raw)), nil
		}
		if c == '\\' && p.pos+1 < len(p.src) {
			hasEsc = true
			p.pos += 2
			continue
		}
		p.pos++
	}
	return Value{}, errors.New("unterminated string literal")
}

func unescapeString(raw string) string {
	buf := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) {
			i++
			switch raw[i] {
			case 'n':
				buf = append(buf, '\n')
			case 't':
				buf = append(buf, '\t')
			case 'r':
				buf = append(buf, '\r')
			case '"':
				buf = append(buf, '"')
			case '\\':
				buf = append(buf, '\\')
			default:
				buf = append(buf, '\\', raw[i])
			}
			continue
		}
		buf = append(buf, raw[i])
	}
	return string(buf)
}

// --- Zero-bloat string & integer helpers ---

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isIdentChar(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

func isValidIdent(s string) bool {
	if len(s) == 0 || !isIdentStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isIdentChar(s[i]) {
			return false
		}
	}
	return true
}

func int64ToStr(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	var u uint64
	if neg {
		u = uint64(-(v + 1)) + 1
	} else {
		u = uint64(v)
	}
	var buf [24]byte
	i := len(buf)
	for u > 0 {
		i--
		buf[i] = byte('0' + u%10)
		u /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func parseInt64(s string) (int64, error) {
	s = trimSpace(s)
	if len(s) == 0 {
		return 0, errors.New("invalid integer: empty string")
	}
	neg := false
	i := 0
	if s[0] == '-' {
		neg = true
		i = 1
	} else if s[0] == '+' {
		i = 1
	}
	if i >= len(s) {
		return 0, errors.New("invalid integer: " + s)
	}
	var val int64
	for ; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, errors.New("invalid integer: " + s)
		}
		val = val*10 + int64(c-'0')
	}
	if neg {
		val = -val
	}
	return val, nil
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
		if inStr {
			if s[i] == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if s[i] == '"' {
				inStr = false
			}
			continue
		}
		if s[i] == '"' {
			inStr = true
		} else if s[i] == '#' {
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

func lastIndexByte(s string, b byte) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == b {
			return i
		}
	}
	return -1
}

// findBareAssign finds a top-level '=' (not ==, !=, <=, >=) in s.
func findBareAssign(s string) int {
	inStr := false
	paren := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '=':
			if paren == 0 {
				prev := byte(0)
				if i > 0 {
					prev = s[i-1]
				}
				next := byte(0)
				if i+1 < len(s) {
					next = s[i+1]
				}
				if prev != '=' && prev != '!' && prev != '<' && prev != '>' && next != '=' {
					return i
				}
			}
		}
	}
	return -1
}

// nextTopLevelComma returns the index of the next comma at paren depth 0 outside
// string literals starting at pos, or len(s) if none.
func nextTopLevelComma(s string, pos int) int {
	inStr := false
	paren := 0
	for i := pos; i < len(s); i++ {
		c := s[i]
		if inStr {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case ',':
			if paren == 0 {
				return i
			}
		}
	}
	return len(s)
}
