// This file provides a PyYAML-compatible emitter for the fixed YAML recipe
// header produced by YamlIntegration._render_yaml (Python calls
// yaml.safe_dump(header, sort_keys=False, allow_unicode=True,
// default_flow_style=False).strip()).
//
// yaml.v3 diverges from PyYAML on three axes that matter for release-zip
// parity (block-sequence indentation, empty-string quoting, and 80-column
// plain-scalar folding), so the header — whose structure is fixed except for
// title and description — is hand-rendered here. The fixed lines are emitted
// verbatim; only the title and description values go through a faithful port
// of PyYAML's scalar analysis/emitter (analyze_scalar, choose_scalar_style,
// write_plain / write_single_quoted / write_double_quoted, write_indent).
package integrations

import (
	"regexp"
	"strings"
)

// renderYamlHeader reproduces safe_dump(_build_yaml_header(title, description),
// sort_keys=False, allow_unicode=True, default_flow_style=False).strip().
func renderYamlHeader(title, description string) string {
	var sb strings.Builder
	sb.WriteString("version: 1.0.0\n")
	sb.WriteString(emitTopMappingValue("title", title))
	sb.WriteByte('\n')
	sb.WriteString(emitTopMappingValue("description", description))
	sb.WriteByte('\n')
	sb.WriteString("author:\n")
	sb.WriteString("  contact: spec-kit\n")
	sb.WriteString("parameters:\n")
	sb.WriteString("- key: args\n")
	sb.WriteString("  input_type: string\n")
	sb.WriteString("  requirement: optional\n")
	sb.WriteString("  default: ''\n")
	sb.WriteString("  description: User input passed to the command.\n")
	sb.WriteString("extensions:\n")
	sb.WriteString("- type: builtin\n")
	sb.WriteString("  name: developer\n")
	sb.WriteString("activities:\n")
	sb.WriteString("- Spec-Driven Development")
	return sb.String()
}

// scalar styles
const (
	stylePlain = iota
	styleSingle
	styleDouble
)

// emitTopMappingValue emits a single top-level block-mapping entry
// “key: value“ exactly as PyYAML would (indent=2 continuation, best_width=80,
// allow_unicode=True).
func emitTopMappingValue(key, value string) string {
	e := &pyEmitter{bestWidth: 80, indent: 2, allowUnicode: true}
	// Emit the (plain, simple) key at column 0.
	e.b.WriteString(key)
	e.column = len([]rune(key))
	e.whitespace = false
	e.indention = false
	// The ':' value indicator (need_whitespace=False).
	e.writeIndicator(":", false, false, false)

	switch chooseScalarStyle(value, e.allowUnicode) {
	case stylePlain:
		e.writePlain(value)
	case styleSingle:
		e.writeSingleQuoted(value)
	default:
		e.writeDoubleQuoted(value)
	}
	return e.b.String()
}

// pyEmitter is a minimal port of yaml.emitter.Emitter state relevant to
// emitting a single scalar value.
type pyEmitter struct {
	b            strings.Builder
	column       int
	whitespace   bool
	indention    bool
	bestWidth    int
	indent       int
	allowUnicode bool
}

func isYAMLBreak(r rune) bool { return r == '\n' } // \x85/ /  unused here

// writeIndicator ports Emitter.write_indicator.
func (e *pyEmitter) writeIndicator(indicator string, needWhitespace, whitespace, indention bool) {
	var data string
	if e.whitespace || !needWhitespace {
		data = indicator
	} else {
		data = " " + indicator
	}
	e.whitespace = whitespace
	e.indention = e.indention && indention
	e.column += len([]rune(data))
	e.b.WriteString(data)
}

// writeLineBreak ports Emitter.write_line_break.
func (e *pyEmitter) writeLineBreak() {
	e.whitespace = true
	e.indention = true
	e.column = 0
	e.b.WriteByte('\n')
}

// writeIndent ports Emitter.write_indent.
func (e *pyEmitter) writeIndent() {
	indent := e.indent
	if !e.indention || e.column > indent || (e.column == indent && !e.whitespace) {
		e.writeLineBreak()
	}
	if e.column < indent {
		e.whitespace = true
		e.b.WriteString(strings.Repeat(" ", indent-e.column))
		e.column = indent
	}
}

