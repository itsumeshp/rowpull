package policy

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
)

var keep = mask.Decision{Action: mask.Keep}

// keepAll is a file in which every column is kept.
func keepAll(s *schema.Schema) *Policy {
	p := New()
	for _, name := range s.TableNames() {
		for i := range s.Tables[name].Columns {
			p.Set([]schema.ColumnRef{{Table: s.Tables[name], Col: i}}, keep)
		}
	}
	return p
}

func TestShownPersonal(t *testing.T) {
	flag := column("is_phone_verified", "tinyint", 0)
	flag.Boolean = true
	generated := column("phone_text", "varchar", 40)
	generated.Generated = true
	kind := column("phone_type", "enum", 0)
	kind.Enum = []string{"home", "work"}
	text := func(name string) schema.Column { return column(name, "varchar", 190) }
	big := func(name string) schema.Column { return column(name, "bigint", 0) }
	personal := []schema.Column{big("phone1"), big("mobileno"), text("email"), text("api_token"), text("last_ip"), column("dob", "date", 0),
		text("first_name"), text("street"), big("vat_no"), text("email_id"),
		big("contact"), big("emergencycontact"), column("salary1", "decimal", 0), big("landline"), text("mob"), big("uan"), text("upi_id")}
	harmless := []schema.Column{flag, generated, kind, big("address_id"), column("address_uuid", "varchar", 36), big("phone_count"), column("index_no", "int", 0),
		big("total"), text("notes"), text("uuid"), column("salary", "decimal", 0), text("city"), text("contact"), big("code1"), big("contact_id"), column("email_verified_at", "datetime", 0)}
	s := newSchema(nil, keyed("orders", append(personal, harmless...)...))
	p := keepAll(s)
	delete(p.Tables["orders"], generated.Name)
	var want []string
	for _, c := range personal {
		want = append(want, "orders."+c.Name)
	}
	if got := p.ShownPersonal(s); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	for _, d := range []mask.Decision{{Action: mask.Hash}, {Action: mask.Review}, {Action: mask.Keep, Personal: true}, {Action: mask.Keep, AllowLeftovers: true}} {
		p.set("orders", "phone1", d)
		listed := strings.Contains(fmt.Sprint(p.ShownPersonal(s)), "phone1")
		if wanted := d.Action == mask.Keep && !d.Personal; listed != wanted {
			t.Errorf("%+v: listed %t", d, listed)
		}
	}
	Merge(s, p)
	fresh := New()
	Merge(s, fresh)
	if got := fresh.ShownPersonal(s); len(got) > 0 {
		t.Errorf("a new policy shows %v", got)
	}
}

func related() (*schema.Schema, *schema.Table, *schema.Table) {
	subscribers := newTable("subscribers", column("email_id", "varchar", 190))
	orders := keyed("orders", column("email_id", "varchar", 190))
	emails := newTable("emails", column("id", "bigint", 0))
	opens := keyed("opens", column("email_id", "bigint", 0))
	return newSchema([]*schema.Relation{relate(orders, 1, subscribers, 0), relate(opens, 1, emails, 0)}, subscribers, orders, emails, opens), subscribers, orders
}

