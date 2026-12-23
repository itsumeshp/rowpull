package ui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// Item is a line of a list that can be switched on and off.
type Item struct {
	Group string
	Name  string
	About string // Type, place and what happens to it.
	Why   string // Shown while the item is selected.
	On    bool
	// Confirm is a question that must be answered with y before the item is
	// switched on. Empty means that no confirmation is needed.
	Confirm string
	// States names the two states of this item, off and on, if they differ from
	// those of the list.
	States [2]string
}

func (it Item) state(l List) string {
	names := it.States
	if names[0] == "" {
		names = [2]string{l.Off, l.On}
	}
	if it.On {
		return names[1]
	}
	return names[0]
}

// List lets somebody switch items on and off.
type List struct {
	Title   string
	On, Off string // What the two states are called.
	Items   []Item
}

// Choose shows the list. It returns the items with their new states, or
// ErrCancelled when the user goes back.
func (u *UI) Choose(ctx context.Context, l List) ([]Item, error) {
	items := append([]Item(nil), l.Items...)
	if u.dumb {
		return u.chooseNumbers(ctx, l, items)
	}
	at, top := 0, 0 // Positions among the shown items, and among the drawn lines.
	search, confirming := "", false
	stateWidth := max(Width(l.On), Width(l.Off))
	nameWidth := 0
	for _, it := range items {
		stateWidth = max(stateWidth, Width(it.States[0]), Width(it.States[1]))
		nameWidth = max(nameWidth, Width(Clean(it.Name)))
	}
	err := u.session(true, func() error {
		for {
			columns, rows := u.Size()
			var shown []int
			for i, it := range items {
				if strings.Contains(strings.ToLower(it.Name+" "+it.About), strings.ToLower(search)) {
					shown = append(shown, i)
				}
			}
			at = max(0, min(at, len(shown)-1))
			var body []Line
			group, selected := "", 0
			for n, i := range shown {
				it := items[i]
				if it.Group != group {
					group = it.Group
					body = append(body, S(Plain, "  "+group))
				}
				mark, style, state := "○ ", Plain, it.state(l)
				if it.On {
					mark, style = "● ", Warn
				}
				pointer := "    "
				if n == at {
					pointer, selected = "  ❯ ", len(body)
				}
				line := Line{{Accent, pointer}, {style, mark + Pad(state, stateWidth) + "  "}}
				nameStyle := Plain
				if n == at {
					nameStyle = Accent
				}
				cells := min(nameWidth, max(12, columns/3))
				body = append(body, append(line, Span{nameStyle, Pad(Cut(it.Name, cells), cells) + "  "}, Span{Dim, it.About}))
			}
			// Title, blank, body, blank, two lines about the item, keys.
			height := max(1, rows-7)
			switch {
			case selected <= 1:
				top = 0
			case selected < top+1:
				top = selected - 1 // Leaves the heading above in view.
			case selected >= top+height:
				top = selected - height + 1
			}
			top = max(0, min(top, len(body)-height))
			view := append([]Line(nil), body[top:min(top+height, len(body))]...)
			for len(view) < height+1 {
				view = append(view, nil)
			}
			if len(shown) == 0 {
				view[0] = L("  Nothing contains \"" + search + "\".")
			} else {
				it := items[shown[at]]
				about, style := it.Why, Plain
				if confirming {
					about, style = it.Confirm+" Press y to confirm, any other key to leave it "+l.Off+".", Accent
				}
				for _, text := range Wrap(about, columns-6)[:min(2, len(Wrap(about, columns-6)))] {
					view = append(view, S(style, "  "+text))
				}
			}
			title := Line{{Plain, "  " + l.Title}}
			if search != "" {
				title = title.Add(Accent, "   search: "+search)
			}
			keys := "↑↓ move · Space change · type to search · Enter finish · Esc back"
			if columns < 72 {
				keys = "↑↓ · Space change · Enter finish · Esc back"
			}
			if columns < 50 {
				keys = "Space change · Enter done · Esc back"
			}
			u.frame(columns, title, view, height+3, S(Dim, "  "+keys))

			k, err := u.next(ctx, columns, rows)
			if err != nil {
				return err
			}
			if confirming && k != keyResize {
				confirming = false
				if k == "y" || k == "Y" {
					items[shown[at]].On = true
				}
				continue
			}
			switch k {
			case keyUp:
				at--
			case keyDown:
				at++
			case keyPageUp:
				at -= height - 1
			case keyPageDn:
				at += height - 1
			case keyHome:
				at = 0
			case keyEnd:
				at = len(shown) - 1
			case keySpace:
				if len(shown) == 0 {
					continue
				}
				it := &items[shown[at]]
				if !it.On && it.Confirm != "" {
					confirming = true
				} else {
					it.On = !it.On
				}
			case keyErase:
				if r := []rune(search); len(r) > 0 {
					search = string(r[:len(r)-1])
				}
			case keyEsc:
				if search == "" {
					return ErrCancelled
				}
				search = ""
			case keyEnter:
				return nil
			case keyResize, keyOther:
			default:
				search, at = search+string(k), 0
			}
		}
	})
	return items, err
}

func (u *UI) chooseNumbers(ctx context.Context, l List, items []Item) ([]Item, error) {
	u.PrintWhole(L("  " + l.Title))
	for {
		group := ""
		for i, it := range items {
			if it.Group != group {
				group = it.Group
				u.PrintWhole(L("  " + group))
			}
			u.PrintWhole(L(fmt.Sprintf("  %3d) %s  %s  %s", i+1, Pad(it.state(l), 8), it.Name, it.About)))
		}
		answer, err := u.line(ctx, "  Type numbers to change, separated by spaces. Enter alone finishes, q goes back:")
		if err != nil {
			return items, err
		}
		if answer == "" {
			return items, nil
		}
		if answer == "q" {
			return items, ErrCancelled
		}
		for _, field := range strings.Fields(answer) {
			n, err := strconv.Atoi(field)
			if err != nil || n < 1 || n > len(items) {
				u.PrintWhole(L("  " + field + " is not one of the numbers."))
				continue
			}
			it := &items[n-1]
			if !it.On && it.Confirm != "" {
				yes, err := u.line(ctx, "  "+it.Confirm+" Type y to confirm:")
				if err != nil {
					return items, err
				}
				if yes != "y" && yes != "Y" {
					continue
				}
			}
			it.On = !it.On
		}
	}
}
