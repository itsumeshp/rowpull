package ui

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func testList() List {
	return List{Title: "Tick", Why: map[string]string{"Personal": "One by one."}, Items: []Item{
		{Group: "App", Name: "color", About: "varchar in themes", On: true},
		{Group: "App", Name: "status", About: "varchar in orders", On: true},
		{Group: "App", Name: "odd", About: "varchar in orders", Confirm: "odd looks personal."}, // Must not happen, and is never ticked with the others.
		{Group: "Check", Name: "title", About: "varchar in posts and 3 more", Search: "posts, pages, news", On: true},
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
		"nothing":                       {"\r", "color status title", []string{"[-] App", "2 of 3 ticked", "[x] Check", "[ ] Personal", "0 of 1 ticked"}},
		"group off":                     {" \r", "title", []string{"[ ] App", "0 of 3 ticked"}},
		"group off and on":              {"  \r", "color status title", nil},
		"one off":                       {down + " \r", "status title", []string{"1 of 3 ticked"}},
		"partial ticks all":             {down + " \x1b[A \r", "color status title", nil},
		"next group":                    {"\t \r", "color status", []string{"[ ] Check"}},
		"round and back":                {"\t\t\t\x1b[Z\t \r", "color status", nil},
		"previous group":                {"\t\t\x1b[Z \r", "color status", nil},
		"personal stays":                {"\t\t \r", "color status title", []string{"One by one."}},
		"personal off":                  {"email y\x1b[A \r", "color status title", []string{"[x] email", "1 of 1 ticked"}},
		"a search finds single items":   {"color \r", "status title", []string{"search: color"}},
		"a heading takes what is shown": {"themes\x1b[A \r", "status title", []string{"1 of 1 ticked"}},
		"a search in hidden tables":     {"pages \r", "color status", nil},
		"no":                            {"email n\r", "color status title", []string{"email looks personal. Press y"}},
		"yes":                           {"email y\r", "color status title email", []string{"[x] email"}},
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

func TestListWithNumbers(t *testing.T) {
	for keys, want := range map[string]string{
		"\n":               "color status title",
		"a\n\n":            "title",
		"1\na\n\n":         "color status title",
		"b 1 9 0 -1 x\n\n": "status",
		"c\n\n":            "color status title",
		"5\nn\n\n":         "color status title",
		"5\ny\na\n\n":      "title email",
		"5\ny\nc\n\n":      "color status title",
	} {
		var out buffer
		got, err := New(Config{In: strings.NewReader(keys), Out: &out, Dumb: true}).Choose(context.Background(), testList())
		if err != nil || ticks(got) != want {
			t.Errorf("%q: ticked %q, want %q (%v)", keys, ticks(got), want, err)
		}
		if !strings.Contains(out.String(), "    a) [-] App  2 of 3 ticked\n    1)   [x] color  varchar in themes\n") || strings.Contains(out.String(), "\x1b") {
			t.Errorf("unexpected list:\n%s", out.String())
		}
	}
	if _, err := New(Config{In: strings.NewReader("a\nq\n"), Out: &buffer{}, Dumb: true}).Choose(context.Background(), testList()); !errors.Is(err, ErrCancelled) {
		t.Errorf("q: %v", err)
	}
}

func TestTwoLines(t *testing.T) {
	if got := twoLines(strings.Repeat("word ", 30), 20); len(got) != 2 || !strings.HasSuffix(got[1], "…") {
		t.Errorf("got %q", got)
	}
}
