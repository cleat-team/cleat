package plugindeps

// Span is a half-open byte range [Start, End) of the original source.
type Span struct{ Start, End int }

// TSCodeOnly returns src with every comment and string literal blanked to spaces (newlines kept), so offsets
// are preserved. A template literal is blanked whole, ${} holes included. Regex literals are not modelled: a
// stated limit.
func TSCodeOnly(src []byte) []byte {
	code, _ := tsLex(src)
	return code
}

// TSStringSpans returns the content range (quotes excluded) of every '...', "..." and `...` literal in src, in
// source order. A template's span is its whole content, ${} holes included, and a string nested inside a hole
// is NOT reported separately. Comments are skipped, so a path inside a comment is never returned. Regex
// literals are not modelled (the same stated limit as TSCodeOnly).
func TSStringSpans(src []byte) []Span {
	_, spans := tsLex(src)
	return spans
}

// tsLex is the one lexer behind TSCodeOnly and TSStringSpans, so the two can never disagree about where a
// string starts.
func tsLex(src []byte) (code []byte, strs []Span) {
	code = make([]byte, len(src))
	copy(code, src)
	blank := func(from, to int) {
		for k := from; k < to && k < len(code); k++ {
			if code[k] != '\n' {
				code[k] = ' '
			}
		}
	}
	i := 0
	for i < len(src) {
		c := src[i]
		switch {
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			j := i
			for j < len(src) && src[j] != '\n' {
				j++
			}
			blank(i, j)
			i = j
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			j := i + 2
			for j+1 < len(src) && !(src[j] == '*' && src[j+1] == '/') {
				j++
			}
			j += 2
			if j > len(src) {
				j = len(src)
			}
			blank(i, j)
			i = j
		case c == '\'' || c == '"':
			j := i + 1
			for j < len(src) && src[j] != c && src[j] != '\n' {
				if src[j] == '\\' {
					j++
				}
				j++
			}
			if j > len(src) {
				j = len(src)
			}
			end := j
			if j < len(src) && src[j] == c {
				j++
			}
			strs = append(strs, Span{i + 1, end})
			blank(i, j)
			i = j
		case c == '`':
			j := lexTemplate(src, i+1)
			end := j - 1
			if end < i+1 {
				end = i + 1
			}
			if end > len(src) {
				end = len(src)
			}
			strs = append(strs, Span{i + 1, end})
			blank(i, j)
			i = j
		default:
			i++
		}
	}
	return code, strs
}

// lexTemplate returns the index just past the closing backtick of the template whose content starts at i. A
// ${ hole is skipped by brace depth, with nested strings, comments and templates stepped over, so that
// `${ "`" }` does not end early.
func lexTemplate(src []byte, i int) int {
	for i < len(src) {
		switch src[i] {
		case '\\':
			i += 2
		case '`':
			return i + 1
		case '$':
			if i+1 < len(src) && src[i+1] == '{' {
				i = skipHole(src, i+2)
			} else {
				i++
			}
		default:
			i++
		}
	}
	return len(src)
}

// skipHole returns the index just past the `}` closing a template hole whose content starts at i.
func skipHole(src []byte, i int) int {
	depth := 1
	for i < len(src) {
		switch c := src[i]; {
		case c == '{':
			depth++
			i++
		case c == '}':
			depth--
			i++
			if depth == 0 {
				return i
			}
		case c == '\'' || c == '"':
			i++
			for i < len(src) && src[i] != c && src[i] != '\n' {
				if src[i] == '\\' {
					i++
				}
				i++
			}
			i++
		case c == '`':
			i = lexTemplate(src, i+1)
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			i += 2
			for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i += 2
		default:
			i++
		}
	}
	return len(src)
}
