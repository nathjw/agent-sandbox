package cli

// Table rendering (§cli): lipgloss/v2 table on a color tty; the plain path
// keeps the exact printf column layout pipes/e2e already see.

import (
	"strings"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
)

// RenderTable renders a table. plain=true keeps the classic printf layout
// ("%-Ns header" columns, content-width for the last column); otherwise a
// styled borderless lipgloss table (bold accent headers).
func RenderTable(headers []string, rows [][]string, widths []int, plain bool) string {
	if plain {
		var b strings.Builder
		fmtRow := func(cells []string) {
			for i, cell := range cells {
				if i == len(cells)-1 {
					b.WriteString(cell)
				} else {
					b.WriteString(pad(cell, widths[i]))
				}
			}
			b.WriteString("\n")
		}
		fmtRow(headers)
		for _, r := range rows {
			fmtRow(r)
		}
		return b.String()
	}

	headerStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("39"))
	cellStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
	// lipgloss v2 tables default to ZERO cell padding (v1 had it built in) —
	// without explicit padding columns fuse ("STATUSVMS").

	t := table.New().
		Headers(headers...).
		StyleFunc(func(row, col int) lipgloss.Style {
			if row == 0 {
				return headerStyle.PaddingRight(2)
			}
			return cellStyle.PaddingRight(2)
		}).
		BorderTop(false).BorderBottom(false).BorderLeft(false).BorderRight(false).
		BorderHeader(false).BorderColumn(false).BorderRow(false)
	for _, r := range rows {
		t.Row(r...)
	}
	return t.String() + "\n"
}

// pad left-aligns s into a field of n columns (single trailing space).
func pad(s string, n int) string {
	if w := lipgloss.Width(s); w < n {
		s += strings.Repeat(" ", n-w)
	}
	return s + " "
}
