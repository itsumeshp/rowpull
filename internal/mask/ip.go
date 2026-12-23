package mask

import (
	"net/netip"
	"strings"

	"github.com/itsumeshp/rowpull/internal/schema"
)

// ipData makes an IP address that belongs to nobody. IPv4 comes from 240.0.0.0/4,
// which is reserved and never routed, and IPv6 from 2001:db8::/32, which is only for
// documentation. A value that is no address becomes an IPv4 one, so that it neither
// gets out nor stops the export. The original only decides the kind.
func ipData(c schema.Column, l limits, original string, sum []byte) string {
	six := false
	text := c.Kind == schema.KindString
	if text {
		at, err := netip.ParseAddr(strings.TrimSpace(original))
		six = err == nil && at.Is6()
	} else {
		if at, err := netip.ParseAddr(original); err == nil && c.Length > ipv6Bytes {
			six, text = at.Is6(), true // Text in a binary column.
		} else {
			six = len(original) == ipv6Bytes || l.length == ipv6Bytes && c.DataType == "binary"
		}
	}
	var out netip.Addr
	if six {
		b := [ipv6Bytes]byte{0x20, 0x01, 0x0d, 0xb8}
		from := 4
		if text && l.length < longestIPv6 {
			// The start and one group are 14 characters, and each further group takes 5.
			from = ipv6Bytes - 2*min(4, (l.length-9)/5)
		}
		copy(b[from:], sum)
		out = netip.AddrFrom16(b)
	} else {
		b := [ipv4Bytes]byte(sum)
		b[0] |= 0xf0
		if b == [ipv4Bytes]byte{255, 255, 255, 255} {
			b[3] = 254 // All ones is the broadcast address.
		}
		out = netip.AddrFrom4(b)
	}
	if text {
		return out.String()
	}
	return string(out.AsSlice())
}
