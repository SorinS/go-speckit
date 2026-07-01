package intcommands

import (
	"regexp"
	"strings"

	"github.com/sorins/go-speckit/internal/console"
)

// This file provides the rich-markup helpers and a HEAVY_HEAD box-table renderer
// used by `integration list`. Python renders the two list tables with
// rich.table.Table (default box = HEAVY_HEAD, one-space cell padding, bold
// header, first column styled cyan). Rich table stdout is terminal-width
// dependent and is not byte-snapshotted anywhere in this repo, so this renderer
// reproduces the box shape and column styling without cloning rich's internal
// width/wrapping algorithm.

// richEscapeRe matches rich console markup tags. Mirrors the pattern used in
// internal/workflows/commands.go.
var richEscapeRe = regexp.MustCompile(`(\\*)(\[[a-z#/@][^\[]*?])`)

// escapeMarkup mirrors rich.markup.escape.
func escapeMarkup(markup string) string {
	markup = richEscapeRe.ReplaceAllStringFunc(markup, func(m string) string {
		sub := richEscapeRe.FindStringSubmatch(m)
		backslashes, text := sub[1], sub[2]
		return backslashes + backslashes + "\\" + text
	})
	if strings.HasSuffix(markup, "\\") && !strings.HasSuffix(markup, "\\\\") {
		return markup + "\\"
	}
	return markup
}

// markupTagRe strips rich markup tags for display-width computation.
var markupTagRe = regexp.MustCompile(`\[/?[a-z#][^\]]*\]`)

// displayWidth returns the visible rune width of s with markup tags removed.
func displayWidth(s string) int {
	return len([]rune(markupTagRe.ReplaceAllString(s, "")))
}

// tableColumn describes a single column of a rendered table.
type tableColumn struct {
	Header string
	Style  string // body-cell style token (e.g. "cyan"); "" for none
}

// renderTable prints title-and-box table to stdout, mirroring a rich
// HEAVY_HEAD Table. Header cells are bold; per-column Style wraps body cells.
// Cells may already contain rich markup, which is passed through unchanged.
func renderTable(title string, columns []tableColumn, rows [][]string) {
	n := len(columns)
	widths := make([]int, n)
	for i, c := range columns {
		widths[i] = displayWidth(c.Header)
	}
	for _, row := range rows {
		for i := 0; i < n && i < len(row); i++ {
			if w := displayWidth(row[i]); w > widths[i] {
				widths[i] = w
			}
		}
	}

	// Total rendered width: each column contributes width+2 (padding) plus the
	// vertical separators (n+1 of them).
	total := n + 1
	for _, w := range widths {
		total += w + 2
	}

	// Title, centered over the table width.
	if title != "" {
		console.Print(centerText(title, total))
	}

	console.Print(boxRule(widths, "┏", "┳", "┓"))
	console.Print(boxRow(widths, columns, headerCells(columns), true))
	console.Print(boxRule(widths, "┡", "╇", "┩"))
	for _, row := range rows {
		console.Print(boxRow(widths, columns, row, false))
	}
	console.Print(boxRule(widths, "└", "┴", "┘"))
}

func headerCells(columns []tableColumn) []string {
	cells := make([]string, len(columns))
	for i, c := range columns {
		cells[i] = c.Header
	}
	return cells
}

// boxRule builds a horizontal border line using heavy dashes for the heavy
// borders (top / head separator) and light dashes for the bottom.
func boxRule(widths []int, left, mid, right string) string {
	dash := "━"
	if left == "└" {
		dash = "─"
	}
	var b strings.Builder
	b.WriteString(left)
	for i, w := range widths {
		if i > 0 {
			b.WriteString(mid)
		}
		b.WriteString(strings.Repeat(dash, w+2))
	}
	b.WriteString(right)
	return b.String()
}

// boxRow builds one content row. header rows use the heavy ┃ separator and bold
// text; body rows use the light │ separator and per-column styling.
func boxRow(widths []int, columns []tableColumn, cells []string, header bool) string {
	sep := "│"
	if header {
		sep = "┃"
	}
	var b strings.Builder
	b.WriteString(sep)
	for i, w := range widths {
		content := ""
		if i < len(cells) {
			content = cells[i]
		}
		pad := w - displayWidth(content)
		if pad < 0 {
			pad = 0
		}
		styled := content
		if header {
			styled = "[bold]" + content + "[/bold]"
		} else if columns[i].Style != "" {
			styled = "[" + columns[i].Style + "]" + content + "[/" + columns[i].Style + "]"
		}
		b.WriteString(" ")
		b.WriteString(styled)
		b.WriteString(strings.Repeat(" ", pad))
		b.WriteString(" ")
		b.WriteString(sep)
	}
	return b.String()
}

// centerText centers s within width columns (based on visible width).
func centerText(s string, width int) string {
	w := displayWidth(s)
	if w >= width {
		return s
	}
	left := (width - w) / 2
	return strings.Repeat(" ", left) + s
}
