package ui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Item is a line of a list that can be ticked.
type Item struct {
	Group string
	Name  string
	About string // Type and place.
	Why   string // Shown while the item is selected.
	On    bool
	// Confirm is a question that must be answered with y before the item is
	// ticked. Empty means that no confirmation is needed.
	Confirm string
}

// All is a row that ticks every item of one group at once. It never touches an
// item that needs a confirmation.
type All struct {
	Group, Name, Why string
}

// List lets somebody tick items.
type List struct {
	Title string
	All   All // Shown above the items, if its group has any.
	Items []Item
}

// allRow stands for the row of All among the positions of items.
const allRow = -1

// members returns the positions that the row of All stands for.
func (l List) members() (out []int) {
	for i, it := range l.Items {
		if l.All.Name != "" && it.Group == l.All.Group && it.Confirm == "" {
			out = append(out, i)
		}
	}
	return out
}

func (l List) ticked() (on, total int) {
	members := l.members()
	for _, i := range members {
		if l.Items[i].On {
			on++
		}
	}
	return on, len(members)
}

// toggleAll ticks all members, or unticks them if all are ticked already.
func (l List) toggleAll() {
	on, total := l.ticked()
	for _, i := range l.members() {
		l.Items[i].On = on < total
	}
}

// row returns the mark, the name and the rest of a row.
func (l List) row(i int) (mark, name, about string) {
	if i == allRow {
		on, total := l.ticked()
		mark = "[-]"
		switch on {
		case total:
			mark = "[x]"
		case 0:
			mark = "[ ]"
		}
		return mark, l.All.Name, fmt.Sprintf("%d of %d ticked", on, total)
	}
	mark = "[ ]"
	if l.Items[i].On {
		mark = "[x]"
	}
	return mark, l.Items[i].Name, l.Items[i].About
}

// find returns the rows that contain a text.
func (l List) find(search string) (out []int) {
	search = strings.ToLower(search)
	if len(l.members()) > 0 && strings.Contains(strings.ToLower(l.All.Name), search) {
		out = append(out, allRow)
	}
	for i, it := range l.Items {
		if strings.Contains(strings.ToLower(it.Name+" "+it.About), search) {
			out = append(out, i)
		}
	}
	return out
}

// first returns where a search starts. Who searches means a single row, so the row
// for all is only selected if nothing else was found.
func (l List) first(search string) int {
	if found := l.find(search); search != "" && len(found) > 1 && found[0] == allRow {
		return 1
	}
	return 0
}

