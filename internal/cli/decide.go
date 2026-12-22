package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/source"
)

// pageSize limits how many names one answer can decide, so that the whole list
// is visible when somebody answers for all of it.
const pageSize = 25

// topicText says how a group of columns is asked about.
var topicText = map[policy.Topic]struct {
	title, why string
	maskFirst  bool // Enter means mask. Keep is never a default.
	keepAll    bool // All of them can be kept with one answer.
}{
	policy.Times: {"Times", "They say when something happened. A mask moves each by some days, so their order is lost.", false, true},
	policy.Settings: {"Types, states and codes", "The app often needs the real value. Mask those that people fill in or that identify somebody.",
		false, true},
	policy.Labels:   {"Names and titles", "Harmless for a product, personal for a human. Not sure? Mask.", true, true},
	policy.Files:    {"Links and files", "A path or address can contain a name or a secret token. Not sure? Mask.", true, true},
	policy.Content:  {"Text and data", "They can hold anything that people typed. Not sure? Mask.", true, true},
	policy.Personal: {"Probably personal", "The name suggests personal data, but no mask is clearly the right one.", true, false},
	policy.Keys:     {"Columns that belong together", "Relations join them, so each group gets one answer.", false, false},
}

// oneOff connects for each evaluation. While somebody thinks about a question,
// no transaction stays open on the source.
type oneOff struct{ dsn string }

func (o oneOff) Eval(ctx context.Context, t *schema.Table, cols []int, rows [][]schema.Value, exprs []string) ([][]schema.Value, error) {
	snap, err := source.Open(ctx, o.dsn)
	if err != nil {
		return nil, err
	}
	defer func() { _ = snap.Close() }() // Read-only, nothing can be lost.
	return snap.Eval(ctx, t, cols, rows, exprs)
}

// page is a group of questions that can be answered together.
type page struct {
	topic     policy.Topic
	title     string
	first     int // Number of the first question, from 0.
	questions []policy.Question
}

func pages(questions []policy.Question) []page {
	var out []page
	for i := 0; i < len(questions); {
		end := i + 1
		for end < len(questions) && questions[end].Topic == questions[i].Topic {
			end++
		}
		parts := (end - i + pageSize - 1) / pageSize
		for part := range parts {
			p := page{topic: questions[i].Topic, title: topicText[questions[i].Topic].title, first: i + part*pageSize}
			p.questions = questions[p.first:min(p.first+pageSize, end)]
			if parts > 1 {
				p.title += fmt.Sprintf(", part %d of %d", part+1, parts)
			}
			out = append(out, p)
		}
		i = end
	}
	return out
}

// place is a position in the questions. item is -1 for the page as a whole.
type place struct{ page, item int }

// decider asks for all undecided columns of some tables. Every answer is saved
// at once, so that stopping never loses one.
type decider struct {
	ask   *prompter
	sc    *schema.Schema
	proj  *project
	ev    mask.Evaluator
	pages []page
	total int
}

// decide returns how many columns are still undecided. The error is errQuit or
// errInterrupted when the user stops.
func decide(ctx context.Context, ask *prompter, sc *schema.Schema, proj *project, tables []string, ev mask.Evaluator) error {
	questions := proj.Policy.Questions(sc, tables)
	d := &decider{ask: ask, sc: sc, proj: proj, ev: ev, pages: pages(questions), total: len(questions)}
	return d.run(ctx)
}

func (d *decider) run(ctx context.Context) error {
	type past struct {
		at     place
		policy *policy.Policy
	}
	var history []past
	at := place{0, -1}
	for at.page < len(d.pages) {
		pg := d.pages[at.page]
		if at.item < 0 && len(pg.questions) == 1 {
			at.item = 0
		}
		answer, err := d.show(ctx, pg, at.item)
		if err != nil {
			return err
		}
		if answer == "quit" {
			return errQuit
		}
		if answer == "back" {
			if len(history) == 0 {
				d.ask.say("  This is the first question.")
				continue
			}
			last := history[len(history)-1]
			history = history[:len(history)-1]
			at, d.proj.Policy = last.at, last.policy
			if err := d.proj.save(); err != nil {
				return err
			}
			continue
		}
		before := past{at, d.proj.Policy.Clone()}
		if answer == "one by one" {
			history = append(history, before)
			at.item = 0
			continue
		}
		questions := pg.questions
		if at.item >= 0 {
			questions = questions[at.item : at.item+1]
		}
		if answer != "skip" {
			problems, err := d.apply(ctx, questions, answer)
			if err != nil {
				return err
			}
			if len(problems) > 0 {
				d.proj.Policy = before.policy
				d.ask.say("  That does not work, nothing was changed:\n    %s", strings.Join(problems, "\n    "))
				continue
			}
			if err := d.proj.save(); err != nil {
				return err
			}
		}
		history = append(history, before)
		if at.item >= 0 && at.item+1 < len(pg.questions) {
			at.item++
		} else {
			at = place{at.page + 1, -1}
		}
	}
	return nil
}

