package termui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

func TestScrollbarThumb(t *testing.T) {
	thumbRows := func(bar string) (first, count int) {
		first = -1
		for i, l := range strings.Split(bar, "\n") {
			if strings.Contains(l, "█") {
				if first < 0 {
					first = i
				}
				count++
			}
		}
		return
	}
	// content fits: thumb fills the track
	if _, n := thumbRows(Scrollbar(10, 5, 0)); n != 10 {
		t.Errorf("fits: thumb rows = %d, want 10", n)
	}
	// 100 lines in 10 rows: small thumb, top then bottom
	first, n := thumbRows(Scrollbar(10, 100, 0))
	if first != 0 || n != 1 {
		t.Errorf("top: first=%d n=%d", first, n)
	}
	first, _ = thumbRows(Scrollbar(10, 100, 90))
	if first != 9 {
		t.Errorf("bottom: first=%d, want 9", first)
	}
	if h := lipgloss.Height(Scrollbar(10, 100, 45)); h != 10 {
		t.Errorf("height = %d", h)
	}
}

func TestFormatBytes(t *testing.T) {
	for in, want := range map[uint64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 343715840: "327.8 MiB", 4 << 30: "4.0 GiB"} {
		if got := FormatBytes(in); got != want {
			t.Errorf("FormatBytes(%d) = %q, want %q", in, got, want)
		}
	}
}
