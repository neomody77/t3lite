//go:build tailcatrtc && rtcfixture

package rtc

import "tailscale.com/tailcfg"

func fixtureNode(n *tailcfg.DERPNode) bool {
	if n.HostName != "127.0.0.1" {
		return false
	}
	n.IPv4, n.IPv6 = "127.0.0.1", "none"
	n.InsecureForTests = true
	return true
}
