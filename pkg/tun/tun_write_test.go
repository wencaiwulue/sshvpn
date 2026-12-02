package tun

import (
	"os"
	"testing"

	"golang.zx2c4.com/wireguard/device"
	wgtun "golang.zx2c4.com/wireguard/tun"
)

type recordingTUNDevice struct {
	writeCalls int
	packet     []byte
	mtu        int
}

func (d *recordingTUNDevice) File() *os.File { return nil }
func (d *recordingTUNDevice) Read([]byte, int) (int, error) {
	return 0, nil
}
func (d *recordingTUNDevice) Write(buf []byte, offset int) (int, error) {
	d.writeCalls++
	d.packet = append(d.packet[:0], buf[offset:]...)
	// Darwin, FreeBSD and OpenBSD NativeTun.Write prepend a four-byte packet
	// information header and return the raw file-write count.
	return len(d.packet) + 4, nil
}
func (d *recordingTUNDevice) Flush() error { return nil }
func (d *recordingTUNDevice) MTU() (int, error) {
	if d.mtu != 0 {
		return d.mtu, nil
	}
	return 1500, nil
}
func (d *recordingTUNDevice) Name() (string, error) { return "recording", nil }
func (d *recordingTUNDevice) Events() chan wgtun.Event {
	return make(chan wgtun.Event)
}
func (d *recordingTUNDevice) Close() error { return nil }

type shortWriteTUNDevice struct{ recordingTUNDevice }

func (d *shortWriteTUNDevice) Write([]byte, int) (int, error) { return 0, nil }

func TestTunConnWriteDeviceShortWriteReturnsError(t *testing.T) {
	c := &tunConn{ifce: &shortWriteTUNDevice{}}
	n, err := c.Write(make([]byte, device.MessageTransportHeaderSize))
	if err == nil {
		t.Fatal("device short write must return an error, not (0, nil)")
	}
	if n != 0 {
		t.Fatalf("device short write returned n=%d, want 0", n)
	}
}

func TestTunConnWriteOversizedPayloadReturnsError(t *testing.T) {
	d := &recordingTUNDevice{}
	c := &tunConn{ifce: d}
	payload := make([]byte, device.MaxSegmentSize+1)

	var n int
	var err error
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				t.Fatalf("oversized write panicked instead of returning an error: %v", recovered)
			}
		}()
		n, err = c.Write(payload)
	}()
	if err == nil {
		t.Fatal("oversized write must return an error")
	}
	if n != 0 {
		t.Fatalf("oversized write returned n=%d, want 0", n)
	}
	if d.writeCalls != 0 {
		t.Fatalf("oversized write reached device %d times, want 0", d.writeCalls)
	}
}

func TestTunConnWriteAcceptsPacketAtDeviceMTU(t *testing.T) {
	d := &recordingTUNDevice{mtu: 9000}
	c := &tunConn{ifce: d}
	// 9000 is a valid jumbo-MTU packet and is well above Android WireGuard's
	// 2200-byte UDP transport buffer size, which is not a TUN packet limit.
	payload := make([]byte, 9000)

	n, err := c.Write(payload)
	if err != nil {
		t.Fatalf("write at device MTU: %v", err)
	}
	if n != len(payload) {
		t.Fatalf("write returned n=%d, want %d", n, len(payload))
	}
	if d.writeCalls != 1 {
		t.Fatalf("device write calls=%d, want 1", d.writeCalls)
	}
}

func TestTunConnWriteRejectsPacketAboveDeviceMTU(t *testing.T) {
	d := &recordingTUNDevice{mtu: 9000}
	c := &tunConn{ifce: d}

	n, err := c.Write(make([]byte, 9001))
	if err == nil {
		t.Fatal("packet above the device MTU must return an error")
	}
	if n != 0 {
		t.Fatalf("oversized write returned n=%d, want 0", n)
	}
	if d.writeCalls != 0 {
		t.Fatalf("oversized write reached device %d times, want 0", d.writeCalls)
	}
}

func TestTunConnWriteNormalizesNativeHeaderCount(t *testing.T) {
	d := &recordingTUNDevice{}
	c := &tunConn{ifce: d}
	payload := make([]byte, device.MessageTransportHeaderSize)
	for i := range payload {
		payload[i] = byte(i)
	}

	n, err := c.Write(payload)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if n != len(payload) {
		t.Fatalf("write returned n=%d, want len(payload)=%d", n, len(payload))
	}
	if string(d.packet) != string(payload) {
		t.Fatal("device received a different packet payload")
	}
}

func TestTunConnWriteShortPayloadNotSilentlyDropped(t *testing.T) {
	// A sub-header-size payload used to return (0, nil), silently dropping the
	// packet. The length check must fail before the zero-value tunConn's nil
	// device is touched.
	c := &tunConn{}
	n, err := c.Write([]byte{0x01})
	if err == nil {
		t.Fatal("sub-header-size write must return an error, not a silent drop")
	}
	if n != 0 {
		t.Fatalf("sub-header-size write returned n=%d, want 0", n)
	}
}
