package leak

import (
	"encoding/base64"
	"encoding/json"

	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

// Encrypted returns the columns with values that Laravel has encrypted: base64
// of a JSON object with iv, value and mac. Such a value can only be read with the
// key of the source application.
func Encrypted(res *slice.Result) []schema.ColumnRef {
	var out []schema.ColumnRef
	for _, tr := range res.Tables {
		for col, c := range tr.Table.Columns {
			if c.Generated || c.Kind != schema.KindString && c.Kind != schema.KindBinary {
				continue
			}
			for _, row := range tr.Rows {
				if row[col].Valid && isEncrypted(row[col].Data) {
					out = append(out, schema.ColumnRef{Table: tr.Table, Col: col})
					break
				}
			}
		}
	}
	return out
}

func isEncrypted(value string) bool {
	if len(value) < 50 || value[:2] != "ey" { // {" in base64.
		return false
	}
	data, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return false
	}
	var payload struct {
		IV    string  `json:"iv"`
		Value string  `json:"value"`
		MAC   *string `json:"mac"`
	}
	if json.Unmarshal(data, &payload) != nil || payload.Value == "" || payload.MAC == nil {
		return false
	}
	iv, err := base64.StdEncoding.DecodeString(payload.IV)
	return err == nil && (len(iv) == 16 || len(iv) == 12)
}
