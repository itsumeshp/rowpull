package leak

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

// shapes looks at one kept column with these values.
func shapes(c schema.Column, d mask.Decision, values ...string) []Shape {
	t := &schema.Table{Name: "t", Columns: []schema.Column{c}}
	var rows []schema.Row
	for _, v := range values {
		rows = append(rows, schema.Row{schema.Text(v)})
	}
	return Shapes(&slice.Result{Tables: []slice.TableRows{{Table: t, Rows: rows}}}, mask.Decisions{{Table: t, Col: 0}: d})
}

// describe lists the kinds, with a question mark behind a guess.
func describe(found []Shape) string {
	var out []string
	for _, s := range found {
		for _, k := range s.Kinds {
			name := k.Name
			if !k.Clear {
				name += "?"
			}
			out = append(out, fmt.Sprintf("%d %s", k.Rows, name))
		}
	}
	return strings.Join(out, ", ")
}

func TestShapes(t *testing.T) {
	const nothing, mail, card, iban, aadhaar, pan, upi, phone = "", "1 an email address", "1 a card number", "1 an IBAN",
		"1 an Aadhaar number", "1 a PAN", "1 a UPI id", "1 a phone number?"
	for _, tt := range []struct{ dataType, value, want string }{
		{"varchar", "ann@corp.co", mail},
		{"text", "Write to <Ann.O+x@mail.corp.co>, please.", mail},
		{"text", "See https://corp.co/a or ann@corp.co: it works", mail},
		{"text", "mailto:ann@corp.co", mail},
		{"json", `{"a": [{"b": "ann@corp.co"}]}`, mail},
		{"json", `{"a": "ann\u0040corp.co"}`, mail},
		{"text", `{"a": "{\"b\": \"ann\\u0040corp.co\"}"}`, mail},
		{"blob", "ann@corp.co", mail},
		{"varchar", "ann@example.test", nothing},
		{"varchar", "ann@example.com", nothing},
		{"varchar", "icon@2x.png", nothing},
		{"varchar", "@ann and bob@work", nothing},
		{"varchar", "git@github.com:org/repo.git", nothing},
		{"varchar", "https://root@db.corp.co/x", nothing},
		{"varchar", "mysql://root@db.corp.co/x", nothing},
		{"varchar", "https://corp.co/?to=ann@corp.co", mail},

		{"varchar", "https://x.co,ann@corp.co", mail},
		{"varchar", `"https://x.co","ann@corp.co"`, mail},
		{"varchar", "https://x.co|ann@corp.co", mail},
		{"varchar", "ann@corp.co:8080/x", mail},
		{"varchar", "deploy@corp.co:team/app.git", nothing},
		{"text", `{"a": 1}} ann@corp.co`, mail},
		{"text", `["a"]] ann@corp.co`, mail},
		{"varchar", "root@server.internal", nothing},
		{"varchar", "root@server.local", nothing},
		{"varchar", "app@1.0.0.tgz", nothing},

		{"varchar", "4539 1488 0343 6467", card},
		{"varchar", "4539  1488  0343  6467", card},
		{"varchar", "4539.1488.0343.6467", card},
		{"varchar", "1.4539.1488.0343.6467", nothing},
		{"varchar", "6212 3456 7890 1232", card}, // UnionPay.
		{"varchar", "6759649826438453", card},    // Maestro.
		{"varchar", "4539-1488-0343-6467", card},
		{"text", "paid with 4539148803436467.", card},
		{"text", "12/2027 4539 1488 0343 6467", card},
		{"text", "ref 1234 4539 1488 0343 6467 12", card},
		{"text", "CC#4539148803436467", card},
		{"text", "4539148803436467/123", card},
		{"bigint", "4539148803436467", card},
		{"json", `{"n": 4539148803436467}`, card},
		{"varchar", "3782 822463 10005", card},
		{"varchar", "30569309025904", card},
		{"varchar", "3056 930902 5904", card},
		{"varchar", "4111 1111 1111 1111", nothing}, // Two different digits only.
		{"varchar", "4539 1488 0343 6468", nothing},
		{"varchar", "4539148803436468", nothing},
		{"varchar", "9539148803436467", nothing},
		{"decimal", "4539148803436467.25", nothing},
		{"varchar", "/files/4539148803436467/a", nothing},
		{"varchar", "/2024/4539148803436467", nothing},
		{"varchar", "a4539148803436467", nothing},
		{"varchar", "45391488034364670000", nothing},

		{"varchar", "GB82 WEST 1234 5698 7654 32", iban},
		{"varchar", "gb82 west 1234 5698 7654 32", iban},
		{"varchar", "DE89370400440532013000", iban},
		{"text", "to BE68 5390 0754 7034 PAID", iban},
		{"varchar", "DE89-3704-0044-0532-0130-00", iban},
		{"varchar", "DE89  3704  0044  0532  0130  00", iban},
		{"varchar", "DE88370400440532013000", nothing},
		{"varchar", "DE893704004405320130001", nothing},

		{"varchar", "2341 2341 2346", aadhaar},
		{"text", "12/2027 2341 2341 2346", aadhaar},
		{"varchar", "9198 7654 3216", aadhaar},
		{"varchar", "1234 2341 2341 2346", aadhaar + "?"}, // It can be a part of a longer number.
		{"bigint", "234123412346", "1 an Aadhaar number?, " + phone},
		{"varchar", "234123412347", phone}, // A wrong check digit, but long enough.
		{"varchar", "550e8400-e29b-41d4-a716-234123412346", nothing},
		{"varchar", "11111111-1234-4123-8123-234123412346", nothing},

		{"varchar", "ABCPK1234F", pan},
		{"varchar", "abcpk1234f", pan},
		{"varchar", "27ABCPK1234F1Z5", pan}, // A GST number contains the PAN.
		{"varchar", "ABCXK1234F", nothing},
		{"varchar", "XABCPK1234F", nothing},
		{"varchar", "ann.k@okaxis", upi},
		{"varchar", "9876543210@ybl", upi + ", " + phone},
		{"varchar", "ann@ybl.co", mail},

		{"bigint", "9876543210", phone},
		{"bigint", "31612345678", phone},
		{"bigint", "919876501234", phone},
		{"varchar", "9876543210/9123456780", phone},
		{"varchar", "+44 20 7946 0958", phone},
		{"varchar", "+44 20 7946 0958 call me", phone},
		{"varchar", "+919876543210 home", phone},
		{"varchar", "+1 (415) 555-2671", phone},
		{"varchar", "09876543210", phone},
		{"bigint", "1714557072", nothing},    // Unix time.
		{"bigint", "1714557072123", nothing}, // The same with milliseconds.
		{"bigint", "2024050112", nothing},
		{"bigint", "4006381333931", nothing}, // A bar code.
		{"bigint", "48213", nothing},
		{"bigint", "-9223372036854775808", nothing},
		{"varchar", "0000000000", nothing},
		{"varchar", "2024-05-01 10:11:12.123456", nothing},
		{"datetime", "2024-05-01 10:11:12", nothing},
		{"double", "9876543210", nothing},
	} {
		if got := describe(shapes(col("x", tt.dataType), mask.Decision{Action: mask.Keep}, tt.value)); got != tt.want {
			t.Errorf("%s %q: got %q, want %q", tt.dataType, tt.value, got, tt.want)
		}
	}
}

