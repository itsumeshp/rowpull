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
	// Search is more text that a search finds, such as what About leaves out.
	Search string
	On     bool
	// Confirm is a question that must be answered with y before the item is
	// ticked. Empty means that no confirmation is needed.
	Confirm string
}

// List lets somebody tick items. The heading of a group ticks all its items at once.
type List struct {
	Title string
	Why   map[string]string // What to say about the heading of a group, if anything.
	Items []Item            // The items of a group follow each other.
}

// row is a line of the list: the heading of a group, or one item.
type row struct {
	group string
	item  int   // heading for a heading.
	items []int // Of a heading: the items below it that are shown.
}

const heading = -1

// rows returns the headings and items that contain a text. A heading stays if one of
// its items does, and it acts only on those, so nothing changes out of sight.
func (l List) rows(search string) (out []row) {
	search = strings.ToLower(search)
	head := -1
	for i, it := range l.Items {
		if !strings.Contains(strings.ToLower(it.Name+" "+it.About+" "+it.Search), search) {
			continue
		}
		if head < 0 || out[head].group != it.Group {
			head = len(out)
			out = append(out, row{group: it.Group, item: heading})
		}
		out[head].items = append(out[head].items, i)
		out = append(out, row{group: it.Group, item: i})
	}
	return out
}

func (l List) ticked(items []int) (on int) {
	for _, i := range items {
		if l.Items[i].On {
			on++
		}
	}
	return on
}

// toggle ticks all items, or unticks them if all are ticked already. An item that
// needs a confirmation is never ticked here, only unticked.
func (l List) toggle(items []int) {
	free := slices.DeleteFunc(slices.Clone(items), func(i int) bool { return l.Items[i].Confirm != "" })
	if l.ticked(free) < len(free) {
		for _, i := range free {
			l.Items[i].On = true
		}
		return
	}
	for _, i := range items {
		l.Items[i].On = false
	}
}

// texts returns the mark, the name and the rest of a row.
func (l List) texts(r row) (mark, name, about string) {
	if r.item == heading {
		on := l.ticked(r.items)
		mark = "[-]"
		switch on {
		case len(r.items):
			mark = "[x]"
		case 0:
			mark = "[ ]"
		}
		return mark, r.group, fmt.Sprintf("%d of %d ticked", on, len(r.items))
	}
	mark = "[ ]"
	if l.Items[r.item].On {
		mark = "[x]"
	}
	return mark, l.Items[r.item].Name, l.Items[r.item].About
}

// start returns where a search starts. Who searches means a single item, not the
// heading above it.
func start(search string) int {
	if search != "" {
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
	nameWidth := 0
	for _, it := range l.Items {
		if it.About != "" { // Otherwise the name has the whole line.
			nameWidth = max(nameWidth, Width(Clean(it.Name)))
		}
	}
	err := u.session(true, func() error {
		for {
			columns, rows := u.Size()
			shown := l.rows(search)
			at = max(0, min(at, len(shown)-1))
			var body []Line
			selected := 0
			cells := min(nameWidth, max(12, columns/3))
			for n, r := range shown {
				pointer, nameStyle := "    ", Plain
				if n == at {
					pointer, nameStyle, selected = "  ❯ ", Accent, len(body)
				}
				mark, name, about := l.texts(r)
				style := Plain
				if r.item != heading && l.Items[r.item].On && l.Items[r.item].Confirm != "" {
					style = Warn
				}
				if r.item == heading {
					body = append(body, Line{{Accent, pointer}, {style, mark + " "}, {nameStyle, Pad(name, cells+2) + "  "}, {Dim, about}})
					continue
				}
				line := Line{{Accent, pointer + "  "}, {style, mark + " "}}
				if about == "" {
					body = append(body, line.Add(nameStyle, name))
					continue
				}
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
				r := shown[at]
				about, style := l.Why[r.group], Plain
				if about == "" {
					about = "Space ticks or unticks all rows below this heading."
				}
				if r.item != heading {
					about = l.Items[r.item].Why
					if confirming {
						about, style = l.Items[r.item].Confirm+" Press y to confirm, any other key to leave it unticked.", Accent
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
			keys := "↑↓ move · Tab next group · Space tick · type to search · Enter finish · Esc back"
			if columns < 100 {
				keys = "↑↓ Tab · Space tick · type to search · Enter finish · Esc back"
			}
			if columns < 78 {
				keys = "↑↓ Tab · Space tick · Enter finish · Esc back"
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
					l.Items[shown[at].item].On = true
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
			case keyTab: // The last group is followed by the first.
				at++
				for at < len(shown) && shown[at].item != heading {
					at++
				}
				if at >= len(shown) {
					at = 0
				}
			case keyBackTab:
				for at--; at > 0 && shown[at].item != heading; {
					at--
				}
			case keySpace:
				if len(shown) == 0 {
					continue
				}
				if shown[at].item == heading {
					l.toggle(shown[at].items)
					continue
				}
				it := &l.Items[shown[at].item]
				if !it.On && it.Confirm != "" {
					confirming = true
				} else {
					it.On = !it.On
				}
			case keyErase:
				if r := []rune(search); len(r) > 0 {
					search = string(r[:len(r)-1])
					at = start(search)
				}
			case keyEsc:
				if search == "" {
					return ErrCancelled
				}
				search = ""
				if len(shown) > 0 { // Stays on the row that was found.
					was := shown[at]
					at = slices.IndexFunc(l.rows(search), func(r row) bool { return r.group == was.group && r.item == was.item })
				}
			case keyEnter:
				return nil
			case keyResize, keyOther:
			default:
				search += string(k)
				at = start(search)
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
		var heads []row // Chosen with a letter, the items with a number.
		for _, r := range l.rows("") {
			mark, name, about := l.texts(r)
			if r.item == heading {
				u.PrintWhole(L(fmt.Sprintf("  %3c) %s %s  %s", 'a'+len(heads), mark, name, about)))
				heads = append(heads, r)
				continue
			}
			u.PrintWhole(L(fmt.Sprintf("  %3d)   %s %s  %s", r.item+1, mark, name, about)))
		}
		answer, err := u.line(ctx, "  Type numbers to change, or letters for whole groups, separated by spaces. Enter alone finishes, q goes back:")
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
			if at := int(field[0]) - 'a'; len(field) == 1 && at >= 0 && at < len(heads) {
				l.toggle(heads[at].items)
				continue
			}
			n, err := strconv.Atoi(field)
			if err != nil || n < 1 || n > len(l.Items) {
				u.PrintWhole(L("  " + field + " is not in the list."))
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
