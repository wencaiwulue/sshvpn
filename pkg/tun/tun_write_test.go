package tun

import "testing"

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
