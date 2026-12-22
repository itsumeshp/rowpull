// Package fixture holds the fake shop schema and data used by the tests.
package fixture

import _ "embed"

// Schema creates every fixture table in the current database.
//
//go:embed schema.sql
var Schema string

// Data fills the fixture tables.
//
//go:embed data.sql
var Data string

// Reader creates the read-only database user.
//
//go:embed reader.sql
var Reader string

// Relations is the relations file that matches Schema.
//
//go:embed relations.json
var Relations []byte

// Policy is a reviewed masking policy for Schema and Relations.
//
//go:embed policy.json
var Policy []byte
