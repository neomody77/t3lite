package mssclamp

import (
	"encoding/binary"
	"net/netip"
	"reflect"
	"testing"

	"github.com/tailscale/tailcat"
	"tailscale.com/net/packet"
	"tailscale.com/tsd"
	"tailscale.com/types/ipproto"
)

func buildIPv6TCPSyn(flags uint8, opts []byte, partialGSO bool) ([]byte, int) {
	hdrLen := 20 + len(opts)
	tcpSeg := make([]byte, hdrLen)
	binary.BigEndian.PutUint16(tcpSeg[0:2], 51234)
	binary.BigEndian.PutUint16(tcpSeg[2:4], 3773)
	binary.BigEndian.PutUint32(tcpSeg[4:8], 0x11223344)
	tcpSeg[12] = uint8((hdrLen / 4) << 4)
	tcpSeg[13] = flags
	binary.BigEndian.PutUint16(tcpSeg[14:16], 65535)
	copy(tcpSeg[20:], opts)

	pkt := make([]byte, 40+hdrLen)
	pkt[0] = 0x60
	binary.BigEndian.PutUint16(pkt[4:6], uint16(hdrLen))
	pkt[6] = uint8(ipproto.TCP)
	pkt[7] = 64
	src := netip.MustParseAddr("fd7a:115c:a1e0::1").As16()
	dst := netip.MustParseAddr("fd7a:115c:a1e0::2").As16()
	copy(pkt[8:24], src[:])
	copy(pkt[24:40], dst[:])
	copy(pkt[40:], tcpSeg)

	pseudo := tcpPseudoHeaderSum(pkt, 6, hdrLen)
	if partialGSO {
		binary.BigEndian.PutUint16(pkt[40+16:40+18], ^pseudo)
	} else {
		csum := ^onesComplementSum(pkt[40:], pseudo)
		binary.BigEndian.PutUint16(pkt[40+16:40+18], csum)
	}
	return pkt, 40
}

func buildIPv4TCPSynAck(opts []byte, trailingPad int) ([]byte, int) {
	hdrLen := 20 + len(opts)
	totalLen := 20 + hdrLen
	pkt := make([]byte, totalLen+trailingPad)
	pkt[0] = 0x45
	binary.BigEndian.PutUint16(pkt[2:4], uint16(totalLen))
	pkt[8] = 64
	pkt[9] = uint8(ipproto.TCP)
	copy(pkt[12:16], []byte{100, 64, 0, 1})
	copy(pkt[16:20], []byte{100, 64, 0, 2})

	tr := pkt[20:totalLen]
	binary.BigEndian.PutUint16(tr[0:2], 3773)
	binary.BigEndian.PutUint16(tr[2:4], 51234)
	tr[12] = uint8((hdrLen / 4) << 4)
	tr[13] = uint8(packet.TCPSynAck)
	binary.BigEndian.PutUint16(tr[14:16], 64240)
	copy(tr[20:], opts)

	pseudo := tcpPseudoHeaderSum(pkt, 4, hdrLen)
	csum := ^onesComplementSum(tr, pseudo)
	binary.BigEndian.PutUint16(tr[16:18], csum)
	return pkt, 20
}

func readMSSOpt(t *testing.T, tr []byte) uint16 {
	t.Helper()
	dataOff := int(tr[12]>>4) * 4
	opts := tr[20:dataOff]
	for i := 0; i < len(opts); {
		switch opts[i] {
		case 0:
			t.Fatal("MSS option not found")
		case 1:
			i++
		case 2:
			if i+3 >= len(opts) || opts[i+1] != 4 {
				t.Fatalf("malformed MSS option at %d", i)
			}
			return binary.BigEndian.Uint16(opts[i+2 : i+4])
		default:
			i += int(opts[i+1])
		}
	}
	t.Fatal("MSS option not found")
	return 0
}

func TestClampIPv6SynAlignedAndOddAlignedMSS(t *testing.T) {
	cases := []struct {
		name string
		opts []byte
	}{
		{
			name: "aligned MSS with window scale, SACK, and timestamps",
			opts: []byte{
				2, 4, 0x04, 0xc4, // MSS = 1220
				4, 2, // SACK permitted
				8, 10, 0x01, 0x02, 0x03, 0x04, 0, 0, 0, 0, // timestamps
				1, 3, 3, 7, // NOP + WindowScale
			},
		},
		{
			name: "odd-aligned MSS after NOP",
			opts: []byte{
				1,                // NOP forces odd offset for MSS
				2, 4, 0x04, 0xc4, // MSS = 1220
				1, 3, 3, 6, // NOP + WindowScale
				1, 1, 0, // padding + EOL
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pkt, off := buildIPv6TCPSyn(uint8(packet.TCPSyn), tc.opts, false)
			if !ClampPacketTCPSynMSS(pkt, SafeOverlayTCPMSS) {
				t.Fatal("expected MSS to be clamped")
			}
			tr := pkt[off:]
			if got := readMSSOpt(t, tr); got != SafeOverlayTCPMSS {
				t.Fatalf("got MSS %d, want %d", got, SafeOverlayTCPMSS)
			}
			pseudo := tcpPseudoHeaderSum(pkt, 6, len(tr))
			if got := onesComplementSum(tr, pseudo); got != 0xffff {
				t.Fatalf("invalid IPv6 TCP checksum after clamp: got 0x%04x, want 0xffff", got)
			}
		})
	}
}

