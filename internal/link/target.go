package link

import (
	"net/netip"
	"strings"
)

// isInternalHost reports whether host names this machine or a private network. A public
// short link to such an address would lead its visitors to their own router or to the
// services around them.
//
// Names are not looked up: the service never opens a target itself, and what a name
// resolves to may change after the check.
func isInternalHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if addr, err := netip.ParseAddr(host); err == nil {
		return !isPublicAddr(addr)
	}
	last := host[strings.LastIndexByte(host, '.')+1:]
	switch last {
	case "localhost", "local", "internal":
		return true
	}
	// Browsers also read 127.1, 2130706433 and 0x7f.1 as IPv4 addresses. No public
	// domain ends in a number, so all such spellings are refused.
	return strings.Trim(last, "0123456789") == "" ||
		strings.HasPrefix(last, "0x") && strings.Trim(last[2:], "0123456789abcdef") == ""
}

func isPublicAddr(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	if !addr.Is4() {
		return true
	}
	b := addr.As4()
	thisNetwork := b[0] == 0
	carrierNAT := b[0] == 100 && b[1]&0xc0 == 64 // 100.64.0.0/10
	reserved := b[0] >= 240
	return !thisNetwork && !carrierNAT && !reserved
}
