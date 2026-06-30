package console

import (
	"strings"
)

// Panel renders content inside a Rich ROUNDED box at the console width, with a
// centered title in the top border and (1,2) padding. Mirrors rich.panel.Panel
// for the simple single-column case used by `specify version`.
//
// lines are content lines (Rich markup permitted); they are not wrapped.
func Panel(title string, lines []string) string {
	w := width()
	inner := w - 2 // space between the two vertical borders
	// (1,2) padding: 1 blank row top/bottom, 2 columns left/right.
	const padX = 2
	contentW := inner - 2*padX

	var b strings.Builder

	// Top border with centered title: ╭──… title …──╮
	b.WriteString(topBorder(title, inner))
	b.WriteByte('\n')

	body := make([]string, 0, len(lines)+2)
	body = append(body, "") // top padding row
	body = append(body, lines...)
	body = append(body, "") // bottom padding row

	for _, ln := range body {
		vis := displayWidth(ln)
		rightPad := contentW - vis
		if rightPad < 0 {
			rightPad = 0
		}
		b.WriteString("│")
		b.WriteString(strings.Repeat(" ", padX))
		b.WriteString(ln)
		b.WriteString(strings.Repeat(" ", rightPad+padX))
		b.WriteString("│")
		b.WriteByte('\n')
	}

	// Bottom border.
	b.WriteString("╰")
	b.WriteString(strings.Repeat("─", inner))
	b.WriteString("╯")
	return b.String()
}

// topBorder builds "╭──… title …──╮" spanning inner+2 columns. When title is
// empty it is a plain border.
func topBorder(title string, inner int) string {
	if title == "" {
		return "╭" + strings.Repeat("─", inner) + "╮"
	}
	t := " " + title + " "
	tw := displayWidth(t)
	if tw > inner {
		return "╭" + strings.Repeat("─", inner) + "╮"
	}
	left := (inner - tw) / 2
	right := inner - tw - left
	return "╭" + strings.Repeat("─", left) + t + strings.Repeat("─", right) + "╮"
}

// KeyValueGrid formats a two-column Rich Table.grid with (0,2) padding, as used
// by the version panel: a right-justified key column and a left-justified value
// column. Each column carries 2 spaces of left+right padding, so the table has
// a leading 2-space margin and a 4-space gap between columns. keyStyle/valStyle
// are Rich style tokens applied to the non-empty cells.
func KeyValueGrid(rows [][2]string, keyStyle, valStyle string) []string {
	keyW := 0
	for _, r := range rows {
		if w := displayWidth(r[0]); w > keyW {
			keyW = w
		}
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		key := r[0]
		// Right-justify the key within the column width.
		lpad := keyW - displayWidth(key)
		if lpad < 0 {
			lpad = 0
		}
		keyText := strings.Repeat(" ", lpad) + key
		if keyStyle != "" && key != "" {
			keyText = strings.Repeat(" ", lpad) + "[" + keyStyle + "]" + key + "[/" + keyStyle + "]"
		}
		// Value column wraps to the remaining content width; continuation
		// lines align under the value start (mirrors Rich's column wrap).
		prefixW := 2 + keyW + 4 // table margin + key column + inter-column gap
		valW := width() - 2 - 2*2 - prefixW
		if valW < 1 {
			valW = 1
		}
		segs := wrapWords(r[1], valW)
		if len(segs) == 0 {
			segs = []string{""}
		}
		for i, seg := range segs {
			valText := seg
			if valStyle != "" && seg != "" {
				valText = "[" + valStyle + "]" + seg + "[/" + valStyle + "]"
			}
			if i == 0 {
				out = append(out, "  "+keyText+"    "+valText)
			} else {
				out = append(out, strings.Repeat(" ", prefixW)+valText)
			}
		}
	}
	return out
}

// wrapWords wraps s to lines no wider than w columns, breaking on spaces.
// A single word longer than w is hard-split.
func wrapWords(s string, w int) []string {
	if s == "" {
		return nil
	}
	words := strings.Fields(s)
	var lines []string
	var cur string
	for _, word := range words {
		switch {
		case cur == "":
			cur = word
		case displayWidth(cur)+1+displayWidth(word) <= w:
			cur += " " + word
		default:
			lines = append(lines, cur)
			cur = word
		}
		for displayWidth(cur) > w {
			runes := []rune(cur)
			lines = append(lines, string(runes[:w]))
			cur = string(runes[w:])
		}
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}