func TestShapesOfAColumn(t *testing.T) {
	var cards, codes, times, vouchers, years, tokens []string
	random := rand.New(rand.NewPCG(1, 2)) // The same in each run.
	for range 5000 {
		token := make([]byte, 10)
		for i := range token {
			token[i] = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"[random.IntN(36)]
		}
		tokens = append(tokens, string(token))
	}
	for i := range 100 {
		times = append(times, fmt.Sprintf("23%02d 15%02d 18%02d", i%60, i*7%60, i*11%60))
		vouchers = append(vouchers, fmt.Sprintf("1234-%04d-%04d-%04d", 5000+i*37, i*91, i*53))
		years = append(years, fmt.Sprintf("%d %d %d", 2000+i%30, 1960+i%60, 1970+i%50))
	}
	for i := range 50 {
		cards = append(cards, fmt.Sprintf("45391488%08d", 3436400+i))
		codes = append(codes, fmt.Sprintf("OR2024050100%05d", i))
	}
	for name, tt := range map[string]struct {
		values []string
		want   string
	}{
		"rows":                      {[]string{"ann@corp.co", "", "nothing", "bob@corp.co ann@okaxis"}, "2 an email address, 1 a UPI id"},
		"one phone among texts":     {[]string{"9876543210", "a", "b"}, ""},
		"an email among phones":     {[]string{"ann@corp.co", "9876543210", "9876543211"}, "1 an email address, 2 a phone number?"},
		"a card and a typing error": {[]string{"4539148803436467", "4539148803436468"}, "1 a card number"},
		"a card among a few":        {[]string{"4539148803436467", "4539148803436468", "4539148803436469"}, "1 a card number?"},
		"a written card is sure":    {append([]string{"4539 1488 0343 6467"}, cards[:9]...), "1 a card number"},
		"reference numbers":         {cards, ""}, // One in ten is right by chance.
		"reference codes":           {codes, ""},
		"random codes":              {tokens, ""},
		"years":                     {years, ""},
		"a PAN among other codes":   {append([]string{"ABCPK1234F"}, tokens[:20]...), "1 a PAN?"},
		"two Aadhaar numbers":       {[]string{"234123412346", "987654321096"}, "2 an Aadhaar number, 2 a phone number?"},
		"the same one twice":        {[]string{"234123412346", "234123412346"}, "2 an Aadhaar number?, 2 a phone number?"},
	} {
		if got := describe(shapes(col("x", "text"), mask.Decision{Action: mask.Keep}, tt.values...)); got != tt.want {
			t.Errorf("%s: got %q, want %q", name, got, tt.want)
		}
	}
	// Some have a correct check digit by chance. That is no reason to stop an export.
	for name, values := range map[string][]string{"times": times, "vouchers": vouchers} {
		for _, s := range shapes(col("x", "text"), mask.Decision{Action: mask.Keep}, values...) {
			if s.Clear() {
				t.Errorf("%s stop the export: %s", name, describe([]Shape{s}))
			}
		}
	}
}

