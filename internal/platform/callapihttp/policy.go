// Package callapihttp provides the private, public-HTTPS transport for Call API.
package callapihttp

import (
	"context"
	"net"
	"net/netip"
	"time"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

// Conservative special-purpose exclusions from IANA's IPv4/IPv6 registries,
// reviewed 2026-12-16. Some excluded special-purpose services are publicly routed.
var blockedIPv4 = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.31.196.0/24"), netip.MustParsePrefix("192.52.193.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("192.175.48.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"), netip.MustParsePrefix("240.0.0.0/4"),
}

var publicIPv6 = netip.MustParsePrefix("2000::/3")
var blockedIPv6 = []netip.Prefix{
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("2620:4f:8000::/48"),
	netip.MustParsePrefix("3fff::/20"),
}

// AllowedAddress is an application policy, not a test of recipient trust.
func AllowedAddress(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" || addr.Is4In6() || !addr.IsGlobalUnicast() {
		return false
	}
	prefixes := blockedIPv4
	if addr.Is6() {
		if !publicIPv6.Contains(addr) {
			return false
		}
		prefixes = blockedIPv6
	}
	for _, prefix := range prefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

type dialPlan struct {
	authority string
	host      string
	port      string
	addresses []netip.Addr
}

func (c *Client) resolvePlan(ctx context.Context, host, port string) (dialPlan, error) {
	plan := dialPlan{authority: net.JoinHostPort(host, port), host: host, port: port}
	addresses := []netip.Addr{}
	if addr, err := netip.ParseAddr(host); err == nil {
		addresses = append(addresses, addr)
	} else {
		var err error
		addresses, err = c.resolve(ctx, "ip", host)
		if ctx.Err() != nil {
			return plan, ctx.Err()
		}
		if err != nil || len(addresses) == 0 {
			return plan, failure("resolve_http_destination", "lookup_failed", constants.HTTPTransportFailed, nil)
		}
	}
	seen := make(map[netip.Addr]bool, len(addresses))
	for _, addr := range addresses {
		if !AllowedAddress(addr) {
			return plan, failure("resolve_http_destination", "address_blocked", constants.HTTPDestinationBlocked, nil)
		}
		if !seen[addr] {
			seen[addr] = true
			plan.addresses = append(plan.addresses, addr)
		}
	}
	return plan, nil
}

// connect tries only prevalidated literals, dividing the existing deadline rather
// than resetting it. No fallback is possible after a TCP connection is selected.
func (c *Client) connect(ctx context.Context, plan dialPlan) (net.Conn, error) {
	deadline, _ := ctx.Deadline() // Do requires a deadline before resolution.
	for i, addr := range plan.addresses {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		budget := time.Until(deadline) / time.Duration(len(plan.addresses)-i)
		dialCtx, cancel := context.WithTimeout(ctx, budget)
		conn, err := c.dial(dialCtx, "tcp", net.JoinHostPort(addr.String(), plan.port))
		cancel()
		if err != nil {
			continue
		}
		if conn == nil {
			return nil, configuration("dial_returned_no_connection")
		}
		peer := conn.RemoteAddr()
		if peer != nil {
			endpoint, err := netip.ParseAddrPort(peer.String())
			if err == nil && endpoint.Addr() == addr && endpoint.Port() != 0 &&
				peer.String() == net.JoinHostPort(addr.String(), plan.port) {
				return conn, nil
			}
		}
		_ = conn.Close()
		return nil, failure("connect_http_destination", "peer_mismatch", constants.HTTPDestinationBlocked, nil)
	}
	return nil, failure("connect_http_destination", "connection_failed", constants.HTTPTransportFailed, ctx.Err())
}
