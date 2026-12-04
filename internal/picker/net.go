package picker

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"
)

// IsPublic reports whether ip is a routable internet address. The catalog
// controls where stage A dials, so it must not be able to point probes at the
// local host, the LAN, CGNAT or the Yggdrasil mesh itself.
func IsPublic(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		if v4[0] == 0 || v4[0] == 10 || v4[0] == 127 {
			return false
		}
		if v4[0] == 169 && v4[1] == 254 {
			return false
		}
		if v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31 {
			return false
		}
		if v4[0] == 192 && v4[1] == 168 {
			return false
		}
		if v4[0] == 192 && v4[1] == 0 && (v4[2] == 0 || v4[2] == 2) {
			return false // 192.0.0.0/24, 192.0.2.0/24
		}
		if v4[0] == 198 && (v4[1] == 18 || v4[1] == 19) {
			return false // 198.18.0.0/15 benchmark
		}
		if v4[0] == 198 && v4[1] == 51 && v4[2] == 100 {
			return false // 198.51.100.0/24 TEST-NET-2
		}
		if v4[0] == 203 && v4[1] == 0 && v4[2] == 113 {
			return false // 203.0.113.0/24 TEST-NET-3
		}
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return false // 100.64.0.0/10, CGNAT
		}
		if v4[0] == 255 && v4[1] == 255 && v4[2] == 255 && v4[3] == 255 {
			return false
		}
		if v4[0] >= 224 {
			return false // multicast and reserved
		}
		return true
	}

	if ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
		return false
	}
	// fc00::/7 unique local.
	if ip[0]&0xfe == 0xfc {
		return false
	}
	// 200::/7 Yggdrasil.
	if ip[0]&0xfe == 0x02 {
		return false
	}
	return true
}

func resolveIP(ctx context.Context, host, port string) (net.IP, error) {
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		return ip, nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(lookupCtx, host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("no addresses for %s", host)
	}
	for _, a := range addrs {
		if a.IP.To4() != nil {
			return a.IP, nil
		}
	}
	return addrs[0].IP, nil
}

func sameNet(a, b net.IP) bool {
	if a == nil || b == nil {
		return false
	}
	a4, b4 := a.To4(), b.To4()
	if a4 != nil && b4 != nil {
		return a4[0] == b4[0] && a4[1] == b4[1] && a4[2] == b4[2]
	}
	if a4 != nil || b4 != nil {
		return false
	}
	a16, b16 := a.To16(), b.To16()
	if a16 == nil || b16 == nil {
		return false
	}
	for i := 0; i < 6; i++ { // /48
		if a16[i] != b16[i] {
			return false
		}
	}
	return true
}