// Choose shows the list. It returns the items with their new ticks, or
// ErrCancelled when the user goes back.
func (u *UI) Choose(ctx context.Context, l List) ([]Item, error) {
	l.Items = append([]Item(nil), l.Items...)
	if u.dumb {
		return l.Items, u.chooseNumbers(ctx, l)
	}
	at, top := 0, 0 // Positions among the shown rows, and among the drawn lines.
	search, confirming := "", false
	nameWidth := Width(l.All.Name)
	for _, it := range l.Items {
		if it.About != "" { // Otherwise the name has the whole line.
			nameWidth = max(nameWidth, Width(Clean(it.Name)))
		}
	}
	err := u.session(true, func() error {
		for {
			columns, rows := u.Size()
			shown := l.find(search)
			at = max(0, min(at, len(shown)-1))
			var body []Line
			group, selected := "", 0
			for n, i := range shown {
				if i != allRow && l.Items[i].Group != group {
					group = l.Items[i].Group
					body = append(body, S(Plain, "  "+group))
				}
				pointer, nameStyle := "    ", Plain
				if n == at {
					pointer, nameStyle, selected = "  ❯ ", Accent, len(body)
				}
				mark, name, about := l.row(i)
				style := Plain
				if i != allRow && l.Items[i].On && l.Items[i].Confirm != "" {
					style = Warn
				}
				line := Line{{Accent, pointer}, {style, mark + " "}}
				if about == "" {
					body = append(body, line.Add(nameStyle, name))
					continue
				}
				cells := min(nameWidth, max(12, columns/3))
				body = append(body, append(line, Span{nameStyle, Pad(Cut(name, cells), cells) + "  "}, Span{Dim, about}))
			}
			// Title, blank, body, blank, two lines about the row, keys.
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
				about, style := l.All.Why, Plain
				if i := shown[at]; i != allRow {
					about = l.Items[i].Why
					if confirming {
						about, style = l.Items[i].Confirm+" Press y to confirm, any other key to leave it unticked.", Accent
					}
				}
				for _, text := range twoLines(about, columns-6) {
					view = append(view, S(style, "  "+text))
				}
			}
			title := L("  " + l.Title)
			if search != "" {
				found := "   search: " + search
				title = L(Cut("  "+l.Title, max(0, columns-1-Width(Clean(found))))).Add(Accent, found)
			}
			keys := "↑↓ move · Space tick · type to search · Enter finish · Esc back"
			if columns < 78 {
				keys = "↑↓ · Space tick · Enter finish · Esc back"
			}
			if columns < 58 {
				keys = "Space tick · Enter done · Esc back"
			} else if len(shown) > 0 {
				keys = fmt.Sprintf("%d of %d · ", at+1, len(shown)) + keys
			}
			u.frame(columns, title, view, height+3, S(Dim, "  "+keys))

			k, err := u.next(ctx, columns, rows)
			if err != nil {
				return err
			}
			if confirming && k != keyResize {
				confirming = false
				if k == "y" || k == "Y" {
					l.Items[shown[at]].On = true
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
				if shown[at] == allRow {
					l.toggleAll()
					continue
				}
				it := &l.Items[shown[at]]
				if !it.On && it.Confirm != "" {
					confirming = true
				} else {
					it.On = !it.On
				}
			case keyErase:
				if r := []rune(search); len(r) > 0 {
					search = string(r[:len(r)-1])
					at = l.first(search)
				}
			case keyEsc:
				if search == "" {
					return ErrCancelled
				}
				search = ""
				if len(shown) > 0 { // Stays on the row that was found.
					at = slices.Index(l.find(search), shown[at])
				}
			case keyEnter:
				return nil
			case keyResize, keyOther:
			default:
				search += string(k)
				at = l.first(search)
			}
		}
	})
	return l.Items, err
}

// twoLines wraps text, and shows where it had to cut it.
func twoLines(text string, cells int) []string {
	lines := Wrap(text, cells)
	if len(lines) <= 2 {
		return lines
	}
	return []string{lines[0], Cut(lines[1]+" "+lines[2], cells)}
}

func (u *UI) chooseNumbers(ctx context.Context, l List) error {
	u.PrintWhole(L("  " + l.Title))
	for {
		group := ""
		for _, i := range l.find("") {
			if i != allRow && l.Items[i].Group != group {
				group = l.Items[i].Group
				u.PrintWhole(L("  " + group))
			}
			mark, name, about := l.row(i)
			u.PrintWhole(L(fmt.Sprintf("  %3d) %s %s  %s", i+1, mark, name, about)))
		}
		answer, err := u.line(ctx, "  Type numbers to change, separated by spaces. Enter alone finishes, q goes back:")
		if err != nil {
			return err
		}
		if answer == "" {
			return nil
		}
		if answer == "q" {
			return ErrCancelled
		}
		for _, field := range strings.Fields(answer) {
			n, err := strconv.Atoi(field)
			if err == nil && n == 0 && len(l.members()) > 0 { // The row above number 1.
				l.toggleAll()
				continue
			}
			if err != nil || n < 1 || n > len(l.Items) {
				u.PrintWhole(L("  " + field + " is not one of the numbers."))
				continue
			}
			it := &l.Items[n-1]
			if !it.On && it.Confirm != "" {
				yes, err := u.line(ctx, "  "+it.Confirm+" Type y to confirm:")
				if err != nil {
					return err
				}
				if yes != "y" && yes != "Y" {
					continue
				}
			}
			it.On = !it.On
		}
	}
}
