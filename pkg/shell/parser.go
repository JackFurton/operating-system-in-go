package shell

import "errors"

type tokenKind uint8

const (
	tokWord tokenKind = iota
	tokPipe           // |
	tokSemi           // ;
	tokAnd            // &&
	tokRedirIn        // <
	tokRedirOut       // >
	tokRedirAppend    // >>
)

type token struct {
	kind tokenKind
	text string
}

type cmdSpec struct {
	args      []string
	inFile    string
	outFile   string
	appendOut bool
}

type pipelineSpec struct {
	cmds []cmdSpec
	cond string // "", ";", "&&"
}

func isVarChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

// expandVar parses $VAR, ${VAR}, or $? starting at s[pos] == '$' and returns (value, nextPos).
func expandVar(s string, pos int, getenv func(string) string) (string, int) {
	if pos+1 >= len(s) {
		return "$", pos + 1
	}
	next := s[pos+1]
	if next == '?' {
		return getenv("?"), pos + 2
	}
	if next == '{' {
		end := pos + 2
		for end < len(s) && s[end] != '}' {
			end++
		}
		if end < len(s) && s[end] == '}' {
			name := s[pos+2 : end]
			return getenv(name), end + 1
		}
		return "$", pos + 1
	}
	if !isVarChar(next) {
		return "$", pos + 1
	}
	end := pos + 1
	for end < len(s) && isVarChar(s[end]) {
		end++
	}
	return getenv(s[pos+1 : end]), end
}

// tokenize splits a command line into words and shell operators with quoting & $VAR expansion.
func tokenize(line string, getenv func(string) string) ([]token, error) {
	var toks []token
	i := 0
	n := len(line)

	for i < n {
		// Skip spaces/tabs.
		for i < n && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}

		c := line[i]
		// Unquoted '#' at start of token begins a comment.
		if c == '#' {
			break
		}

		// Operators.
		switch c {
		case '|':
			toks = append(toks, token{kind: tokPipe, text: "|"})
			i++
			continue
		case ';':
			toks = append(toks, token{kind: tokSemi, text: ";"})
			i++
			continue
		case '<':
			toks = append(toks, token{kind: tokRedirIn, text: "<"})
			i++
			continue
		case '>':
			if i+1 < n && line[i+1] == '>' {
				toks = append(toks, token{kind: tokRedirAppend, text: ">>"})
				i += 2
			} else {
				toks = append(toks, token{kind: tokRedirOut, text: ">"})
				i++
			}
			continue
		case '&':
			if i+1 < n && line[i+1] == '&' {
				toks = append(toks, token{kind: tokAnd, text: "&&"})
				i += 2
				continue
			}
		}

		// Word (may contain mixed unquoted, 'single', and "double" segments).
		var buf []byte
		for i < n {
			ch := line[i]
			if ch == ' ' || ch == '\t' || ch == '|' || ch == ';' || ch == '<' || ch == '>' {
				break
			}
			if ch == '&' && i+1 < n && line[i+1] == '&' {
				break
			}

			if ch == '\'' {
				i++
				for i < n && line[i] != '\'' {
					buf = append(buf, line[i])
					i++
				}
				if i >= n {
					return nil, errors.New("syntax error: unterminated single quote")
				}
				i++ // skip closing '
				continue
			}

			if ch == '"' {
				i++
				for i < n && line[i] != '"' {
					if line[i] == '\\' && i+1 < n {
						i++
						switch line[i] {
						case 'n':
							buf = append(buf, '\n')
						case 't':
							buf = append(buf, '\t')
						case '"', '\\', '$':
							buf = append(buf, line[i])
						default:
							buf = append(buf, '\\', line[i])
						}
						i++
						continue
					}
					if line[i] == '$' && getenv != nil {
						val, nextPos := expandVar(line, i, getenv)
						buf = append(buf, val...)
						i = nextPos
						continue
					}
					buf = append(buf, line[i])
					i++
				}
				if i >= n {
					return nil, errors.New("syntax error: unterminated double quote")
				}
				i++ // skip closing "
				continue
			}

			if ch == '\\' && i+1 < n {
				i++
				buf = append(buf, line[i])
				i++
				continue
			}

			if ch == '$' && getenv != nil {
				val, nextPos := expandVar(line, i, getenv)
				buf = append(buf, val...)
				i = nextPos
				continue
			}

			buf = append(buf, ch)
			i++
		}

		toks = append(toks, token{kind: tokWord, text: string(buf)})
	}
	return toks, nil
}

type rawChainItem struct {
	text string
	cond string // "", ";", "&&"
}

