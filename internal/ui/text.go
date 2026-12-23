// Package ui draws the screens of rowpull on a terminal and reads keys. It knows
// nothing about databases. All text that it prints is made safe first, so a value
// or a name from a database can never send commands to the terminal.
package ui

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Style is how a piece of text looks. Styles only add to the meaning of the
// words, because not every terminal shows them.
type Style int

// Styles. The colours are the basic ones, which every theme adapts. There is no
// bold without a colour: many themes give such text a colour of their own, often
// red, and then a title looks like an error. Red is only for a failed command.
const (
	Plain Style = iota
	Dim
	Good   // Green and bold.
	Warn   // Yellow and bold, for markers only: yellow text is hard to read on white.
	Bad    // Red and bold.
	Accent // Cyan.
)

var codes = map[Style]string{Dim: "2", Good: "1;32", Warn: "1;33", Bad: "1;31", Accent: "36"}

// Span is text in one style.
type Span struct {
	Style Style
	Text  string
}

// Line is one line of a screen.
type Line []Span

// L makes a line of plain text.
func L(text string) Line { return Line{{Plain, text}} }

// S makes a line in one style.
func S(style Style, text string) Line { return Line{{style, text}} }

// Add appends a span.
func (l Line) Add(style Style, text string) Line { return append(l[:len(l):len(l)], Span{style, text}) }

// Clean makes text safe to print. Control characters, among them the start of
// every escape sequence, and invisible characters that change the direction of
// text become a question mark. Line breaks and tabs become a space.
func Clean(text string) string { return clean(text, false) }

// CleanLines is Clean, but it keeps line breaks and tabs.
func CleanLines(text string) string { return clean(text, true) }

func clean(text string, lines bool) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			if lines {
				return r
			}
			return ' '
		case r == utf8.RuneError, unicode.IsControl(r), unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Co):
			return '?'
		}
		return r
	}, text)
}

// width returns the number of cells that a character takes.
func width(r rune) int {
	switch {
	case unicode.In(r, unicode.Mn, unicode.Me):
		return 0
	case r >= 0x1100 && r <= 0x115f, r >= 0x2e80 && r <= 0xa4cf, r >= 0xac00 && r <= 0xd7a3, r >= 0xf900 && r <= 0xfaff,
		r >= 0xfe30 && r <= 0xfe6f, r >= 0xff00 && r <= 0xff60, r >= 0xffe0 && r <= 0xffe6, r >= 0x1f300 && r <= 0x1faff, r >= 0x20000 && r <= 0x3fffd:
		return 2
	}
	return 1
}

// Width returns the number of cells that clean text takes.
func Width(text string) (n int) {
	for _, r := range text {
		n += width(r)
	}
	return n
}

// Cut shortens text to a number of cells.
func Cut(text string, cells int) string {
	text = Clean(text)
	if Width(text) <= cells {
		return text
	}
	const mark = "…"
	var b strings.Builder
	n := 0
	for _, r := range text {
		if n += width(r); n > cells-1 {
			break
		}
		b.WriteRune(r)
	}
	if cells < 1 {
		return ""
	}
	return b.String() + mark
}

// CutStart shortens text from its start. The end of a path says more.
func CutStart(text string, cells int) string {
	text = Clean(text)
	if Width(text) <= cells {
		return text
	}
	runes := []rune(text)
	for len(runes) > 0 && Width(string(runes)) > cells-1 {
		runes = runes[1:]
	}
	return "…" + string(runes)
}

// Pad fills text with spaces up to a number of cells.
func Pad(text string, cells int) string {
	return text + strings.Repeat(" ", max(0, cells-Width(text)))
}

// Wrap breaks text at spaces into lines of at most cells. A longer word is cut
// into pieces, so that nothing is lost.
func Wrap(text string, cells int) []string {
	cells = max(cells, 10)
	var out []string
	line, n := "", 0
	flush := func() {
		if line != "" {
			out = append(out, line)
		}
		line, n = "", 0
	}
	for _, word := range strings.Fields(Clean(text)) {
		w := Width(word)
		if n > 0 && n+1+w > cells {
			flush()
		}
		for w > cells {
			k, used := 0, 0
			for i, r := range word {
				if used+width(r) > cells {
					break
				}
				k, used = i+utf8.RuneLen(r), used+width(r)
			}
			out = append(out, word[:k])
			word = word[k:]
			w = Width(word)
		}
		if n > 0 {
			line, n = line+" ", n+1
		}
		line, n = line+word, n+w
	}
	flush()
	return out
}

// ascii holds the replacements for terminals without UTF-8.
var ascii = strings.NewReplacer("✓", "*", "❯", ">", "→", "->", "…", "~", "├─", "|-", "└─", "`-", "│", "|", "──", "--",
	"↑↓", "up/down", "·", "-")

// render turns a line into bytes. It never takes more than cells.
func (u *UI) render(l Line, cells int) string {
	var b strings.Builder
	for _, s := range l {
		text := Clean(s.Text)
		if !u.unicode {
			text = strings.Map(func(r rune) rune {
				if r > unicode.MaxASCII {
					return '?'
				}
				return r
			}, ascii.Replace(text))
		}
		if cells <= 0 {
			break
		}
		if Width(text) > cells {
			if text = Cut(text, cells); !u.unicode {
				text = ascii.Replace(text)
			}
		}
		cells -= Width(text)
		if code := codes[s.Style]; u.colour && code != "" && text != "" {
			text = "\x1b[" + code + "m" + text + "\x1b[0m"
		}
		b.WriteString(text)
	}
	return b.String()
}
