package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/ui"
)

func text(lines []ui.Line) string {
	var b strings.Builder
	for _, l := range lines {
		for _, s := range l {
			b.WriteString(s.Text)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// Every column is on the page, or counted and in the details.
func TestConfirmPageHidesNothing(t *testing.T) {
	long := strings.Repeat("t", 64) + "." + strings.Repeat("c", 64)
	for _, n := range []int{1, 5, 40, 300} {
		for _, extra := range []string{"", long} {
			for _, size := range [][2]int{{80, 24}, {120, 40}, {40, 12}, {20, 6}} {
				parts := []part{{title: realPart(policy.LikelyPersonal), names: []string{"users.phone"}}, {title: realPart(policy.AppData)}}
				for i := range n {
					parts[1].names = append(parts[1].names, fmt.Sprintf("table_%d.column_%d_", i, i))
				}
				if extra != "" {
					parts[1].names = append(parts[1].names, extra)
				}
				lines := confirmPage(parts, size[0], size[1])
				page := text(lines)
				flat := strings.NewReplacer("\n", "", " ", "").Replace(page)
				shown, total := 0, 0
				for _, p := range parts {
					for _, name := range p.names {
						total++
						if strings.Contains(flat, name) {
							shown++
						}
					}
				}
				if rest := fmt.Sprintf("+ %d more (d lists them)", total-shown); (shown < total) != strings.Contains(page, rest) || strings.Contains(page, "more (d") != (shown < total) {
					t.Errorf("%d columns at %v: %d of %d shown\n%s", n, size, shown, total, page)
				}
				if size[1] >= 24 && len(lines)+7 > size[1] {
					t.Errorf("%d columns at %v take %d lines", n, size, len(lines))
				}
				for _, l := range lines {
					if ui.Width(text([]ui.Line{l}))-1 > size[0]-1 && size[0] >= 40 {
						t.Errorf("too wide at %v: %q", size, text([]ui.Line{l}))
					}
				}
				details := strings.NewReplacer("\n", "", " ", "").Replace(text(confirmDetails(parts, size[0])))
				for _, p := range parts {
					for _, name := range p.names {
						if !strings.Contains(details, name) {
							t.Errorf("the details do not list %s", name)
						}
					}
				}
			}
		}
	}
}