// A mail log can have thousands of addresses in one value.
func TestShapesOfALongValue(t *testing.T) {
	for _, part := range []string{"a@b.co ", "a@b.co:", "a@b.co,", "https://a@b.co/", "1234 ", "2341-", "+1 2", "{", "DE89 ", "4539."} {
		value := strings.Repeat(part, 256<<10/len(part))
		start := time.Now()
		shapes(col("x", "text"), mask.Decision{Action: mask.Keep}, value)
		if took := time.Since(start); took > 5*time.Second { // It takes a fraction of a second, but some machines are slow.
			t.Errorf("256 KB of %q took %s", part, took)
		}
	}
}

func TestShapesLeavesOut(t *testing.T) {
	for _, d := range []mask.Decision{{Action: mask.Email}, {Action: mask.Review}, {Action: mask.Keep, Personal: true}} {
		if got := shapes(col("x", "varchar"), d, "ann@corp.co"); len(got) != 0 {
			t.Errorf("%+v: got %+v", d, got)
		}
	}
	if got := shapes(col("x", "varchar"), mask.Decision{Action: mask.Keep, AllowLeftovers: true}, "ann@corp.co"); len(got) != 1 || !got[0].Allowed {
		t.Errorf("got %+v", got)
	}
	generated, enum := col("x", "varchar"), col("x", "varchar")
	generated.Generated, enum.Enum = true, []string{"ann@corp.co"}
	for _, c := range []schema.Column{generated, enum} {
		if got := shapes(c, mask.Decision{Action: mask.Keep}, "ann@corp.co"); len(got) != 0 {
			t.Errorf("%+v: got %+v", c, got)
		}
	}
}

func BenchmarkShapes(b *testing.B) {
	c := col("x", "text")
	var values []string
	for i := range 1000 {
		values = append(values, fmt.Sprintf(`{"order": %d, "note": "%s", "at": "2024-05-01 10:11:12"}`, i, strings.Repeat("some words 12 ", 40)))
	}
	b.SetBytes(int64(len(strings.Join(values, ""))))
	for range b.N {
		shapes(c, mask.Decision{Action: mask.Keep}, values...)
	}
}
