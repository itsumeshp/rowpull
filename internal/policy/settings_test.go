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