func TestClampIPv4SynAckWithTrailingPadding(t *testing.T) {
	opts := []byte{
		2, 4, 0x05, 0xb4, // MSS = 1460
		1, 1, 4, 2,
	}
	pkt, off := buildIPv4TCPSynAck(opts, 19)
	totalLen := int(binary.BigEndian.Uint16(pkt[2:4]))
	padBefore := append([]byte(nil), pkt[totalLen:]...)

	if !ClampPacketTCPSynMSS(pkt, SafeOverlayTCPMSS) {
		t.Fatal("expected IPv4 SYN-ACK MSS to be clamped")
	}
	tr := pkt[off:totalLen]
	if got := readMSSOpt(t, tr); got != SafeOverlayTCPMSS {
		t.Fatalf("got MSS %d, want %d", got, SafeOverlayTCPMSS)
	}
	pseudo := tcpPseudoHeaderSum(pkt, 4, len(tr))
	if got := onesComplementSum(tr, pseudo); got != 0xffff {
		t.Fatalf("invalid IPv4 TCP checksum after clamp: got 0x%04x, want 0xffff", got)
	}
	for i := range padBefore {
		if pkt[totalLen+i] != padBefore[i] {
			t.Fatalf("trailing padding mutated at offset %d", i)
		}
	}
}

func TestClampIPv6PartialGSOChecksumPreserved(t *testing.T) {
	opts := []byte{
		2, 4, 0x04, 0xc4, // MSS = 1220
		1, 3, 3, 7,
	}
	pkt, off := buildIPv6TCPSyn(uint8(packet.TCPSyn), opts, true)
	origSum := binary.BigEndian.Uint16(pkt[off+16 : off+18])

	if !ClampPacketTCPSynMSS(pkt, SafeOverlayTCPMSS) {
		t.Fatal("expected GSO partial-checksum SYN MSS to be clamped")
	}
	tr := pkt[off:]
	if got := readMSSOpt(t, tr); got != SafeOverlayTCPMSS {
		t.Fatalf("got MSS %d, want %d", got, SafeOverlayTCPMSS)
	}
	if got := binary.BigEndian.Uint16(tr[16:18]); got != origSum {
		t.Fatalf("partial GSO checksum changed: got 0x%04x, want 0x%04x", got, origSum)
	}
}

func TestClampNoOpCasesDoNotMutate(t *testing.T) {
	t.Run("MSS already <= maxMSS", func(t *testing.T) {
		opts := []byte{2, 4, 0x04, 0x38} // MSS = 1080
		pkt, _ := buildIPv6TCPSyn(uint8(packet.TCPSyn), opts, false)
		orig := append([]byte(nil), pkt...)
		if ClampPacketTCPSynMSS(pkt, SafeOverlayTCPMSS) {
			t.Fatal("expected no-op when MSS already <= maxMSS")
		}
		if !reflect.DeepEqual(pkt, orig) {
			t.Fatal("packet mutated on no-op")
		}
	})

	t.Run("non-SYN TCP packet", func(t *testing.T) {
		opts := []byte{2, 4, 0x05, 0xb4}
		pkt, _ := buildIPv6TCPSyn(uint8(packet.TCPAck), opts, false)
		orig := append([]byte(nil), pkt...)
		if ClampPacketTCPSynMSS(pkt, SafeOverlayTCPMSS) {
			t.Fatal("expected no-op on non-SYN packet")
		}
		if !reflect.DeepEqual(pkt, orig) {
			t.Fatal("packet mutated on non-SYN packet")
		}
	})

	t.Run("bad checksum SYN packet", func(t *testing.T) {
		opts := []byte{2, 4, 0x04, 0xc4}
		pkt, off := buildIPv6TCPSyn(uint8(packet.TCPSyn), opts, false)
		pkt[off+16] ^= 0xff
		orig := append([]byte(nil), pkt...)
		if ClampPacketTCPSynMSS(pkt, SafeOverlayTCPMSS) {
			t.Fatal("expected no-op on bad-checksum packet")
		}
		if !reflect.DeepEqual(pkt, orig) {
			t.Fatal("packet mutated on bad-checksum packet")
		}
	})

	t.Run("truncated buffer", func(t *testing.T) {
		if ClampPacketTCPSynMSS([]byte{0x60, 0x00, 0x00}, SafeOverlayTCPMSS) {
			t.Fatal("expected no-op on truncated packet")
		}
	})
}

func TestTailcatReflectionFieldLayout(t *testing.T) {
	wantSysType := reflect.TypeFor[tsd.System]()
	for _, tc := range []struct {
		name string
		typ  reflect.Type
	}{
		{name: "tailcat.Client", typ: reflect.TypeFor[tailcat.Client]()},
		{name: "tailcat.Server", typ: reflect.TypeFor[tailcat.Server]()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lbField, ok := tc.typ.FieldByName("lb")
			if !ok {
				t.Fatalf("%s missing lb field", tc.name)
			}
			if lbField.Type.Kind() != reflect.Pointer || lbField.Type.Elem().Kind() != reflect.Struct {
				t.Fatalf("%s.lb has unexpected type %v", tc.name, lbField.Type)
			}
			sysField, ok := lbField.Type.Elem().FieldByName("sys")
			if !ok {
				t.Fatalf("%s.lb missing sys field", tc.name)
			}
			if sysField.Type != wantSysType {
				t.Fatalf("%s.lb.sys has type %v, want %v", tc.name, sysField.Type, wantSysType)
			}
		})
	}
	if _, ok := ExtractWrapper(&tailcat.Client{}); ok {
		t.Fatal("expected ExtractWrapper on unstarted Client to return false")
	}
	if _, ok := ExtractWrapper(&tailcat.Server{}); ok {
		t.Fatal("expected ExtractWrapper on unstarted Server to return false")
	}
}
