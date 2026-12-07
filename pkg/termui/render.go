// Package termui holds pure, side-effect free helpers to render terminal UIs.
package termui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// ProgressBar renders frac (0..1, clamped) as a bar of the given width. The
// color goes green, yellow, red as the value grows.
func ProgressBar(frac float64, width int) string {
	frac = min(max(frac, 0), 1)
	filled := int(frac*float64(width) + 0.5)
	color := "42"
	switch {
	case frac >= 0.85:
		color = "196"
	case frac >= 0.6:
		color = "220"
	}
	on := lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Render(strings.Repeat("█", filled))
	off := lipgloss.NewStyle().Foreground(lipgloss.Color("238")).Render(strings.Repeat("░", width-filled))
	return on + off
}

// FormatBytes renders a byte count with binary units (KiB, MiB, ...).
func FormatBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	v, exp := float64(b)/unit, 0
	for v >= unit && exp < 3 {
		v /= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", v, "KMGT"[exp])
}

// Scrollbar renders a one-column vertical scrollbar of the given height. The
// thumb size is proportional to the visible part of the content and its
// position follows the scroll offset.
func Scrollbar(height, total, offset int) string {
	if height < 1 {
		return ""
	}
	track := lipgloss.NewStyle().Foreground(lipgloss.Color("238"))
	thumb := lipgloss.NewStyle().Foreground(lipgloss.Color("57"))

	thumbSize, thumbPos := height, 0
	if total > height {
		thumbSize = max(1, height*height/total)
		maxOffset := total - height
		offset = min(max(offset, 0), maxOffset)
		thumbPos = (offset*(height-thumbSize) + maxOffset/2) / maxOffset
	}

	lines := make([]string, height)
	for i := range lines {
		if i >= thumbPos && i < thumbPos+thumbSize {
			lines[i] = thumb.Render("█")
		} else {
			lines[i] = track.Render("│")
		}
	}
	return strings.Join(lines, "\n")
}
