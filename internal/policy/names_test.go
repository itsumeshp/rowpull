package policy

import (
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
)

func TestNameWords(t *testing.T) {
	for name, want := range map[string]string{
		"phone1": "phone 1", "mobileno": "mobile no", "mobileno2": "mobile no 2", "phonenumber": "phone number", "homephone": "home phone",
		"aadhaarno": "aadhaar no", "accountnumber": "account number", "customeremail": "customer email", "emailaddress": "email address",
		"emailid": "email id", "PhoneNo": "phone no", "alt_phone2": "alt phone 2",
		// Words that are known as they are, and names that only start or end like one.
		"email": "email", "username": "username", "pincode": "pincode", "address1": "address1", "ipv4": "ipv4", "phonecode": "phonecode",
		"cardinal": "cardinal", "panel": "panel", "telecom": "telecom", "orderno": "orderno", "md5": "md5", "code1": "code1", "ref1": "ref1", "no1": "no1",
		"salary1": "salary 1", "contact_no2": "contact no 2", "marital_status1": "marital status 1", "device_id2": "device id2",
		// Most likely the number of a row.
		"addressid": "addressid", "cardid": "cardid", "deviceid": "deviceid", "userid": "userid",
	} {
		if got := strings.Join(nameWords(name), " "); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}

// A number is kept without a question, so its name is all that can protect it.
func TestJoinedAndNumberedNames(t *testing.T) {
	for _, name := range []string{"phone1", "phone2", "mobile1", "phoneno", "phonenumber", "mobileno", "mobilenumber", "contactno", "contact_no",
		"whatsappno", "homephone", "alternatephone", "aadhaarno", "accountnumber", "cardnumber"} {
		if got := suggest(only("orders", column(name, "bigint", 0))).Action; got != mask.Hash {
			t.Errorf("%s bigint: got %s, want hash", name, got)
		}
		text := only("orders", column(name, "varchar", 40))
		if got := suggest(text); !got.Masks() {
			t.Errorf("%s varchar: got %s, want a mask", name, got.Action)
		}
		if got := CareFor([]schema.ColumnRef{text}, false); got != LikelyPersonal {
			t.Errorf("%s varchar starts ticked", name)
		}
	}
	for _, name := range []string{"addressid", "userid", "orderno", "position1", "phonecode", "quantity2"} {
		if got := suggest(only("orders", column(name, "bigint", 0))).Action; got != mask.Keep {
			t.Errorf("%s bigint: got %s, want keep", name, got)
		}
	}
}

// As a key, an address_id is a number of a row. An email_id is the address itself.
func TestEmailIDAsKey(t *testing.T) {
	key := func(c schema.Column) mask.Action {
		return suggest(schema.ColumnRef{Table: newTable("subscribers", c), Col: 0}).Action
	}
	for _, tt := range []struct {
		column schema.Column
		want   mask.Action
	}{
		{column("email_id", "varchar", 190), mask.Email},
		{column("emailid", "varchar", 190), mask.Email},
		{column("customer_email_id", "varchar", 190), mask.Email},
		{column("login_id", "varchar", 100), mask.Hash},
		{column("mobileno", "bigint", 0), mask.Hash},
		{column("email_id", "bigint", 0), mask.Keep},
		{column("email_id", "char", 36), mask.Keep},
		{column("address_id", "varchar", 190), mask.Keep},
	} {
		if got := key(tt.column); got != tt.want {
			t.Errorf("%s %s(%d): got %s, want %s", tt.column.Name, tt.column.DataType, tt.column.Length, got, tt.want)
		}
	}

	subscribers := newTable("subscribers", column("email_id", "varchar", 190))
	orders := newTable("orders", column("id", "bigint", 0), column("email_id", "varchar", 190))
	emails := newTable("emails", column("id", "varchar", 190))
	opens := newTable("opens", column("id", "bigint", 0), column("email_id", "varchar", 190))
	s := newSchema([]*schema.Relation{relate(orders, 1, subscribers, 0), relate(opens, 1, emails, 0)}, subscribers, orders, emails, opens)
	p := New()
	Merge(s, p)
	for table, want := range map[string]mask.Action{"subscribers": mask.Email, "orders": mask.Email, "opens": mask.Keep} {
		if got := p.Tables[table]["email_id"].Action; got != want {
			t.Errorf("%s.email_id: got %s, want %s", table, got, want)
		}
	}
	if problems := check(t, s, p); len(problems) != 0 {
		t.Errorf("suggestions must be consistent: %v", problems)
	}
}

// These names were unknown, so a number was copied with its real values without a question.
func TestLandlinesAndAccountIDs(t *testing.T) {
	for name, want := range map[string]mask.Action{
		"landline": mask.Phone, "landline_no": mask.Phone, "landlineno": mask.Phone, "home_landline": mask.Phone, "landline2": mask.Phone,
		"mob": mask.Phone, "mob_no": mask.Phone, "mobno": mask.Phone, "mob1": mask.Phone,
		"uan": mask.Hash, "uan_no": mask.Hash, "uanno": mask.Hash, "upi_id": mask.Hash, "upiid": mask.Hash,
	} {
		if got := suggest(only("orders", column(name, "bigint", 0))).Action; got != mask.Hash {
			t.Errorf("%s bigint: got %s, want hash", name, got)
		}
		text := only("orders", column(name, "varchar", 40))
		if got := suggest(text).Action; got != want {
			t.Errorf("%s varchar: got %s, want %s", name, got, want)
		}
		if got := CareFor([]schema.ColumnRef{text}, false); got != LikelyPersonal {
			t.Errorf("%s varchar starts ticked", name)
		}
	}
	// Names that only contain such a word, and the number of a row in a table of voters.
	for _, name := range []string{"quantity", "mobility", "mobs_killed", "upi_amount", "voter_id"} {
		if got := suggest(only("orders", column(name, "bigint", 0))).Action; got != mask.Keep {
			t.Errorf("%s bigint: got %s, want keep", name, got)
		}
	}
	// A mob_id that refers to a row is the number of the row.
	mobs, spawns := newTable("mobs", column("id", "bigint", 0)), keyed("spawns", column("mob_id", "bigint", 0))
	s := newSchema([]*schema.Relation{relate(spawns, 1, mobs, 0)}, mobs, spawns)
	p := New()
	Merge(s, p)
	if p.Tables["spawns"]["mob_id"] != keep || p.Tables["mobs"]["id"] != keep {
		t.Errorf("got %+v", p.Tables)
	}
}

func TestShortNamesOfPeople(t *testing.T) {
	for _, name := range []string{"fname", "lname", "f_name", "l_name", "customer_fname", "customerlname"} {
		ref := only("orders", column(name, "varchar", 100))
		if got := suggest(ref).Action; got != mask.PersonName {
			t.Errorf("%s: got %s, want person_name", name, got)
		}
		if got := CareFor([]schema.ColumnRef{ref}, false); got != LikelyPersonal {
			t.Errorf("%s starts ticked", name)
		}
	}
}
