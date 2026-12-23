package policy

import (
	"testing"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
)

func only(table string, c schema.Column) schema.ColumnRef {
	return schema.ColumnRef{Table: newTable(table, column("id", "bigint", 0), c), Col: 1}
}

// Enter keeps these without a question, so the type must limit them.
func TestLimitedSettings(t *testing.T) {
	for _, tt := range []struct {
		name, dataType string
		boolean, keep  bool
	}{
		{"required", "tinyint", true, true},
		{"is_phone_verified", "tinyint", true, true},
		{"has_passport", "tinyint", true, false},
		{"index_no", "int", false, true},
		{"line_number", "smallint", false, true},
		{"phone_no", "bigint", false, false},
		{"account_no", "int", false, false},
		{"seat_no", "int", false, false},
		{"otp", "int", false, false},
		{"index_no", "varchar", false, false},
	} {
		c := column(tt.name, tt.dataType, 20)
		c.Boolean = tt.boolean
		if got := suggest(only("fairs", c)).Action; (got == mask.Keep) != tt.keep {
			t.Errorf("%s %s: %s", tt.name, tt.dataType, got)
		}
	}
}

func TestTextSettings(t *testing.T) {
	for name, want := range map[string]bool{
		"required": true, "option_name": true, "event_type": true, "theme_color": true, "status": true, "timezone": true, "is_public": true,
		"event_url": false, "coupon_code": false, "otp": false, "name": false, "title": false, "user_name": false, "event_name": false,
		"blood_type": false, "api_token": false, "slug": false, "note": false, "email": false, "marital_status": false, "gender": false,
	} {
		if got := TextSetting(only("fairs", column(name, "varchar", 100))); got != want {
			t.Errorf("%s: %t", name, got)
		}
	}
	if TextSetting(only("fairs", column("event_type", "text", 65535))) {
		t.Error("long text is no setting")
	}
	if TextSetting(only("genders", column("type", "varchar", 10))) {
		t.Error("the type of a gender is no setting")
	}
	address := newTable("shops", column("state", "varchar", 50), column("city", "varchar", 50))
	if TextSetting(schema.ColumnRef{Table: address, Col: 0}) {
		t.Error("a state next to a city is a part of an address")
	}
}

// A hidden value should still work in an app.
func TestWorkingMasks(t *testing.T) {
	for name, want := range map[string]string{"required": "0", "event_url": "https://example.test/", "theme_color": "#000000", "timezone": "UTC"} {
		ref := only("fairs", column(name, "varchar", 100))
		d, ok := MaskFor(&schema.Schema{Tables: map[string]*schema.Table{"fairs": ref.Table}}, []schema.ColumnRef{ref})
		if !ok || d.Action != mask.Fixed || d.Value != want {
			t.Errorf("%s: %+v", name, d)
		}
	}
}

func TestIdentifier(t *testing.T) {
	for name, want := range map[string]string{"mobile_number": "phone", "customer_phone": "phone", "email": "email", "user_email": "email", "username": "username",
		"user_name": "username", "support_email": "", "email_template": "", "name": "", "contact_email": ""} {
		if got := Identifier(only("logs", column(name, "varchar", 100))); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestCareFor(t *testing.T) {
	flag := column("is_mobile_verified", "tinyint", 0)
	flag.Boolean = true
	gender := column("gender", "enum", 0)
	gender.Enum = []string{"f", "m"}
	status := column("status", "enum", 0)
	status.Enum = []string{"draft", "live"}
	for _, tt := range []struct {
		ref    schema.ColumnRef
		joined bool
		want   Care
	}{
		{only("fairs", column("theme_color", "varchar", 20)), false, AppData},
		{only("fairs", column("price", "decimal", 0)), false, AppData},
		{only("fairs", column("index_no", "int", 0)), false, AppData},
		{only("fairs", status), false, AppData},
		{only("fairs", flag), false, AppData},
		{only("fairs", column("title", "varchar", 100)), false, CheckFirst},
		{only("products", column("name", "varchar", 100)), false, CheckFirst},
		{only("fairs", column("coupon_code", "varchar", 20)), false, CheckFirst},
		{only("fairs", column("event", "varchar", 20)), false, CheckFirst},
		{only("fairs", column("created_at", "datetime", 0)), false, CheckFirst},
		{only("fairs", column("specs", "json", 0)), false, CheckFirst},
		{only("fairs", column("event_url", "varchar", 200)), false, CheckFirst},
		{only("fairs", column("theme_color", "varchar", 20)), true, CheckFirst},
		{only("genders", column("type", "varchar", 20)), false, LikelyPersonal},
		{only("diagnosis", column("score", "int", 0)), false, LikelyPersonal},
		{only("diagnoses", column("title", "varchar", 100)), false, LikelyPersonal},
		{only("users", column("name", "varchar", 100)), false, LikelyPersonal},
		{only("users", column("email", "varchar", 100)), true, LikelyPersonal},
		{only("users", gender), false, LikelyPersonal},
		{only("users", column("blood_type", "varchar", 5)), false, LikelyPersonal},
		{only("users", column("city_name", "varchar", 50)), false, LikelyPersonal},
		{only("users", column("salary", "decimal", 0)), false, LikelyPersonal},
	} {
		if got := CareFor([]schema.ColumnRef{tt.ref}, tt.joined); got != tt.want {
			t.Errorf("%s: %d, want %d", tt.ref, got, tt.want)
		}
	}
	// Text about a person, also when only the table says so.
	contact := column("mobile_number", "varchar", 20)
	for _, tt := range []struct {
		table, column, kind string
		want                Care
	}{
		{"users", "employee_id", "varchar", LikelyPersonal},
		{"users", "designation", "varchar", LikelyPersonal},
		{"users", "mid_name", "varchar", LikelyPersonal},
		{"users", "status", "varchar", AppData},
		{"users", "created_at", "datetime", CheckFirst},
		{"user_personal_data", "area", "varchar", LikelyPersonal},
		{"user_personal_data", "state", "varchar", LikelyPersonal},
		{"stores", "area", "varchar", CheckFirst},
	} {
		ref := only(tt.table, column(tt.column, tt.kind, 50))
		if tt.table != "users" {
			ref.Table.Columns = append(ref.Table.Columns, contact)
		}
		if got := CareFor([]schema.ColumnRef{ref}, false); got != tt.want {
			t.Errorf("%s: %d, want %d", ref, got, tt.want)
		}
	}
	if ref := only("personal_information", column("input_name", "varchar", 50)); CareFor([]schema.ColumnRef{ref}, false) != CheckFirst {
		t.Error("without contact data, the name of a table says too little")
	}
	mixed := []schema.ColumnRef{only("products", column("name", "varchar", 100)), only("users", column("name", "varchar", 100))}
	if CareFor(mixed, false) != LikelyPersonal {
		t.Error("one personal column makes the whole row personal")
	}
}
