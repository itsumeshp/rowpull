package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/ui"
)

// errBack says that somebody left the list to get back to the question before it.
var errBack = errors.New("back to the question")

// careTitles are the groups of the list, in its order.
var careTitles = map[policy.Care]string{
	policy.AppData:        "App data",
	policy.CheckFirst:     "Check these",
	policy.LikelyPersonal: "Personal, hidden for safety",
}

// topicWhy says what to think about before the real values of a column are copied.
var topicWhy = map[policy.Topic]string{
	policy.Labels:   "Harmless for a product, personal for a human.",
	policy.Content:  "It can hold anything that people typed.",
	policy.Files:    "A path or address can contain a name or a secret token.",
	policy.Settings: "It can hold a coupon, a token or a name.",
	policy.Times:    "A hidden date moves by up to 180 days, together with all others. The time of day stays.",
	policy.Keys:     "Links join these columns, so they change together.",
}

// tick is a row of the list: columns that are shown or hidden together.
type tick struct {
	q    policy.Question
	care policy.Care
	on   bool // At the start.
}

func (t tick) why() string {
	switch {
	case t.care == policy.LikelyPersonal && t.q.Topic == policy.Keys:
		return "The name of the column or table suggests personal or secret data. " + topicWhy[policy.Keys]
	case t.care == policy.LikelyPersonal:
		return "The name of the column or table suggests personal or secret data."
	case t.care == policy.AppData:
		return "Name and type look like app data. The values were not looked at."
	}
	return topicWhy[t.q.Topic]
}

func (t tick) item(why string) ui.Item {
	it := ui.Item{Group: careTitles[t.care], Name: t.q.Column, About: typeOf(t.q) + " in " + tablesOf(t.q, false), Why: why, On: t.on}
	it.Search = tablesOf(t.q, true)
	if len(t.q.Refs) > 3 { // The row does not name them all.
		it.Why += " In " + tablesOf(t.q, true) + "."
	}
	if t.care == policy.LikelyPersonal {
		it.Confirm = t.q.Column + " looks personal. Copy its real values?"
	}
	return it
}

// part is a group of columns on the screen before anything is saved.
type part struct {
	title string
	names []string
}

const hiddenPart = "Hidden from now on"

func realPart(care policy.Care) string {
	if care == policy.LikelyPersonal {
		return "Real values that look personal"
	}
	return "Real values"
}

// addPart adds columns to the part with this title. The personal ones come first.
func addPart(parts []part, title string, refs []schema.ColumnRef) []part {
	at := slices.IndexFunc(parts, func(p part) bool { return p.title == title })
	if at < 0 {
		at = len(parts)
		if title == realPart(policy.LikelyPersonal) {
			at = 0
		}
		parts = slices.Insert(parts, at, part{title: title})
	}
	for _, ref := range refs {
		parts[at].names = append(parts[at].names, ref.String())
	}
	return parts
}

// chooseTicks shows the list, and then every column that the ticks change. Nothing is
// saved before somebody has seen that. changes gets the items with their new ticks. If
// it returns nothing, there is nothing to confirm.
func chooseTicks(ctx context.Context, env Env, title string, items []ui.Item, changes func([]ui.Item) []part) ([]ui.Item, error) {
	list := ui.List{Title: title, Items: items, Why: map[string]string{
		careTitles[policy.CheckFirst]:     "rowpull cannot tell whether these are personal. Space ticks or unticks all rows below this heading.",
		careTitles[policy.LikelyPersonal]: "Personal data is ticked one by one, so that none is copied by accident. Space here only unticks all.",
	}}
	for {
		after, err := env.UI.Choose(ctx, list)
		if errors.Is(err, ui.ErrCancelled) {
			return nil, errBack
		}
		if err != nil {
			return nil, err
		}
		parts := changes(after)
		if len(parts) == 0 {
			return after, nil
		}
		for i := range parts {
			slices.Sort(parts[i].names)
		}
		page := func() []ui.Line {
			columns, rows := env.UI.Size()
			return confirmPage(parts, columns, rows)
		}
		at, err := env.UI.Ask(ctx, ui.Menu{Question: "Is this right?", Leave: "go back", Full: true, Page: page,
			Options: []ui.Option{
				{Label: "Save", About: "The choices go into rowpull.json."},
				{Label: "Go back to the list", About: "Your ticks stay as they are."},
				{Label: "Cancel", About: "Nothing is written."},
			},
			Details: func() (string, []ui.Line) {
				columns, _ := env.UI.Size()
				return "All columns", confirmDetails(parts, columns)
			}})
		switch {
		case errors.Is(err, ui.ErrCancelled), err == nil && at == 1:
			list.Items = after
			continue
		case err != nil:
			return nil, err
		case at == 2:
			return nil, ui.ErrCancelled
		}
		return after, nil
	}
}

