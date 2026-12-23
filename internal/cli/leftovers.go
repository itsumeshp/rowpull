package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/itsumeshp/rowpull/internal/leak"
	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

// checkLeftovers fails when a value that is about to be written contains an
// original of a masked column. It says what was not compared, so that a pass does
// not promise too much.
func checkLeftovers(original, written *slice.Result, decisions mask.Decisions, dryRun, detail bool, stdout io.Writer, v *view) error {
	report := leak.Check(original, written, decisions)
	common, uncompared, encrypted := report.Totals()
	blocking := report.Blocking()
	if dryRun {
		if err := printLeftovers(stdout, report); err != nil {
			return err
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
	if len(blocking) == 0 {
		return nil
	}
	lines := make([]string, len(blocking))
	for i, f := range blocking {
		lines[i] = "  " + f.String()
	}
	return &leftoverError{blocking, stop{
		what: "A hidden value can still be read in another column.",
		why:  "Nothing was exported. Hide these columns as well, or allow them with allow_leftovers:\n" + strings.Join(lines, "\n"),
		plain: errors.New("these columns still hold values that the policy masks elsewhere, nothing was exported:\n" +
			strings.Join(lines, "\n") + "\nmask them as well. If a match is harmless, accept it for that kept column with " +
			`{"action": "keep", "allow_leftovers": true}`)}}
}

// leftoverError carries the findings, so that a terminal can ask about them.
type leftoverError struct {
	findings []leak.Finding
	stop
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
