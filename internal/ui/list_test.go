package ui

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func testList() List {
	return List{Title: "Tick", All: All{Group: "App", Name: "All app data", Why: "All of them."}, Items: []Item{
		{Group: "App", Name: "color", About: "varchar in themes", On: true},
		{Group: "App", Name: "status", About: "varchar in orders", On: true},
		{Group: "App", Name: "odd", About: "varchar in orders", Confirm: "odd looks personal."}, // Must not happen, and must not matter.
		{Group: "Check", Name: "title", About: "varchar in posts", On: true},
		{Group: "Personal", Name: "email", About: "varchar in users", Confirm: "email looks personal."},
	}}
}

func ticks(items []Item) string {
	var on []string
	for _, it := range items {
		if it.On {
			on = append(on, it.Name)
		}
	}
	return strings.Join(on, " ")
}

func TestListTicks(t *testing.T) {
	const down = "\x1b[B"
	for name, tt := range map[string]struct {
		keys, want string
		shows      []string
	}{
		"nothing":                      {"\r", "color status title", []string{"[x] All app data", "2 of 2 ticked"}},
		"all off":                      {" \r", "title", []string{"[ ] All app data", "0 of 2 ticked"}},
		"all off and on":               {"  \r", "color status title", nil},
		"one off":                      {down + " \r", "status title", []string{"[-] All app data", "1 of 2 ticked"}},
		"partial ticks all":            {down + " \x1b[A \r", "color status title", []string{"[-] All app data"}},
		"one by one":                   {down + " " + down + " \r", "title", []string{"[-] All app data", "[ ] All app data"}},
		"a search finds single rows":   {"a \x7f\r", "status title", []string{"search: a"}},
		"a search for the row for all": {"all \r", "title", []string{"[ ] All app data"}},
		"a search with one hit":        {"title \r", "color status", nil},
		"no":                           {"email n\r", "color status title", []string{"email looks personal. Press y"}},
		"yes":                          {"email y\r", "color status title email", []string{"[x] email"}},
	} {
		t.Run(name, func(t *testing.T) {
			var out buffer
			got, err := New(Config{In: strings.NewReader(tt.keys), Out: &out, Unicode: true}).Choose(context.Background(), testList())
			if err != nil || ticks(got) != tt.want {
				t.Errorf("ticked %q, want %q (%v)", ticks(got), tt.want, err)
			}
			for _, text := range tt.shows {
				if !strings.Contains(out.String(), text) {
					t.Errorf("no %q in %q", text, out.String())
				}
			}
		})
	}
}

func TestListWithoutItsGroup(t *testing.T) {
	l := testList()
	l.Items = l.Items[3:]
	for _, dumb := range []bool{true, false} {
		var out buffer
		got, err := New(Config{In: strings.NewReader("\r\n"), Out: &out, Dumb: dumb}).Choose(context.Background(), l)
		if err != nil || ticks(got) != "title" || strings.Contains(out.String(), "All app data") {
			t.Errorf("%q %v:\n%s", ticks(got), err, out.String())
		}
	}
}

func TestListWithNumbers(t *testing.T) {
	for keys, want := range map[string]string{
		"\n":                  "color status title",
		"0\n\n":               "title",
		"1\n0\n\n":            "color status title",
		"0 1 9 -1 x\n\n":      "color title",
		"5\nn\n\n":            "color status title",
		"5\ny\n0\n\n":         "title email",
		"4 5\ny\n0\n4\n4\n\n": "email",
	} {
		var out buffer
		got, err := New(Config{In: strings.NewReader(keys), Out: &out, Dumb: true}).Choose(context.Background(), testList())
		if err != nil || ticks(got) != want {
			t.Errorf("%q: ticked %q, want %q (%v)", keys, ticks(got), want, err)
		}
		if !strings.Contains(out.String(), "    0) [x] All app data  2 of 2 ticked\n  App\n    1) [x] color  varchar in themes\n") || strings.Contains(out.String(), "\x1b") {
			t.Errorf("unexpected list:\n%s", out.String())
		}
	}
	if _, err := New(Config{In: strings.NewReader("0\nq\n"), Out: &buffer{}, Dumb: true}).Choose(context.Background(), testList()); !errors.Is(err, ErrCancelled) {
		t.Errorf("q: %v", err)
	}
}

func TestTwoLines(t *testing.T) {
	if got := twoLines(strings.Repeat("word ", 30), 20); len(got) != 2 || !strings.HasSuffix(got[1], "…") {
		t.Errorf("got %q", got)
	}
}
