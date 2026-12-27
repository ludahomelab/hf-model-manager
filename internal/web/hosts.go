package web

import (
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

type hostNames map[string]bool

var dnsLabel = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

func parseHosts(list string) (hostNames, error) {
	names := hostNames{"localhost": true}
	if list == "" {
		return names, nil
	}
	for _, entry := range strings.Split(list, ",") {
		name := strings.TrimSuffix(strings.TrimSpace(entry), ".")
		if len(name) > 253 || strings.Trim(name, "0123456789.") == "" {
			return nil, fmt.Errorf("expected a hostname in -allowed-hosts, got %q", entry)
		}
		for _, label := range strings.Split(name, ".") {
			if !dnsLabel.MatchString(label) {
				return nil, fmt.Errorf("invalid hostname in -allowed-hosts: %q", entry)
			}
		}
		names[strings.ToLower(name)] = true
	}
	return names, nil
}

// Never resolve a client-supplied name. An attacker can point their own
// domain at the server and supply a perfectly matching Origin.
func (names hostNames) allows(authority string) bool {
	host := authority
	bracketed := strings.HasPrefix(authority, "[")
	if bracketed && strings.HasSuffix(authority, "]") {
		host = authority[1 : len(authority)-1]
	} else if strings.Contains(authority, ":") {
		var port string
		var err error
		host, port, err = net.SplitHostPort(authority)
		if err != nil {
			return false
		}
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return !bracketed && names[strings.ToLower(strings.TrimSuffix(host, "."))]
	}
	if ip.Is6() != bracketed || ip.Zone() != "" {
		return false
	}
	// Check assigned addresses on demand so interface changes take effect
	// without a restart or a background polling loop. Fail closed on error.
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, addr := range addrs {
		if network, ok := addr.(*net.IPNet); ok && network.IP.Equal(ip.AsSlice()) {
			return true
		}
	}
	return false
}
