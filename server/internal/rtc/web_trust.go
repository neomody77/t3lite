//go:build tailcatrtc && !rtcfixture

package rtc

import "tailscale.com/tailcfg"

func fixtureNode(*tailcfg.DERPNode) bool { return false }
