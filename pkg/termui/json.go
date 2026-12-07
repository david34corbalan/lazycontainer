package termui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// JSON syntax colors (256-color palette).
const (
	jsonKeyColor     = "75"
	jsonStringColor  = "114"
	jsonNumberColor  = "180"
	jsonLiteralColor = "203"
	jsonPunctColor   = "240"
)

// JSONSpan is a run of one line with one color ("" = unstyled).
type JSONSpan struct {
	text  string
	color string
}

// JSONSpans splits one line of indented JSON into colored runs. The runs
// always concatenate back to the exact input, whatever it contains.
func JSONSpans(line string) []JSONSpan {
	var spans []JSONSpan
	add := func(text, color string) {
		if text == "" {
			return
		}
		if n := len(spans); n > 0 && spans[n-1].color == "" && color == "" {
			spans[n-1].text += text // merge neighbouring plain runs
			return
		}
		spans = append(spans, JSONSpan{text, color})
	}
	for i := 0; i < len(line); {
		c := line[i]
		switch {
		case c == '"':
			j := i + 1
			for j < len(line) && line[j] != '"' {
				if line[j] == '\\' && j+1 < len(line) {
					j++
				}
				j++
			}
			j = min(j+1, len(line))
			color := jsonStringColor
			if rest := strings.TrimLeft(line[j:], " "); strings.HasPrefix(rest, ":") {
				color = jsonKeyColor
			}
			add(line[i:j], color)
			i = j
		case strings.IndexByte("{}[],:", c) >= 0:
			add(line[i:i+1], jsonPunctColor)
			i++
		case c == '-' || (c >= '0' && c <= '9'):
			j := i + 1
			for j < len(line) && strings.IndexByte("0123456789+-.eE", line[j]) >= 0 {
				j++
			}
			add(line[i:j], jsonNumberColor)
			i = j
		case c >= 'a' && c <= 'z':
			j := i + 1
			for j < len(line) && line[j] >= 'a' && line[j] <= 'z' {
				j++
			}
			word := line[i:j]
			if word == "true" || word == "false" || word == "null" {
				add(word, jsonLiteralColor)
			} else {
				add(word, "")
			}
			i = j
		default:
			j := i + 1
			for j < len(line) && !strings.ContainsRune("\"{}[],:-0123456789abcdefghijklmnopqrstuvwxyz", rune(line[j])) {
				j++
			}
			add(line[i:j], "")
			i = j
		}
	}
	return spans
}

// RenderSpans draws the part [from,to) (byte offsets of the plain line) of
// the spans, each run in its own color.
func RenderSpans(spans []JSONSpan, from, to int) string {
	var b strings.Builder
	pos := 0
	for _, sp := range spans {
		a, z := max(from, pos), min(to, pos+len(sp.text))
		pos += len(sp.text)
		if a >= z {
			continue
		}
		piece := sp.text[a-(pos-len(sp.text)) : z-(pos-len(sp.text))]
		if sp.color == "" {
			b.WriteString(piece)
		} else {
			b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(sp.color)).Render(piece))
		}
	}
	return b.String()
}

// ColorizeJSONLine colors one line of indented JSON. Stripping the ANSI codes
// gives back the line unchanged.
func ColorizeJSONLine(line string) string {
	return RenderSpans(JSONSpans(line), 0, len(line))
}