// writePlain ports Emitter.write_plain (split=True).
func (e *pyEmitter) writePlain(text string) {
	if text == "" {
		return
	}
	if !e.whitespace {
		e.b.WriteByte(' ')
		e.column++
	}
	e.whitespace = false
	e.indention = false
	r := []rune(text)
	n := len(r)
	spaces := false
	breaks := false
	start := 0
	for end := 0; end <= n; end++ {
		has := end < n
		var ch rune
		if has {
			ch = r[end]
		}
		if spaces {
			if !has || ch != ' ' {
				if start+1 == end && e.column > e.bestWidth {
					e.writeIndent()
					e.whitespace = false
					e.indention = false
				} else {
					data := string(r[start:end])
					e.column += end - start
					e.b.WriteString(data)
				}
				start = end
			}
		} else if breaks {
			if !has || !isYAMLBreak(ch) {
				for range r[start:end] {
					e.writeLineBreak()
				}
				e.writeIndent()
				e.whitespace = false
				e.indention = false
				start = end
			}
		} else {
			if !has || ch == ' ' || isYAMLBreak(ch) {
				data := string(r[start:end])
				e.column += end - start
				e.b.WriteString(data)
				start = end
			}
		}
		if has {
			spaces = ch == ' '
			breaks = isYAMLBreak(ch)
		}
	}
}

// writeSingleQuoted ports Emitter.write_single_quoted (split=True).
func (e *pyEmitter) writeSingleQuoted(text string) {
	e.writeIndicator("'", true, false, false)
	r := []rune(text)
	n := len(r)
	spaces := false
	breaks := false
	start := 0
	for end := 0; end <= n; end++ {
		has := end < n
		var ch rune
		if has {
			ch = r[end]
		}
		if spaces {
			if !has || ch != ' ' {
				if start+1 == end && e.column > e.bestWidth && start != 0 && end != n {
					e.writeIndent()
				} else {
					data := string(r[start:end])
					e.column += end - start
					e.b.WriteString(data)
				}
				start = end
			}
		} else if breaks {
			if !has || !isYAMLBreak(ch) {
				for range r[start:end] {
					e.writeLineBreak()
				}
				e.writeIndent()
				start = end
			}
		} else {
			if !has || ch == ' ' || isYAMLBreak(ch) || ch == '\'' {
				if start < end {
					data := string(r[start:end])
					e.column += end - start
					e.b.WriteString(data)
					start = end
				}
			}
		}
		if has && ch == '\'' {
			e.b.WriteString("''")
			e.column += 2
			start = end + 1
		}
		if has {
			spaces = ch == ' '
			breaks = isYAMLBreak(ch)
		}
	}
	e.writeIndicator("'", false, false, false)
}

// escapeReplacements ports Emitter.ESCAPE_REPLACEMENTS.
var escapeReplacements = map[rune]string{
	'\x00': "0", '\x07': "a", '\x08': "b", '\t': "t", '\n': "n",
	'\x0b': "v", '\x0c': "f", '\r': "r", '\x1b': "e", '"': "\"",
	'\\': "\\", '\x85': "N", '\xa0': "_", ' ': "L", ' ': "P",
}

