// This file provides shlexSplit, a faithful port of Python's shlex.split used
// by IntegrationBase._apply_extra_args_env_var (base.py). Python calls
// “shlex.split(extra)“ which constructs “shlex(s, posix=True)“ with
// “whitespace_split = True“ and “commenters = ”“. This reproduces the
// CPython shlex tokenizer state machine for exactly that configuration so
// operator-supplied SPECKIT_INTEGRATION_<KEY>_EXTRA_ARGS values split
// identically (POSIX quoting/escaping semantics).
package integrations

import (
	"errors"
	"strings"
)

// shlexSplit ports shlex.split(s) in POSIX mode with whitespace_split=True and
// no comment characters. It returns an error mirroring the ValueError raised by
// CPython for an unterminated quote ("No closing quotation") or a dangling
// escape ("No escaped character").
func shlexSplit(s string) ([]string, error) {
	const (
		whitespace    = " \t\r\n"
		quotes        = "'\""
		escape        = "\\"
		escapedquotes = "\""
	)

	runes := []rune(s)
	i := 0
	n := len(runes)

	// read returns the next rune and whether one was available (EOF → false).
	read := func() (rune, bool) {
		if i >= n {
			return 0, false
		}
		r := runes[i]
		i++
		return r, true
	}

	var tokens []string

	for {
		// read_token, ported from CPython shlex for posix + whitespace_split.
		var token strings.Builder
		haveToken := false // whether token buffer has been initialised (Python: token != '')
		quoted := false
		state := " " // " " start/whitespace, "a" in-word, quote char, or escape char
		escapedstate := " "
		ended := false // state became None (EOF at a word/whitespace boundary)

		for {
			nextchar, ok := read()

			switch {
			case state == " ":
				if !ok {
					ended = true
					goto emit
				} else if strings.ContainsRune(whitespace, nextchar) {
					if haveToken || (quoted) {
						goto emit
					}
					continue
				} else if strings.ContainsRune(escape, nextchar) {
					escapedstate = "a"
					state = string(nextchar)
				} else if strings.ContainsRune(quotes, nextchar) {
					state = string(nextchar)
				} else { // whitespace_split: any other char starts a word
					token.WriteRune(nextchar)
					haveToken = true
					state = "a"
				}

			case strings.ContainsRune(quotes, []rune(state)[0]) && state != " " && state != "a":
				quoted = true
				if !ok {
					return nil, errors.New("No closing quotation")
				}
				if string(nextchar) == state {
					state = "a"
				} else if strings.ContainsRune(escape, nextchar) &&
					strings.ContainsRune(escapedquotes, []rune(state)[0]) {
					escapedstate = state
					state = string(nextchar)
				} else {
					token.WriteRune(nextchar)
					haveToken = true
				}

			case strings.ContainsRune(escape, []rune(state)[0]):
				if !ok {
					return nil, errors.New("No escaped character")
				}
				// Inside a quote, only the quote char or the escape char may be
				// escaped; otherwise the escape char is retained literally.
				if strings.ContainsRune(quotes, []rune(escapedstate)[0]) &&
					escapedstate != " " && escapedstate != "a" &&
					string(nextchar) != state && string(nextchar) != escapedstate {
					token.WriteString(state)
				}
				token.WriteRune(nextchar)
				haveToken = true
				state = escapedstate

			case state == "a":
				if !ok {
					ended = true
					goto emit
				} else if strings.ContainsRune(whitespace, nextchar) {
					state = " "
					if haveToken || quoted {
						goto emit
					}
					continue
				} else if strings.ContainsRune(quotes, nextchar) {
					state = string(nextchar)
				} else if strings.ContainsRune(escape, nextchar) {
					escapedstate = "a"
					state = string(nextchar)
				} else {
					// whitespace_split: append any non-special char.
					token.WriteRune(nextchar)
					haveToken = true
				}
			}
		}

	emit:
		result := token.String()
		// Python: if posix and not quoted and result == '': result = None,
		// which terminates split(). ended signals EOF with no pending token.
		if ended && !quoted && result == "" {
			break
		}
		tokens = append(tokens, result)
		// When ended is true, the next read_token call hits EOF immediately at
		// state " " and breaks the outer loop, so this token was the last one.
	}

	return tokens, nil
}
