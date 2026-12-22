// Package seed parses the starting row given on the command line.
//
// A table with a one column key uses table:value, and everything after the
// first colon is the value. A table with a composite key uses
// table:col1=value1,col2=value2 with every key column named, in any order.
// In a composite value, write a comma as \, and a backslash as \\.
package seed

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/itsumeshp/rowpull/internal/schema"
)

// Seed is the parsed but not yet checked argument.
type Seed struct {
	Table string
	Raw   string
}

// Parse splits the argument into a table name and the raw key text.
func Parse(arg string) (Seed, error) {
	table, raw, ok := strings.Cut(arg, ":")
	if !ok || table == "" || raw == "" {
		return Seed{}, errors.New(`bad seed: use table:id, for example orders:48213, or table:col1=a,col2=b for a composite key`)
	}
	return Seed{Table: table, Raw: raw}, nil
}

// Key turns the raw text into key values in table key order. Errors never
// contain the given values.
func (s Seed) Key(t *schema.Table) ([]schema.Value, error) {
	switch len(t.Key) {
	case 0:
		return nil, fmt.Errorf("table %s has no primary key and no NOT NULL unique key, so it cannot be a seed", t.Name)
	case 1:
		v, err := parseValue(t, t.Key[0], s.Raw)
		if err != nil {
			return nil, err
		}
		return []schema.Value{v}, nil
	}

	usage := fmt.Sprintf("table %s has a composite key, use %s:%s", t.Name, t.Name,
		strings.Join(t.ColumnNames(t.Key), "=...,")+"=...")
	parts, err := splitEscaped(s.Raw)
	if err != nil {
		return nil, fmt.Errorf("%w; %s", err, usage)
	}
	given := map[int]schema.Value{}
	for _, part := range parts {
		name, text, ok := strings.Cut(part, "=")
		if !ok {
			return nil, fmt.Errorf("bad composite seed; %s", usage)
		}
		col, ok := t.ColumnIndex(strings.TrimSpace(name))
		if !ok {
			return nil, fmt.Errorf("composite seed names a column that is not in the table; %s", usage)
		}
		if _, dup := given[col]; dup {
			return nil, fmt.Errorf("composite seed names column %s twice; %s", t.Columns[col].Name, usage)
		}
		v, err := parseValue(t, col, text)
		if err != nil {
			return nil, err
		}
		given[col] = v
	}
	key := make([]schema.Value, len(t.Key))
	for i, col := range t.Key {
		v, ok := given[col]
		if !ok {
			return nil, fmt.Errorf("composite seed is missing column %s; %s", t.Columns[col].Name, usage)
		}
		key[i] = v
	}
	if len(given) != len(key) {
		return nil, fmt.Errorf("composite seed has a column that is not part of the key; %s", usage)
	}
	return key, nil
}

func splitEscaped(raw string) ([]string, error) {
	var parts []string
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '\\':
			i++
			if i == len(raw) || (raw[i] != ',' && raw[i] != '\\') {
				return nil, errors.New(`bad escape in seed: only \, and \\ are allowed`)
			}
			b.WriteByte(raw[i])
		case ',':
			parts = append(parts, b.String())
			b.Reset()
		default:
			b.WriteByte(raw[i])
		}
	}
	return append(parts, b.String()), nil
}

func parseValue(t *schema.Table, col int, text string) (schema.Value, error) {
	c := t.Columns[col]
	switch c.Kind {
	case schema.KindInt, schema.KindBit:
		n, ok := new(big.Int).SetString(text, 10)
		if !ok {
			return schema.Value{}, fmt.Errorf("seed value for %s.%s must be a whole number", t.Name, c.Name)
		}
		return schema.Text(n.String()), nil
	case schema.KindBinary:
		if h, ok := strings.CutPrefix(text, "0x"); ok {
			b, err := hex.DecodeString(h)
			if err != nil {
				return schema.Value{}, fmt.Errorf("seed value for %s.%s is not valid hex", t.Name, c.Name)
			}
			return schema.Text(string(b)), nil
		}
	}
	return schema.Text(text), nil
}