func TestShownPersonalInAGroup(t *testing.T) {
	s, subscribers, _ := related()
	p := keepAll(s)
	refs := p.ShownPersonal(s)
	if fmt.Sprint(refs) != "[orders.email_id subscribers.email_id]" {
		t.Fatalf("got %v", refs)
	}
	shown := p.Clone()
	shown.Show(s, refs)
	if left := shown.ShownPersonal(s); len(left) > 0 || len(check(t, s, shown)) > 0 || len(p.Changed(s, shown)) != 2 {
		t.Errorf("left %v, problems %v", left, check(t, s, shown))
	}
	// One column is enough to hide both.
	p.Hide(s, refs[:1])
	want := mask.Decision{Action: mask.Email}
	if p.Tables["orders"]["email_id"] != want || p.Tables["subscribers"]["email_id"] != want || p.Tables["opens"]["email_id"] != keep || len(check(t, s, p)) > 0 {
		t.Errorf("got %+v, problems %v", p.Tables, check(t, s, p))
	}

	// A new related column follows the decision, and not the mark.
	delete(shown.Tables, "orders")
	Merge(s, shown)
	if d := shown.Tables["orders"]["email_id"]; d != keep || fmt.Sprint(shown.ShownPersonal(s)) != "[orders.email_id]" {
		t.Errorf("the new column got %+v", d)
	}
	if problems := check(t, s, shown); len(problems) > 0 {
		t.Errorf("the mark is no other decision: %v", problems)
	}

	// Hiding must not list a table that nobody has seen yet.
	p = keepAll(s)
	delete(p.Tables, "orders")
	p.Hide(s, []schema.ColumnRef{{Table: subscribers, Col: 0}})
	if _, listed := p.Tables["orders"]; listed || p.Tables["subscribers"]["email_id"] != want {
		t.Errorf("got %+v", p.Tables)
	}
}

func TestPersonalMark(t *testing.T) {
	for text, want := range map[string]string{
		`{"version": 1, "tables": {"t": {"a": {"action": "hash", "personal": true}}}}`:      "only allowed for keep",
		`{"version": 1, "tables": {"t": {"a": {"action": "hash", "personal": false}}}}`:     "only allowed for keep",
		`{"version": 1, "tables": {"t": {"a": {"action": "keep", "personal": "yes"}}}}`:     `"personal" must be true or false`,
		`{"version": 1, "tables": {"t": {"a": {"action": "keep", "personal": null}}}}`:      `"personal" must be true or false`,
		`{"version": 1, "tables": {}, "columns": {"a": {"action": "null", "personal": 1}}}`: `"personal" must be true or false`,
		`{"version": 1, "tables": {"t": {"a": {"personal": true}}}}`:                        `"action" is missing`,
	} {
		if _, err := Parse([]byte(text)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\ngot %v, want %q", text, err, want)
		}
	}
	p := parse(t, `{"version": 1, "columns": {"r": {"personal": true, "action": "keep"}}, "tables": {"t": {"a": {"action": "keep", "personal": true},
		"b": {"personal": true, "allow_leftovers": true, "action": "keep"}, "c": {"action": "keep", "personal": false}}}}`)
	data, err := p.Format()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{`"r": {"action": "keep", "personal": true}`, `"a": {"action": "keep", "personal": true}`,
		`"b": {"action": "keep", "allow_leftovers": true, "personal": true}`, `"c": "keep"`} {
		if !strings.Contains(string(data), line) {
			t.Errorf("no %s in\n%s", line, data)
		}
	}
	if again, err := parse(t, string(data)).Format(); err != nil || !bytes.Equal(data, again) {
		t.Errorf("does not read back (%v):\n%s", err, again)
	}
}

func TestShowKeepsTheOtherFlag(t *testing.T) {
	s := newSchema(nil, keyed("orders", column("phone1", "bigint", 0), column("total", "bigint", 0)))
	p := keepAll(s)
	both := mask.Decision{Action: mask.Keep, AllowLeftovers: true}
	p.set("orders", "phone1", both)
	p.set("orders", "total", mask.Decision{Action: mask.Null})
	orders := s.Tables["orders"]
	p.Change(s, []schema.ColumnRef{{Table: orders, Col: 1}, {Table: orders, Col: 2}}, true)
	both.Personal = true
	if p.Tables["orders"]["phone1"] != both || p.Tables["orders"]["total"] != keep {
		t.Errorf("got %+v", p.Tables["orders"])
	}
}

