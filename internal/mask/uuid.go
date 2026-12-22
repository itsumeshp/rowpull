package mask

import (
	"encoding/hex"
	"regexp"
	"strings"

	"github.com/itsumeshp/rowpull/internal/schema"
)

const (
	uuidBytes  = 16
	dashedUUID = 36
)

var (
	withDashes    = regexp.MustCompile(`^[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}$`)
	withoutDashes = regexp.MustCompile(`^[0-9A-Fa-f]{32}$`)
)

// uuidData makes a UUID of version 4 (RFC 9562). That version is for random or
// pseudorandom bits, which is what an HMAC gives, and every validator knows it.
// Version 8 would name the method better, but many validators refuse it.
//
// The result is a UUID for every original, also for one that is none: such a
// value must neither get out nor stop the export. The original only decides the
// style. Originals that MySQL considers equal have the same sum and differ in
// the case of the letters at most, so their masks are equal for MySQL as well.
func uuidData(c schema.Column, l limits, original string, sum []byte) string {
	b := append([]byte(nil), sum[:uuidBytes]...)
	b[6] = b[6]&0x0f | 0x40 // Version 4.
	b[8] = b[8]&0x3f | 0x80 // The variant of RFC 9562.
	if c.Kind == schema.KindBinary {
		return string(b)
	}
	out := hex.EncodeToString(b)
	original = strings.TrimRight(original, " ") // Equal for collations that pad.
	plain := withoutDashes.MatchString(original)
	valid := plain || withDashes.MatchString(original)
	// Related columns share the limit, so they agree on values that are no UUIDs.
	if !plain && (valid || l.length >= dashedUUID) {
		out = strings.Join([]string{out[:8], out[8:12], out[12:16], out[16:20], out[20:]}, "-")
	}
	if valid && original == strings.ToUpper(original) && original != strings.ToLower(original) {
		out = strings.ToUpper(out)
	}
	return out
}
