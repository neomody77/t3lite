package mssclamp

import (
	"encoding/binary"
	"reflect"
	"unsafe"

	"tailscale.com/net/packet"
	"tailscale.com/net/tstun"
	"tailscale.com/tsd"
	"tailscale.com/types/ipproto"
	"tailscale.com/wgengine/filter"
)

// SafeOverlayTCPMSS keeps inner IPv6 TCP packets <= 1180 bytes (1080 payload + 60 IPv6/TCP + 40 options),
// so outer Tailcat WireGuard/UDP/IP headers (<= 80 bytes) fit inside a 1280-MTU Tailscale utun link.
const SafeOverlayTCPMSS uint16 = 1080

const minTCPMSS uint16 = 536

// ExtractWrapper retrieves the underlying *tstun.Wrapper from a *tstun.Wrapper or a
// started *tailcat.Client / *tailcat.Server without panicking if upstream fields change.
func ExtractWrapper(peer any) (*tstun.Wrapper, bool) {
	if peer == nil {
		return nil, false
	}
	if tw, ok := peer.(*tstun.Wrapper); ok && tw != nil {
		return tw, true
	}
	v := reflect.ValueOf(peer)
	if !v.IsValid() || v.Kind() != reflect.Pointer || v.IsNil() {
		return nil, false
	}
	elem := v.Elem()
	if elem.Kind() != reflect.Struct {
		return nil, false
	}
	lb := elem.FieldByName("lb")
	if !lb.IsValid() || lb.Kind() != reflect.Pointer || lb.IsNil() {
		return nil, false
	}
	lbElem := lb.Elem()
	if lbElem.Kind() != reflect.Struct {
		return nil, false
	}
	sys := lbElem.FieldByName("sys")
	if !sys.IsValid() || !sys.CanAddr() || sys.Type() != reflect.TypeFor[tsd.System]() {
		return nil, false
	}
	sysPtr := reflect.NewAt(sys.Type(), unsafe.Pointer(sys.UnsafeAddr())).Interface().(*tsd.System)
	return sysPtr.Tun.GetOK()
}

// Install attaches bidirectional TCP SYN/SYN-ACK MSS clamping hooks onto the
// peer's tstun.Wrapper using the atomic AppConnector intercept slots that are
// safe to update while the wrapper is running and execute on netstack's injected path.
func Install(peer any, maxMSS uint16) bool {
	if maxMSS < minTCPMSS {
		return false
	}
	tw, ok := ExtractWrapper(peer)
	if !ok || tw == nil {
		return false
	}
	prevOut := tw.PreFilterPacketOutboundToWireGuardAppConnectorIntercept.Load()
	tw.PreFilterPacketOutboundToWireGuardAppConnectorIntercept.Store(func(p *packet.Parsed, w *tstun.Wrapper) filter.Response {
		ClampParsedTCPSynMSS(p, maxMSS)
		if prevOut != nil {
			return prevOut(p, w)
		}
		return filter.Accept
	})
	prevIn := tw.PostFilterPacketInboundFromWireGuardAppConnector.Load()
	tw.PostFilterPacketInboundFromWireGuardAppConnector.Store(func(p *packet.Parsed, w *tstun.Wrapper) filter.Response {
		ClampParsedTCPSynMSS(p, maxMSS)
		if prevIn != nil {
			return prevIn(p, w)
		}
		return filter.Accept
	})
	return true
}

func ClampPacketTCPSynMSS(pkt []byte, maxMSS uint16) bool {
	var p packet.Parsed
	p.Decode(pkt)
	return ClampParsedTCPSynMSS(&p, maxMSS)
}

func ClampParsedTCPSynMSS(p *packet.Parsed, maxMSS uint16) bool {
	if p == nil || p.IPProto != ipproto.TCP || (p.TCPFlags&packet.TCPSyn) == 0 || maxMSS < minTCPMSS {
		return false
	}
	b := p.Buffer()
	var tr []byte
	switch p.IPVersion {
	case 4:
		if len(b) < 20 || b[9] != uint8(ipproto.TCP) {
			return false
		}
		ihl := int(b[0]&0x0f) * 4
		totalLen := int(binary.BigEndian.Uint16(b[2:4]))
		if ihl < 20 || totalLen < ihl+20 || totalLen > len(b) {
			return false
		}
		if (binary.BigEndian.Uint16(b[6:8]) & 0x3fff) != 0 {
			return false
		}
		tr = b[ihl:totalLen]
	case 6:
		if len(b) < 40 || b[6] != uint8(ipproto.TCP) {
			return false
		}
		payLen := int(binary.BigEndian.Uint16(b[4:6]))
		totalLen := 40 + payLen
		if payLen < 20 || totalLen > len(b) {
			return false
		}
		tr = b[40:totalLen]
	default:
		return false
	}
	if len(tr) < 20 || (tr[13]&0x02) == 0 {
		return false
	}
	dataOff := int(tr[12]>>4) * 4
	if dataOff <= 20 || dataOff > len(tr) {
		return false
	}
	opts := tr[20:dataOff]
	for i := 0; i < len(opts); {
		kind := opts[i]
		if kind == 0 {
			break
		}
		if kind == 1 {
			i++
			continue
		}
		if i+1 >= len(opts) {
			return false
		}
		optLen := int(opts[i+1])
		if optLen < 2 || i+optLen > len(opts) {
			return false
		}
		if kind == 2 && optLen == 4 {
			oldMSS := binary.BigEndian.Uint16(opts[i+2 : i+4])
			if oldMSS <= maxMSS {
				return false
			}
			pseudoSum := tcpPseudoHeaderSum(b, p.IPVersion, len(tr))
			fullValid := onesComplementSum(tr, pseudoSum) == 0xffff
			partialGSO := binary.BigEndian.Uint16(tr[16:18]) == ^pseudoSum
			if !fullValid && !partialGSO {
				return false
			}
			binary.BigEndian.PutUint16(opts[i+2:i+4], maxMSS)
			if fullValid {
				tr[16], tr[17] = 0, 0
				csum := ^onesComplementSum(tr, pseudoSum)
				binary.BigEndian.PutUint16(tr[16:18], csum)
			}
			return true
		}
		i += optLen
	}
	return false
}

func tcpPseudoHeaderSum(b []byte, ipVersion uint8, tcpLen int) uint32Sum {
	var sum uint32
	switch ipVersion {
	case 4:
		sum += uint32(binary.BigEndian.Uint16(b[12:14]))
		sum += uint32(binary.BigEndian.Uint16(b[14:16]))
		sum += uint32(binary.BigEndian.Uint16(b[16:18]))
		sum += uint32(binary.BigEndian.Uint16(b[18:20]))
		sum += uint32(ipproto.TCP)
		sum += uint32(tcpLen)
	case 6:
		for i := 8; i < 40; i += 2 {
			sum += uint32(binary.BigEndian.Uint16(b[i : i+2]))
		}
		sum += uint32(tcpLen >> 16)
		sum += uint32(tcpLen & 0xffff)
		sum += uint32(ipproto.TCP)
	}
	return uint32Sum(foldSum(sum))
}

type uint32Sum = uint16

func onesComplementSum(data []byte, initSum uint16) uint16 {
	sum := uint32(initSum)
	i := 0
	for ; i+1 < len(data); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(data[i : i+2]))
	}
	if i < len(data) {
		sum += uint32(data[i]) << 8
	}
	return foldSum(sum)
}

func foldSum(sum uint32) uint16 {
	for (sum >> 16) != 0 {
		sum = (sum & 0xffff) + (sum >> 16)
	}
	return uint16(sum)
}