// writeDoubleQuoted ports Emitter.write_double_quoted (split=True).
func (e *pyEmitter) writeDoubleQuoted(text string) {
	e.writeIndicator("\"", true, false, false)
	r := []rune(text)
	n := len(r)
	start := 0
	for end := 0; end <= n; end++ {
		has := end < n
		var ch rune
		if has {
			ch = r[end]
		}
		if !has || isDoubleQuoteBreak(ch, e.allowUnicode) {
			if start < end {
				data := string(r[start:end])
				e.column += end - start
				e.b.WriteString(data)
				start = end
			}
			if has {
				var data string
				if rep, ok := escapeReplacements[ch]; ok {
					data = "\\" + rep
				} else if ch <= '\xFF' {
					data = escapeHex("\\x", int(ch), 2)
				} else if ch <= '￿' {
					data = escapeHex("\\u", int(ch), 4)
				} else {
					data = escapeHex("\\U", int(ch), 8)
				}
				e.column += len([]rune(data))
				e.b.WriteString(data)
				start = end + 1
			}
		}
		if 0 < end && end < n-1 && (ch == ' ' || start >= end) &&
			e.column+(end-start) > e.bestWidth {
			data := string(r[start:end]) + "\\"
			if start < end {
				start = end
			}
			e.column += len([]rune(data))
			e.b.WriteString(data)
			e.writeIndent()
			e.whitespace = false
			e.indention = false
			if r[start] == ' ' {
				e.b.WriteString("\\")
				e.column++
			}
		}
	}
	e.writeIndicator("\"", false, false, false)
}

func isDoubleQuoteBreak(ch rune, allowUnicode bool) bool {
	if ch == '"' || ch == '\\' || ch == '\x85' || ch == ' ' ||
		ch == ' ' || ch == '\uFEFF' {
		return true
	}
	if ch >= '\x20' && ch <= '\x7E' {
		return false
	}
	if allowUnicode && ((ch >= '\xA0' && ch <= '퟿') || (ch >= '' && ch <= '�')) {
		return false
	}
	return true
}

func escapeHex(prefix string, code, width int) string {
	const hex = "0123456789ABCDEF"
	buf := make([]byte, width)
	for i := width - 1; i >= 0; i-- {
		buf[i] = hex[code&0xF]
		code >>= 4
	}
	return prefix + string(buf)
}

// chooseScalarStyle ports Emitter.choose_scalar_style for the safe_dump case
// (style=None, canonical=False) in a non-simple-key, block (flow_level=0)
// context.
func chooseScalarStyle(value string, allowUnicode bool) int {
	a := analyzeScalar(value, allowUnicode)
	implicit0 := plainResolvesToStr(value)
	if implicit0 {
		if a.allowBlockPlain {
			return stylePlain
		}
	}
	if a.allowSingleQuoted {
		return styleSingle
	}
	return styleDouble
}

type scalarAnalysis struct {
	empty             bool
	multiline         bool
	allowBlockPlain   bool
	allowSingleQuoted bool
}

// analyzeScalar ports Emitter.analyze_scalar (only the flags used by
// chooseScalarStyle for a block, non-simple-key context are retained).
func analyzeScalar(scalar string, allowUnicode bool) scalarAnalysis {
	if scalar == "" {
		return scalarAnalysis{empty: true, multiline: false, allowBlockPlain: true, allowSingleQuoted: true}
	}

	blockIndicators := false
	lineBreaks := false
	specialCharacters := false

	leadingSpace := false
	leadingBreak := false
	trailingSpace := false
	trailingBreak := false
	breakSpace := false
	spaceBreak := false

	if strings.HasPrefix(scalar, "---") || strings.HasPrefix(scalar, "...") {
		blockIndicators = true
	}

	r := []rune(scalar)
	n := len(r)
	precededByWhitespace := true
	followedByWhitespace := n == 1 || isWSorNull(r[1])
	previousSpace := false
	previousBreak := false

	for index := 0; index < n; index++ {
		ch := r[index]

		if index == 0 {
			if strings.ContainsRune("#,[]{}&*!|>'\"%@`", ch) {
				blockIndicators = true
			}
			if ch == '?' || ch == ':' {
				if followedByWhitespace {
					blockIndicators = true
				}
			}
			if ch == '-' && followedByWhitespace {
				blockIndicators = true
			}
		} else {
			if ch == ':' {
				if followedByWhitespace {
					blockIndicators = true
				}
			}
			if ch == '#' && precededByWhitespace {
				blockIndicators = true
			}
		}

		if isYAMLBreak(ch) {
			lineBreaks = true
		}
		if !(ch == '\n' || (ch >= '\x20' && ch <= '\x7E')) {
			if (ch == '\x85' || (ch >= '\xA0' && ch <= '퟿') ||
				(ch >= '' && ch <= '�') ||
				(ch >= '\U00010000' && ch < '\U0010FFFF')) && ch != '\uFEFF' {
				if !allowUnicode {
					specialCharacters = true
				}
			} else {
				specialCharacters = true
			}
		}

		if ch == ' ' {
			if index == 0 {
				leadingSpace = true
			}
			if index == n-1 {
				trailingSpace = true
			}
			if previousBreak {
				breakSpace = true
			}
			previousSpace = true
			previousBreak = false
		} else if isYAMLBreak(ch) {
			if index == 0 {
				leadingBreak = true
			}
			if index == n-1 {
				trailingBreak = true
			}
			if previousSpace {
				spaceBreak = true
			}
			previousSpace = false
			previousBreak = true
		} else {
			previousSpace = false
			previousBreak = false
		}

		precededByWhitespace = isWSorNull(ch)
		if index+2 >= n {
			followedByWhitespace = true
		} else {
			followedByWhitespace = isWSorNull(r[index+2])
		}
	}

	allowBlockPlain := true
	allowSingleQuoted := true

	if leadingSpace || leadingBreak || trailingSpace || trailingBreak {
		allowBlockPlain = false
	}
	if breakSpace {
		allowBlockPlain = false
		allowSingleQuoted = false
	}
	if spaceBreak || specialCharacters {
		allowBlockPlain = false
		allowSingleQuoted = false
	}
	if lineBreaks {
		allowBlockPlain = false
	}
	if blockIndicators {
		allowBlockPlain = false
	}

	return scalarAnalysis{
		empty:             false,
		multiline:         lineBreaks,
		allowBlockPlain:   allowBlockPlain,
		allowSingleQuoted: allowSingleQuoted,
	}
}