// splitChains splits a raw command line on unquoted ';' and '&&' so each chained
// pipeline expands $VAR / $? lazily after previous commands have executed.
func splitChains(line string) ([]rawChainItem, error) {
	var items []rawChainItem
	inSingle := false
	inDouble := false
	start := 0
	nextCond := ""

	for i := 0; i < len(line); i++ {
		c := line[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		if inDouble {
			if c == '\\' && i+1 < len(line) {
				i++
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		if c == '\\' && i+1 < len(line) {
			i++
			continue
		}
		if c == '\'' {
			inSingle = true
			continue
		}
		if c == '"' {
			inDouble = true
			continue
		}
		if c == '#' && (i == start || line[i-1] == ' ' || line[i-1] == '\t') {
			seg := trimWS(line[start:i])
			if seg != "" {
				items = append(items, rawChainItem{text: seg, cond: nextCond})
			} else if nextCond == "&&" {
				return nil, errors.New("syntax error: unexpected end of command after '&&'")
			}
			return items, nil
		}
		if c == ';' {
			seg := trimWS(line[start:i])
			if seg != "" {
				items = append(items, rawChainItem{text: seg, cond: nextCond})
			}
			nextCond = ";"
			start = i + 1
			continue
		}
		if c == '&' && i+1 < len(line) && line[i+1] == '&' {
			seg := trimWS(line[start:i])
			if seg == "" {
				return nil, errors.New("syntax error: unexpected '&&'")
			}
			items = append(items, rawChainItem{text: seg, cond: nextCond})
			nextCond = "&&"
			start = i + 2
			i++
			continue
		}
	}

	if inSingle {
		return nil, errors.New("syntax error: unterminated single quote")
	}
	if inDouble {
		return nil, errors.New("syntax error: unterminated double quote")
	}
	seg := trimWS(line[start:])
	if seg != "" {
		items = append(items, rawChainItem{text: seg, cond: nextCond})
	} else if nextCond == "&&" {
		return nil, errors.New("syntax error: unexpected end of command after '&&'")
	}
	return items, nil
}

// parseCommandLine parses a full command line into chained pipelines (; and &&).
func parseCommandLine(line string, getenv func(string) string) ([]pipelineSpec, error) {
	toks, err := tokenize(line, getenv)
	if err != nil {
		return nil, err
	}
	if len(toks) == 0 {
		return nil, nil
	}

	var result []pipelineSpec
	curPipe := pipelineSpec{}
	curCmd := cmdSpec{}

	flushCmd := func() error {
		if len(curCmd.args) == 0 && curCmd.inFile == "" && curCmd.outFile == "" {
			return nil
		}
		if len(curCmd.args) == 0 {
			return errors.New("syntax error: redirection without command")
		}
		curPipe.cmds = append(curPipe.cmds, curCmd)
		curCmd = cmdSpec{}
		return nil
	}

	for i := 0; i < len(toks); i++ {
		tk := toks[i]
		switch tk.kind {
		case tokWord:
			curCmd.args = append(curCmd.args, tk.text)

		case tokRedirIn:
			if i+1 >= len(toks) || toks[i+1].kind != tokWord {
				return nil, errors.New("syntax error: expected file after '<'")
			}
			i++
			curCmd.inFile = toks[i].text

		case tokRedirOut:
			if i+1 >= len(toks) || toks[i+1].kind != tokWord {
				return nil, errors.New("syntax error: expected file after '>'")
			}
			i++
			curCmd.outFile = toks[i].text
			curCmd.appendOut = false

		case tokRedirAppend:
			if i+1 >= len(toks) || toks[i+1].kind != tokWord {
				return nil, errors.New("syntax error: expected file after '>>'")
			}
			i++
			curCmd.outFile = toks[i].text
			curCmd.appendOut = true

		case tokPipe:
			if len(curCmd.args) == 0 {
				return nil, errors.New("syntax error: unexpected '|'")
			}
			if err := flushCmd(); err != nil {
				return nil, err
			}
			if i+1 >= len(toks) || toks[i+1].kind == tokPipe || toks[i+1].kind == tokSemi || toks[i+1].kind == tokAnd {
				return nil, errors.New("syntax error: expected command after '|'")
			}

		case tokSemi, tokAnd:
			if err := flushCmd(); err != nil {
				return nil, err
			}
			if len(curPipe.cmds) > 0 {
				result = append(result, curPipe)
			} else if tk.kind == tokAnd {
				return nil, errors.New("syntax error: unexpected '&&'")
			}
			cond := ";"
			if tk.kind == tokAnd {
				cond = "&&"
			}
			curPipe = pipelineSpec{cond: cond}
		}
	}

	if err := flushCmd(); err != nil {
		return nil, err
	}
	if len(curPipe.cmds) > 0 {
		result = append(result, curPipe)
	}
	return result, nil
}
