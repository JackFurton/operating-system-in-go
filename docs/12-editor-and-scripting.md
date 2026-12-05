# Milestone 12: In-OS Text Editor and GoScript Interpreter

Milestone 12 rounds out GoOS v1.0.0 with an interactive file editor (`edit`) and a small scripting and expression engine (`run`, `calc`) stored on GoFS.

## Interactive editor (`pkg/shell/editor.go`)

`edit <file>` loads an existing GoFS file (or starts an empty buffer) and accepts plain lines plus colon commands (`:p` print numbered lines, `:d <n>` delete line, `:c` clear, `:w` save, `:wq` save and quit, `:q` quit). Because it uses the same `readLine()` path as the shell, it works identically over serial UART and the built-in GUI terminal.

## GoScript interpreter (`pkg/script/script.go`)

`pkg/script` implements a recursive-descent arithmetic parser (`+`, `-`, `*`, `/`, `%`, parentheses, unary signs, integer variables) and a line-oriented block interpreter supporting:
- `let <var> = <expr>`
- `print "text", <expr>`
- `repeat <expr>` ... `end` (nestable)
- `if <expr> <==|!=|<|<=|>|>=> <expr>` ... `end`
- `sleep <ms>`

On boot, GoOS seeds `/scripts/demo.gs` if it does not already exist. You can run it with `run /scripts/demo.gs`, evaluate quick expressions with `calc (10 + 5) * 3 - 7`, or write and run your own persistent scripts with `edit /scripts/my.gs`.