// isWSorNull mirrors Python's “ch in '\0 \t\r\n\x85  '“.
func isWSorNull(ch rune) bool {
	switch ch {
	case '\x00', ' ', '\t', '\r', '\n', '\x85', ' ', ' ':
		return true
	}
	return false
}

// plainResolvesToStr ports the resolver implicit[0] check: whether emitting the
// value as a plain scalar would still resolve to a string (as opposed to
// bool/null/int/float/timestamp/merge/value/yaml). Empty string resolves to
// null, so it returns false.
func plainResolvesToStr(value string) bool {
	for _, re := range implicitResolvers {
		if re.MatchString(value) {
			return false
		}
	}
	return true
}

// implicitResolvers ports the anchored patterns from
// yaml.resolver.Resolver (PyYAML default / YAML 1.1).
var implicitResolvers = []*regexp.Regexp{
	regexp.MustCompile(`^(?:yes|Yes|YES|no|No|NO|true|True|TRUE|false|False|FALSE|on|On|ON|off|Off|OFF)$`),
	regexp.MustCompile(`^(?:~|null|Null|NULL|)$`),
	regexp.MustCompile(`^(?:[-+]?(?:[0-9][0-9_]*)\.[0-9_]*(?:[eE][-+][0-9]+)?|\.[0-9][0-9_]*(?:[eE][-+][0-9]+)?|[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+\.[0-9_]*|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`),
	regexp.MustCompile(`^(?:[-+]?0b[0-1_]+|[-+]?0[0-7_]+|[-+]?(?:0|[1-9][0-9_]*)|[-+]?0x[0-9a-fA-F_]+|[-+]?[1-9][0-9_]*(?::[0-5]?[0-9])+)$`),
	regexp.MustCompile(`^(?:[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]|[0-9][0-9][0-9][0-9]-[0-9][0-9]?-[0-9][0-9]?(?:[Tt]|[ \t]+)[0-9][0-9]?:[0-9][0-9]:[0-9][0-9](?:\.[0-9]*)?(?:[ \t]*(?:Z|[-+][0-9][0-9]?(?::[0-9][0-9])?))?)$`),
	regexp.MustCompile(`^(?:<<)$`),
	regexp.MustCompile(`^(?:=)$`),
	regexp.MustCompile(`^(?:!|&|\*)$`),
}