// apply changes the policy and returns what is wrong with the result.
func (d *decider) apply(ctx context.Context, questions []policy.Question, answer string) ([]string, error) {
	before, err := broken(ctx, d.ev, d.sc, d.proj.Policy)
	if err != nil {
		return nil, err
	}
	for _, q := range questions {
		if answer == "keep" {
			d.proj.Policy.Answer(q, mask.Decision{Action: mask.Keep})
			continue
		}
		for _, ref := range d.proj.Policy.AnswerMask(d.sc, q) {
			d.ask.say("  No mask fits %s, so it stays undecided.", ref)
		}
	}
	after, err := broken(ctx, d.ev, d.sc, d.proj.Policy)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(after, func(p string) bool { return slices.Contains(before, p) }), nil
}

// broken lists the problems that are more than a missing decision.
func broken(ctx context.Context, ev mask.Evaluator, sc *schema.Schema, pol *policy.Policy) ([]string, error) {
	problems, err := policy.Check(ctx, ev, sc, pol)
	if err != nil {
		return nil, fmt.Errorf("check policy: %w", err)
	}
	var out []string
	for _, p := range problems {
		if !p.Open() {
			out = append(out, p.String())
		}
	}
	return out, nil
}

func (d *decider) show(ctx context.Context, pg page, item int) (string, error) {
	text := topicText[pg.topic]
	number := fmt.Sprintf("%d of %d", pg.first+1+max(item, 0), d.total)
	if item < 0 {
		number = fmt.Sprintf("%d to %d of %d", pg.first+1, pg.first+len(pg.questions), d.total)
	}
	d.ask.say("\n[%s] %s\n  %s", number, pg.title, text.why)
	questions := pg.questions
	if item >= 0 {
		questions = questions[item : item+1]
	}
	width, typeWidth := 0, 0
	for _, q := range questions {
		width, typeWidth = max(width, len(q.Column)), max(typeWidth, len(typeOf(q)))
	}
	fits := false
	for _, q := range questions {
		would := "no mask fits"
		if m, ok := policy.MaskFor(d.sc, q.Refs); ok {
			would, fits = "mask: "+string(m.Action), true
		} else if len(q.Refs) > 1 {
			would, fits = "mask: by type", true
		}
		d.ask.say("    %-*s  %-*s  %-15s  in %s", width, q.Column, typeWidth, typeOf(q), would, tablesOf(q, item >= 0))
	}
	fallback := ""
	var options []option
	if fits {
		options = append(options, option{word: "mask"})
		if text.maskFirst {
			fallback = "mask"
		}
	}
	if item >= 0 || text.keepAll {
		options = append(options, option{word: "keep"})
	}
	if item < 0 {
		options[0].hint = "all"
		if len(options) > 1 {
			options[1].hint = "all"
		}
		options = append(options, option{word: "one by one"})
	}
	return d.ask.choose(ctx, fallback, append(options, option{word: "skip"}, option{word: "back"}, option{word: "quit"})...)
}

func typeOf(q policy.Question) string {
	first := q.Refs[0].Column().DataType
	for _, ref := range q.Refs {
		if ref.Column().DataType != first {
			return first + ", ..."
		}
	}
	return first
}

func tablesOf(q policy.Question, all bool) string {
	var names []string
	for _, ref := range q.Refs {
		name := ref.Table.Name
		if ref.Column().Name != q.Column {
			name = ref.String() // Related columns can have different names.
		}
		names = append(names, name)
	}
	if !all && len(names) > 3 {
		return fmt.Sprintf("%s and %d more", strings.Join(names[:2], ", "), len(names)-2)
	}
	return strings.Join(names, ", ")
}

// stopped tells what happens to the answers when the user leaves.
func stopped(err error) bool { return errors.Is(err, errQuit) || errors.Is(err, errInterrupted) }
