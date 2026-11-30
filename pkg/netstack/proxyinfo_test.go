package netstack

import (
	"bytes"
	"net"
	"testing"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
)

func fakeID() stack.TransportEndpointID {
	return stack.TransportEndpointID{
		LocalAddress:  tcpip.AddrFromSlice(net.ParseIP("192.168.1.100").To4()),
		LocalPort:     443,
		RemoteAddress: tcpip.AddrFromSlice(net.ParseIP("10.0.0.1").To4()),
		RemotePort:    54321,
	}
}

func TestProxyInfoRoundTrip(t *testing.T) {
	for _, proto := range []byte{ProtoTCP, ProtoUDP} {
		var buf bytes.Buffer
		if err := WriteProxyInfo(&buf, proto, fakeID()); err != nil {
			t.Fatalf("write: %v", err)
		}
		gotProto, gotID, err := ReadProxyInfo(&buf)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if gotProto != proto {
			t.Errorf("proto = %#x, want %#x", gotProto, proto)
		}
		if gotID.LocalPort != 443 || gotID.RemotePort != 54321 {
			t.Errorf("ports = %d/%d, want 443/54321", gotID.LocalPort, gotID.RemotePort)
		}
		if gotID.LocalAddress.String() != "192.168.1.100" {
			t.Errorf("local addr = %s", gotID.LocalAddress)
		}
		if gotID.RemoteAddress.String() != "10.0.0.1" {
			t.Errorf("remote addr = %s", gotID.RemoteAddress)
		}
	}
}

func TestProxyInfoIPv6RoundTrip(t *testing.T) {
	id := stack.TransportEndpointID{
		LocalAddress:  tcpip.AddrFromSlice(net.ParseIP("2001:db8::1").To16()),
		LocalPort:     53,
		RemoteAddress: tcpip.AddrFromSlice(net.ParseIP("2001:db8::2").To16()),
		RemotePort:    40000,
	}
	var buf bytes.Buffer
	if err := WriteProxyInfo(&buf, ProtoTCP, id); err != nil {
		t.Fatal(err)
	}
	_, got, err := ReadProxyInfo(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if got.LocalAddress.String() != "2001:db8::1" {
		t.Errorf("addr = %s", got.LocalAddress)
	}
}

func TestProxyInfoShortReadFails(t *testing.T) {
	full := &bytes.Buffer{}
	_ = WriteProxyInfo(full, ProtoTCP, fakeID())
	b := full.Bytes()
	for _, n := range []int{0, 1, 3, 7, 10} {
		if _, _, err := ReadProxyInfo(bytes.NewReader(b[:n])); err == nil {
			t.Errorf("truncated at %d bytes: expected error", n)
		}
	}
}

func TestProxyInfoUnknownProtoRejected(t *testing.T) {
	full := &bytes.Buffer{}
	_ = WriteProxyInfo(full, ProtoTCP, fakeID())
	b := append([]byte(nil), full.Bytes()...)
	b[0] = 0x07 // overwrite proto byte (first byte of the stream)
	_, id, err := ReadProxyInfo(bytes.NewReader(b))
	if err == nil {
		t.Error("expected error for unknown proto byte")
	}
	if id.LocalPort != 0 || id.RemotePort != 0 {
		t.Errorf("id = %+v on error, want zero value", id)
	}
}

func TestProxyInfoBadAddrLenRejected(t *testing.T) {
	// Patch each address-length byte to an invalid value (5 is neither 4 nor
	// 16) and append one payload byte so the reads would otherwise succeed:
	// the failure must come from length validation, not from an EOF.
	for _, idx := range []int{5, 6} {
		full := &bytes.Buffer{}
		_ = WriteProxyInfo(full, ProtoTCP, fakeID())
		b := append([]byte(nil), full.Bytes()...)
		b[idx] = 5
		b = append(b, 0xFF)
		_, id, err := ReadProxyInfo(bytes.NewReader(b))
		if err == nil {
			t.Errorf("addr length byte hdr[%d]=5: expected error", idx)
		}
		if id.LocalPort != 0 || id.RemotePort != 0 {
			t.Errorf("id = %+v on error, want zero value", id)
		}
	}
}

func TestTarget(t *testing.T) {
	if got := Target(fakeID()); got != "192.168.1.100:443" {
		t.Errorf("Target = %s", got)
	}
}