// A keep rule never covers a personal column, and the mark does not change that. New
// columns would get it without a question.
func TestMarkOnARule(t *testing.T) {
	s := newSchema(nil, keyed("a", column("phone1", "bigint", 0), column("total", "int", 0)), keyed("b", column("phone1", "bigint", 0), column("total", "int", 0)))
	p := parse(t, `{"version": 1, "columns": {"phone1": {"action": "keep", "personal": true}, "total": {"action": "keep", "personal": true}},
		"tables": {"a": {"id": "keep", "phone1": {"action": "keep", "personal": true}}, "b": {"id": "keep"}}}`)
	if problems := check(t, s, p); len(problems) != 1 || !strings.HasPrefix(problems[0].String(), "missing: b.phone1") {
		t.Errorf("got %v", problems)
	}
	if got := fmt.Sprint(p.Coverage(s)); got != "[rule: phone1=keep covers 0 column(s), 1 with an own entry, 1 not covered rule: total=keep covers 2 column(s)]" {
		t.Error(got)
	}
	if refs := p.ShownPersonal(s); len(refs) > 0 {
		t.Errorf("got %v", refs)
	}
	Merge(s, p)
	if d := p.Tables["b"]["phone1"]; d.Action != mask.Hash || !p.Columns["phone1"].Personal {
		t.Errorf("got %+v, rule %+v", d, p.Columns["phone1"])
	}
}

func TestContactsAndTaxNumbers(t *testing.T) {
	for _, dataType := range []string{"int", "bigint", "decimal"} {
		for name, want := range map[string]mask.Action{
			"contact": mask.Review, "contact1": mask.Review, "contact_2": mask.Review, "emergencycontact": mask.Review, "emergencyContact2": mask.Review,
			"emergency_contact": mask.Review, "customer_contact": mask.Review,
			"salary1": mask.Review, "age2": mask.Review, "pincode1": mask.Review, "marital_status1": mask.Review,
			"vat_no": mask.Hash, "vatno": mask.Hash, "gst_no": mask.Hash, "gstno": mask.Hash, "gst_number": mask.Hash, "contact_no1": mask.Hash,
			"contact_count": mask.Keep, "contact_type": mask.Keep, "orderno": mask.Keep, "invoiceno": mask.Keep, "rollno": mask.Keep, "serialno": mask.Keep,
			"quantity2": mask.Keep, "position1": mask.Keep, "level1": mask.Keep, "customerno": mask.Keep, "employeeno": mask.Keep, "userid": mask.Keep,
			"addressid": mask.Keep, "phonecount": mask.Keep, "md5": mask.Keep, "sha1": mask.Keep, "code1": mask.Keep, "ref1": mask.Keep, "no1": mask.Keep,
			"contact_id": mask.Keep,
		} {
			if got := suggest(only("orders", column(name, dataType, 0))).Action; got != want {
				t.Errorf("%s %s: got %s, want %s", name, dataType, got, want)
			}
		}
	}
	flag := column("primary_contact", "tinyint", 0)
	flag.Boolean = true
	if got := suggest(only("orders", flag)).Action; got != mask.Keep {
		t.Errorf("a yes or no: %s", got)
	}

	// As a key without relations it is asked about, and its values are not listed.
	alone := newTable("callers", column("contact", "bigint", 0))
	s := newSchema(nil, alone)
	if got := suggest(schema.ColumnRef{Table: alone, Col: 0}).Action; got != mask.Review || Listable(s, alone) {
		t.Errorf("as a key: %s, listable %t", got, Listable(s, alone))
	}
	// One that refers to a row is the number of the row.
	contacts, orders := newTable("contacts", column("id", "bigint", 0)), keyed("orders", column("contact", "bigint", 0))
	s = newSchema([]*schema.Relation{relate(orders, 1, contacts, 0)}, contacts, orders)
	p := New()
	Merge(s, p)
	if p.Tables["orders"]["contact"] != keep || p.Tables["contacts"]["id"] != keep {
		t.Errorf("got %+v", p.Tables)
	}
}
