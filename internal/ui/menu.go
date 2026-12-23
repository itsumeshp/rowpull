package ui

import (
	"context"
	"fmt"
	"strings"
)

// Option is one answer of a menu.
type Option struct {
	Label string
	About string // Shown while the option is selected.
}

// Menu asks for one of a few answers.
type Menu struct {
	Question string
	Options  []Option
	Selected int // The answer of Enter alone.
	// Page draws what is above the question again after the size has changed.
	Page func() []Line
	// Details, if set, are shown when the user presses d.
	Details func() (title string, lines []Line)
	Leave   string // What Esc does. Empty means "cancel".
	// Full shows the page and the question on the second screen, so that nothing of
	// them stays behind.
	Full bool
}

func (m Menu) leave() string {
	if m.Leave == "" {
		return "cancel"
	}
	return m.Leave
}

// Ask shows a menu and returns the chosen position.
func (u *UI) Ask(ctx context.Context, m Menu) (int, error) {
	if u.dumb {
		return u.askNumber(ctx, m)
	}
	at := m.Selected
	drawn := 0
	columns, rows := u.Size()
	draw := func() {
		var lines []Line
		lines = append(lines, S(Plain, "  "+m.Question))
		for i, o := range m.Options {
			if i == at {
				lines = append(lines, Line{{Accent, "  ❯ "}, {Accent, o.Label}})
			} else {
				lines = append(lines, L("    "+o.Label))
			}
		}
		lines = append(lines, nil)
		for _, text := range Wrap(m.Options[at].About, columns-6) {
			lines = append(lines, L("  "+text))
		}
		help := "↑↓ move · Enter select · "
		if m.Details != nil {
			help += "d details · "
		}
		if columns < 54 {
			help = "Enter select · "
		}
		lines = append(lines, S(Dim, "  "+help+"Esc "+m.leave()))
		lines = lines[max(0, len(lines)-rows+1):] // The cursor cannot go above the screen.
		var b strings.Builder
		if drawn > 0 {
			b.WriteString(up(drawn - 1))
		}
		for i, l := range lines {
			if i > 0 {
				b.WriteString("\r\n")
			}
			b.WriteString(u.render(l, columns-1))
		}
		drawn = len(lines)
		u.write(b.String())
	}
	page := func() {
		// Terminals treat old lines differently when they get narrower, so start over.
		u.write("\x1b[2J\x1b[H")
		if m.Page != nil {
			for _, l := range m.Page() {
				u.write(u.render(l, columns-1) + "\r\n")
			}
		}
		drawn = 0
	}
	details := false
	for {
		var chosen bool
		err := u.session(m.Full, func() error {
			if m.Full {
				columns, rows = u.Size()
				page()
			} else if details { // The other screen is gone, and the size may have changed.
				if c, r := u.Size(); c != columns || r != rows {
					columns, rows = c, r
					page()
				}
			}
			details = false
			for {
				draw()
				k, err := u.next(ctx, columns, rows)
				if err != nil {
					return err
				}
				switch k {
				case keyUp, "k":
					at = (at + len(m.Options) - 1) % len(m.Options)
				case keyDown, "j":
					at = (at + 1) % len(m.Options)
				case keyHome:
					at = 0
				case keyEnd:
					at = len(m.Options) - 1
				case keyEsc:
					return ErrCancelled
				case keyEnter:
					chosen = true
					return nil
				case "d":
					if m.Details != nil {
						details = true
						return nil
					}
				case keyResize:
					columns, rows = u.Size()
					page()
				}
			}
		})
		if m.Full && (err != nil || chosen) {
			return at, err
		}
		if err != nil || chosen {
			u.write(up(drawn - 1))
			if err == nil {
				u.Print(Line{{Accent, "  ❯ "}, {Accent, m.Options[at].Label}})
			}
			return at, err
		}
		title, lines := m.Details()
		if err := u.Show(ctx, title, lines); err != nil {
			if !m.Full {
				u.write(up(drawn - 1))
			}
			return at, err
		}
	}
}

func (u *UI) askNumber(ctx context.Context, m Menu) (int, error) {
	if m.Full && m.Page != nil {
		u.Print(m.Page()...)
	}
	u.PrintWhole(L("  " + m.Question))
	for i, o := range m.Options {
		u.PrintWhole(L(fmt.Sprintf("  %d) %s", i+1, o.Label)))
		if o.About != "" {
			for _, text := range Wrap(o.About, 70) {
				u.PrintWhole(L("     " + text))
			}
		}
	}
	hint := fmt.Sprintf("  Type a number, or q to %s. Enter alone is %d:", m.leave(), m.Selected+1)
	if m.Details != nil {
		hint = fmt.Sprintf("  Type a number, d for details, or q to %s. Enter alone is %d:", m.leave(), m.Selected+1)
	}
	for {
		answer, err := u.line(ctx, hint)
		if err != nil {
			return m.Selected, err
		}
		switch {
		case answer == "":
			return m.Selected, nil
		case answer == "q":
			return m.Selected, ErrCancelled
		case answer == "d" && m.Details != nil:
			_, lines := m.Details()
			u.PrintWhole(lines...)
			continue
		}
		for i := range m.Options {
			if answer == fmt.Sprint(i+1) {
				return i, nil
			}
		}
		u.PrintWhole(L("  That is not one of the numbers."))
	}
}

// Show displays lines that can be longer than the screen, until a key ends it.
func (u *UI) Show(ctx context.Context, title string, lines []Line) error {
	return u.session(true, func() error {
		top := 0
		for {
			columns, rows := u.Size()
			body := rows - 4
			top = max(0, min(top, len(lines)-body))
			u.frame(columns, S(Plain, "  "+title), lines[top:min(top+body, len(lines))], body,
				S(Dim, "  "+position(top, body, len(lines))+"↑↓ scroll · q, Enter or Esc back"))
			k, err := u.next(ctx, columns, rows)
			if err != nil {
				return err
			}
			switch k {
			case keyUp, "k":
				top--
			case keyDown, "j":
				top++
			case keyPageUp:
				top -= body
			case keyPageDn, keySpace:
				top += body
			case keyHome:
				top = 0
			case keyEnd:
				top = len(lines)
			case keyEsc, keyEnter, "q", "d":
				return nil
			}
		}
	})
}

func position(top, body, total int) string {
	if total <= body {
		return ""
	}
	return fmt.Sprintf("%d to %d of %d · ", top+1, min(top+body, total), total)
}

// frame draws a whole screen: a title, a body of fixed height and a last line.
func (u *UI) frame(columns int, title Line, body []Line, height int, last Line) {
	var b strings.Builder
	b.WriteString("\x1b[H")
	put := func(l Line) { b.WriteString(u.render(l, columns-1) + "\x1b[K\r\n") }
	put(title)
	put(nil)
	for i := range height {
		if i < len(body) {
			put(body[i])
		} else {
			put(nil)
		}
	}
	put(nil)
	b.WriteString(u.render(last, columns-1) + "\x1b[J")
	u.write(b.String())
}
