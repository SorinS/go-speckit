package console

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ansiCodes maps Rich style tokens to ANSI SGR codes. Only the subset used by
// the CLI is implemented.
var ansiCodes = map[string]string{
	"bold":          "1",
	"dim":           "2",
	"italic":        "3",
	"red":           "31",
	"green":         "32",
	"yellow":        "33",
	"blue":          "34",
	"magenta":       "35",
	"cyan":          "36",
	"white":         "37",
	"bright_black":  "90",
	"bright_red":    "91",
	"bright_green":  "92",
	"bright_yellow": "93",
	"bright_blue":   "94",
	"bright_cyan":   "96",
	"bright_white":  "97",
	"grey50":        "90",
}

var markupTag = regexp.MustCompile(`\[(/?[a-zA-Z0-9_ ]+)\]`)

// stripMarkup removes Rich-style [tag]...[/tag] markup, returning plain text.
func stripMarkup(s string) string {
	return markupTag.ReplaceAllString(s, "")
}

// applyMarkup converts Rich-style markup to ANSI escapes (TTY) or strips it
// (non-TTY). A closing tag [/...] resets all styling.
func applyMarkup(s string) string {
	if !stdoutIsTTY() {
		return stripMarkup(s)
	}
	return markupTag.ReplaceAllStringFunc(s, func(tag string) string {
		inner := tag[1 : len(tag)-1]
		if strings.HasPrefix(inner, "/") {
			return "\x1b[0m"
		}
		var codes []string
		for _, tok := range strings.Fields(inner) {
			if c, ok := ansiCodes[tok]; ok {
				codes = append(codes, c)
			}
		}
		if len(codes) == 0 {
			return ""
		}
		return "\x1b[" + strings.Join(codes, ";") + "m"
	})
}

// displayWidth returns the column width of s after markup is stripped. Runes
// are counted as width 1 (sufficient for the box-drawing/ASCII content used by
// this CLI).
func displayWidth(s string) int {
	return utf8.RuneCountInString(stripMarkup(s))
}

// centerLine centers plain text content within total columns, padding both
// sides with spaces. Mirrors Rich's Align.center for a single line.
func centerLine(content string, total int) string {
	w := utf8.RuneCountInString(content)
	if w >= total {
		return content
	}
	left := (total - w) / 2
	right := total - w - left
	return strings.Repeat(" ", left) + content + strings.Repeat(" ", right)
}

// Print writes a line with markup applied, followed by a newline.
func Print(s string) {
	fmt.Fprintln(os.Stdout, applyMarkup(s))
}

// Printf writes formatted text with markup applied (no trailing newline).
func Printf(format string, a ...any) {
	fmt.Fprint(os.Stdout, applyMarkup(fmt.Sprintf(format, a...)))
}

// Println writes a blank line.
func Println() { fmt.Fprintln(os.Stdout) }

// ShowBanner renders the centered ASCII banner and tagline. Mirrors
// _console.show_banner: each banner line is centered to the console width as a
// block (uniform left padding), colored per line on a TTY, plain when piped.
func ShowBanner() {
	w := width()
	lines := strings.Split(Banner, "\n")

	// Block centering: all lines share the left pad computed from the widest.
	maxW := 0
	for _, ln := range lines {
		if rw := utf8.RuneCountInString(ln); rw > maxW {
			maxW = rw
		}
	}
	left := 0
	if w > maxW {
		left = (w - maxW) / 2
	}
	pad := strings.Repeat(" ", left)
	tty := stdoutIsTTY()
	for i, ln := range lines {
		rw := utf8.RuneCountInString(ln)
		right := w - left - rw
		if right < 0 {
			right = 0
		}
		body := ln
		if tty {
			if color, ok := ansiColorFor(bannerColors[i%len(bannerColors)]); ok {
				body = "\x1b[" + color + "m" + ln + "\x1b[0m"
			}
		}
		fmt.Fprintln(os.Stdout, pad+body+strings.Repeat(" ", right))
	}

	// Trailing blank line from the banner Text's final "\n" (Rich pads it to
	// the full width, so it renders as a row of spaces).
	fmt.Fprintln(os.Stdout, centerLine("", w))

	// Tagline: centered, italic bright_yellow on a TTY.
	if tty {
		tag := "\x1b[3;93m" + Tagline + "\x1b[0m"
		fmt.Fprintln(os.Stdout, centerStyled(tag, Tagline, w))
	} else {
		fmt.Fprintln(os.Stdout, centerLine(Tagline, w))
	}
	// console.print() after the tagline emits a bare empty line.
	Println()
}

// PrintCentered prints markup centered to the console width (Align.center).
func PrintCentered(markup string) {
	w := width()
	plain := stripMarkup(markup)
	styled := applyMarkup(markup)
	fmt.Fprintln(os.Stdout, centerStyled(styled, plain, w))
}

func ansiColorFor(token string) (string, bool) {
	c, ok := ansiCodes[token]
	return c, ok
}

// centerStyled centers styled content whose visible text is plain, padding to
// width w based on the plain width.
func centerStyled(styled, plain string, w int) string {
	pw := utf8.RuneCountInString(plain)
	if pw >= w {
		return styled
	}
	left := (w - pw) / 2
	right := w - pw - left
	return strings.Repeat(" ", left) + styled + strings.Repeat(" ", right)
}
