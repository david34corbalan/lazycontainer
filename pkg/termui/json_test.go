package termui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

func withANSI256(t *testing.T) {
	t.Helper()
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	t.Cleanup(func() { lipgloss.SetColorProfile(prev) })
}

func TestColorizeJSONLineNeverChangesTheVisibleText(t *testing.T) {
	withANSI256(t)
	lines := []string{
		`[`, `]`, `{`, `}`, `  },`, `  ],`, `{}`, `[]`, `  "a": {},`, `  "a": [],`, ``, `    `,
		`  "key": "value",`,
		`  "key": "value"`,
		`    "with \"quote\"": "x\"y: z, {w}",`,
		`    "colon: inside": "v: a:b",`,
		`    "esc\\": "ends with backslash\\",`,
		`    "n": 12,`, `    "n": -12,`, `    "n": 0.5,`, `    "n": -1.5e+10,`, `    "n": 3E-2`,
		`    "t": true,`, `    "f": false,`, `    "z": null`,
		`      "plain string element",`,
		`      42,`,
		`  "unicode ñ ✓": "ü 日本語",`,
		`  "unterminated: "abc`,
		`  garbage ?? here`,
	}
	for _, l := range lines {
		if got := ansi.Strip(ColorizeJSONLine(l)); got != l {
			t.Errorf("visible text changed: %q -> %q", l, got)
		}
	}
}

func TestColorizeJSONLineStylesKeysStringsNumbersLiteralsAndPunctuation(t *testing.T) {
	withANSI256(t)
	sty := func(c, s string) string { return lipgloss.NewStyle().Foreground(lipgloss.Color(c)).Render(s) }
	key, str, num, lit, punct := "75", "114", "180", "203", "240"
	cases := []struct {
		line string
		want []string
	}{
		{`  "k": "v",`, []string{sty(key, `"k"`), sty(punct, ":"), sty(str, `"v"`), sty(punct, ",")}},
		{`  "a\"b: c": "x\"y: z"`, []string{sty(key, `"a\"b: c"`), sty(str, `"x\"y: z"`)}},
		{`  "n": -1.5e+3,`, []string{sty(key, `"n"`), sty(num, "-1.5e+3"), sty(punct, ",")}},
		{`  "n": 7`, []string{sty(num, "7")}},
		{`  "t": true,`, []string{sty(lit, "true")}},
		{`  "t": false`, []string{sty(lit, "false")}},
		{`  "t": null`, []string{sty(lit, "null")}},
		{`  "m": [`, []string{sty(key, `"m"`), sty(punct, "[")}},
		{`  },`, []string{sty(punct, "}"), sty(punct, ",")}},
		{`    "elem",`, []string{sty(str, `"elem"`)}},
		{`  "e": {}`, []string{sty(punct, "{"), sty(punct, "}")}},
	}
	for _, c := range cases {
		got := ColorizeJSONLine(c.line)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%q: missing %q in %q", c.line, w, got)
			}
		}
	}
	if strings.Contains(ColorizeJSONLine(`  "k": "v"`), sty(key, `"v"`)) {
		t.Error("a string value must not use the key color")
	}
	if !strings.HasPrefix(ColorizeJSONLine(`    "k": 1`), "    ") {
		t.Error("indentation must stay unstyled and in place")
	}
	if len(map[string]bool{key: true, str: true, num: true, lit: true, punct: true}) != 5 {
		t.Fatal("colors must be distinct")
	}
}
