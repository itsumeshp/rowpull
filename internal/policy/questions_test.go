package policy

import (
	"testing"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
)

func typedColumn(name, dataType string, length int) schema.Column {
	return schema.Column{Name: name, DataType: dataType, Kind: schema.KindOf(dataType), Length: length, Nullable: true, Charset: "utf8mb4"}
}

func questionSchema() *schema.Schema {
	s := &schema.Schema{Tables: map[string]*schema.Table{}}
	for _, name := range []string{"posts", "pages", "orders"} {
		s.Tables[name] = &schema.Table{Name: name, Key: []int{0}, Columns: []schema.Column{
			typedColumn("id", "bigint", 0), typedColumn("created_at", "timestamp", 0), typedColumn("title", "varchar", 200),
			typedColumn("status", "varchar", 20), typedColumn("payload", "text", 65535),
		}}
	}
	return s
}

func TestQuestionsAndAnswers(t *testing.T) {
	s, p := questionSchema(), New()
	MergeTables(s, p, []string{"posts", "pages"})
	if _, ok := p.Tables["orders"]; ok || len(p.Tables) != 2 {
		t.Fatalf("listed %d tables, want only the given ones", len(p.Tables))
	}
	questions := p.Questions(s, []string{"posts"})
	want := []struct {
		column string
		topic  Topic
	}{{"created_at", Times}, {"status", Settings}, {"title", Labels}, {"payload", Content}}
	if len(questions) != len(want) {
		t.Fatalf("got %+v", questions)
	}
	for i, q := range questions {
		if q.Column != want[i].column || q.Topic != want[i].topic || !q.Rule || len(q.Refs) != 2 {
			t.Errorf("question %d: %+v, want %+v", i, q, want[i])
		}
		if i == 0 {
			p.Answer(q, mask.Decision{Action: mask.Keep})
		} else if left := p.AnswerMask(s, q); len(left) > 0 {
			t.Errorf("no mask for %s", q.Column)
		}
	}
	if left := p.Questions(s, nil); len(left) != 0 {
		t.Errorf("still asks %+v", left)
	}
	before := p.Clone()
	MergeTables(s, p, nil)
	for column, d := range before.Columns {
		if p.Columns[column] != d {
			t.Errorf("%s changed from %v to %v", column, d, p.Columns[column])
		}
	}
}

// A keep rule does not reach a column of another type, so that is a question.
func TestQuestionsIncludeWhatARuleMustNotCover(t *testing.T) {
	s, p := questionSchema(), New()
	s.Tables["orders"].Columns[3] = typedColumn("status", "timestamp", 0)
	for name := range s.Tables {
		p.Tables[name] = map[string]mask.Decision{}
		for _, c := range s.Tables[name].Columns {
			if c.Name != "status" {
				p.Tables[name][c.Name] = mask.Decision{Action: mask.Keep}
			}
		}
	}
	p.Columns["status"] = mask.Decision{Action: mask.Keep}
	q := p.Questions(s, nil)
	if len(q) != 1 || q[0].Rule || len(q[0].Refs) != 1 || q[0].Refs[0].Table.Name != "orders" {
		t.Fatalf("got %+v", q)
	}
	p.Answer(q[0], mask.Decision{Action: mask.Keep})
	if len(p.Questions(s, nil)) != 0 || p.Tables["orders"]["status"].Action != mask.Keep {
		t.Error("the answer did not give the column its own entry")
	}
}

// Whatever MaskFor proposes must fit, and it must be a mask.
func TestMaskForAlwaysFits(t *testing.T) {
	for _, dataType := range []string{"int", "bigint", "tinyint", "decimal", "double", "varchar", "char", "text", "json", "blob", "date", "datetime", "time", "timestamp", "year", "bit"} {
		for _, nullable := range []bool{true, false} {
			c := typedColumn("x", dataType, 40)
			c.Nullable, c.Precision = nullable, 10
			table := &schema.Table{Name: "t", Key: []int{0}, Columns: []schema.Column{typedColumn("id", "bigint", 0), c}}
			s := &schema.Schema{Tables: map[string]*schema.Table{"t": table}}
			refs := []schema.ColumnRef{{Table: table, Col: 1}}
			d, ok := MaskFor(s, refs)
			if ok && (!d.Masks() || Fits(refs, d) != nil) {
				t.Errorf("%s: %+v does not fit: %v", dataType, d, Fits(refs, d))
			}
			if !ok {
				t.Logf("%s, nullable %v: no mask", dataType, nullable)
			}
		}
	}
}