func (p part) heading() ui.Line {
	line := ui.Line{{Text: "  "}}
	if p.title == realPart(policy.LikelyPersonal) {
		line = line.Add(ui.Warn, "! ")
	}
	return line.Add(ui.Plain, fmt.Sprintf("%s (%d)", p.title, len(p.names)))
}

// confirmPage lists the columns above the last question. What does not fit is counted.
func confirmPage(parts []part, columns, rows int) []ui.Line {
	// The question takes 7 lines, this page 4 without the columns, and one stays free.
	room := rows - 12 - len(parts)
	all := make([][]nameRow, len(parts))
	need := 0
	for i, p := range parts {
		all[i] = nameRows(p.names, columns)
		for _, r := range all[i] {
			need += len(r.lines)
		}
	}
	shown := make([]int, len(parts))
	more := 0
	if need > room {
		room-- // For the number of the others.
		for _, p := range parts {
			more += len(p.names)
		}
		// Every part gets a line before one gets a second.
		for grew := true; grew; {
			grew = false
			for i := range parts {
				if shown[i] == len(all[i]) || len(all[i][shown[i]].lines) > room {
					continue
				}
				r := all[i][shown[i]]
				shown[i], room, more, grew = shown[i]+1, room-len(r.lines), more-r.names, true
			}
		}
	} else {
		for i := range parts {
			shown[i] = len(all[i])
		}
	}
	out := []ui.Line{nil, ui.L("  Check this before it is saved."), nil}
	for i, p := range parts {
		out = append(out, p.heading())
		for _, r := range all[i][:shown[i]] {
			for _, text := range r.lines {
				out = append(out, ui.L("    "+text))
			}
		}
	}
	if more > 0 {
		out = append(out, ui.S(ui.Dim, fmt.Sprintf("  + %d more (d lists them)", more)))
	}
	return append(out, nil)
}

func confirmDetails(parts []part, columns int) []ui.Line {
	var out []ui.Line
	for i, p := range parts {
		if i > 0 {
			out = append(out, nil)
		}
		out = append(out, p.heading())
		for _, name := range p.names {
			out = append(out, wrapped(name, columns)...)
		}
	}
	return out
}

// nameRow is one name on one or more lines, or several names on one line.
type nameRow struct {
	lines []string
	names int
}

// nameRows puts names next to each other as far as there is room. None is cut.
func nameRows(names []string, columns int) []nameRow {
	cells, widest := columns-6, 0
	for _, name := range names {
		widest = max(widest, ui.Width(ui.Clean(name)))
	}
	var out []nameRow
	if beside := (cells + 2) / (widest + 2); beside > 1 {
		for some := range slices.Chunk(names, beside) {
			line := ""
			for i, name := range some {
				if i > 0 {
					line += "  "
				}
				line += ui.Pad(ui.Clean(name), widest)
			}
			out = append(out, nameRow{lines: []string{strings.TrimRight(line, " ")}, names: len(some)})
		}
		return out
	}
	for _, name := range names {
		out = append(out, nameRow{lines: ui.Wrap(name, cells), names: 1})
	}
	return out
}
