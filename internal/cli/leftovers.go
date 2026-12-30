package cli

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/leak"
	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

// checkLeftovers fails when a value that is about to be written contains an
// original of a masked column, or is personal data by its format. It says what was not
// compared, so that a pass does not promise too much. warned are the columns that
// have a warning because of their name.
func checkLeftovers(original, written *slice.Result, decisions mask.Decisions, warned []schema.ColumnRef, dryRun, detail bool, stdout io.Writer, v *view) error {
	report := leak.Check(original, written, decisions)
	common, uncompared, encrypted := report.Totals()
	blocking := report.Blocking()
	shapes := leak.Shapes(written, decisions)
	if dryRun {
		if err := errors.Join(printLeftovers(stdout, report), printShapes(stdout, shapes)); err != nil {
			return err
		}
	}
	var personal []leak.Shape
	for _, s := range shapes {
		found := slices.ContainsFunc(blocking, func(f leak.Finding) bool { return f.Column == s.Column })
		switch {
		case found, s.Clear() && !s.Allowed: // What is asked about a column names all that is in it.
			personal = append(personal, s)
		case s.Clear() || !slices.Contains(warned, s.Column):
			v.warn("warning: "+shapeText(s)+". "+markAdvice, fmt.Sprintf("%s holds %s, and is copied as it is. %s", s.Column, shapeKinds(s), markAdvice))
		}
	}
	for _, f := range report.Findings {
		if f.Allowed {
			v.warn(fmt.Sprintf("warning: %s, accepted by allow_leftovers", f),
				fmt.Sprintf("%s still shows values that are hidden in %s. You allowed this.", f.Column, strings.Join(f.Sources, ", ")))
		}
	}
	if skipped := common + uncompared + encrypted; !detail && len(blocking) == 0 && skipped > 0 {
		v.note(fmt.Sprintf("note: %d masked value(s) are too short, too common or encrypted, so kept columns were not searched for them (--verbose)", skipped))
	}
	if detail {
		v.note(fmt.Sprintf("leftover check: looked for %d original value(s) of masked columns, %d column(s) hold some. "+
			"Not looked for: %d too short or too common, %d dates and small numbers, %d encrypted", report.Compared, len(report.Findings), common, uncompared, encrypted))
	}
	if len(blocking) == 0 && len(personal) == 0 {
		return nil
	}
	e := &leftoverError{findings: blocking, shapes: personal}
	var why, plain []string
	if len(blocking) > 0 {
		var lines []string
		for _, f := range blocking {
			lines = append(lines, "  "+f.String())
		}
		list := strings.Join(lines, "\n")
		why = append(why, "Hide these columns as well, or allow them with allow_leftovers:\n"+list)
		plain = append(plain, "these columns still hold values that the policy masks elsewhere, nothing was exported:\n"+list+
			"\nmask them as well. If a match is harmless, accept it for that kept column with "+`{"action": "keep", "allow_leftovers": true}`)
	}
	if len(personal) > 0 {
		var lines []string
		for _, s := range personal {
			lines = append(lines, "  "+shapeText(s))
		}
		list := strings.Join(lines, "\n")
		why = append(why, "Hide these columns, or accept them with personal:\n"+list)
		plain = append(plain, "these kept columns hold personal data, nothing was exported:\n"+list+
			"\nmask them. If the real values are wanted or harmless, accept that for the column with "+`{"action": "keep", "personal": true}`)
	}
	e.stop = stop{what: e.title(), why: "Nothing was exported. " + strings.Join(why, "\n"), plain: errors.New(strings.Join(plain, "\n"))}
	return e
}

func shapeText(s leak.Shape) string {
	var parts []string
	for _, k := range s.Kinds {
		parts = append(parts, fmt.Sprintf("%d row(s) with %s", k.Rows, kindText(k)))
	}
	return fmt.Sprintf("%s (keep): %s", s.Column, strings.Join(parts, ", "))
}

// shapeKinds is the same for a person.
func shapeKinds(s leak.Shape) string {
	var parts []string
	for _, k := range s.Kinds {
		parts = append(parts, fmt.Sprintf("%s in %s", kindText(k), count(k.Rows, "row")))
	}
	return strings.Join(parts, ", ")
}

func kindText(k leak.ShapeKind) string {
	if k.Clear {
		return k.Name
	}
	return "what looks like " + k.Name
}

func printShapes(w io.Writer, shapes []leak.Shape) error {
	var b strings.Builder
	b.WriteString("\nPERSONAL DATA IN KEPT COLUMNS:")
	if len(shapes) == 0 {
		b.WriteString(" none found")
	}
	b.WriteString("\n")
	for _, s := range shapes {
		b.WriteString("  " + shapeText(s) + "\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// leftoverError carries what was found, so that a terminal can ask about it.
type leftoverError struct {
	findings []leak.Finding
	shapes   []leak.Shape
	stop
}

func (e *leftoverError) title() string {
	if len(e.findings) == 0 {
		return "A visible column holds personal data."
	}
	return "A hidden value can still be read in another column."
}

func (e *leftoverError) Unwrap() error { return &e.stop }

func printLeftovers(w io.Writer, r *leak.Report) error {
	var b strings.Builder
	b.WriteString("\nLEFTOVERS:")
	if len(r.Findings) == 0 {
		b.WriteString(" none found")
	}
	b.WriteString("\n")
	for _, f := range r.Findings {
		b.WriteString("  " + f.String())
		if f.Allowed {
			b.WriteString(", accepted by allow_leftovers")
		}
		b.WriteString("\n")
	}
	if len(r.Skipped) > 0 {
		b.WriteString("Values that were not looked for:\n")
	}
	for _, s := range r.Skipped {
		fmt.Fprintf(&b, "  %s: %d too short or too common, %d dates and small numbers, %d encrypted\n", s.Column, s.Common, s.Uncompared, s.Encrypted)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// warnEncrypted points at values that only the source application can read.
func warnEncrypted(res *slice.Result, sc *schema.Schema, pol *policy.Policy, v *view) {
	var decisions mask.Decisions
	if pol != nil {
		decisions = pol.Decisions(sc)
	}
	for _, ref := range leak.Encrypted(res) {
		var problem string
		switch d := decisions[ref]; {
		case d.Action == mask.Null || d.Action == mask.Fixed:
			continue
		case d.Masks():
			problem = fmt.Sprintf("%s makes the application fail when it decrypts them", d.Action)
		default:
			problem = "a copy can be read only with the APP_KEY of the source"
		}
		advice := "use null"
		if !ref.Column().Nullable {
			advice = "the column is NOT NULL, so use fixed with a value that your local application has encrypted"
		}
		plain := fmt.Sprintf("warning: %s holds values encrypted by Laravel, and %s; %s", ref, problem, advice)
		v.warn(plain, fmt.Sprintf("%s holds values encrypted by Laravel: %s. In rowpull.json, %s.", ref, problem, advice))
	}
}
