package netstack

import (
	"encoding/binary"
	"fmt"
	"io"
)

// WriteDatagram writes one length-prefixed datagram: [len:2 BE][data].
func WriteDatagram(w io.Writer, data []byte) error {
	if len(data) > MaxDatagram {
		return fmt.Errorf("datagram too large: %d > %d", len(data), MaxDatagram)
	}
	var hdr [2]byte
	binary.BigEndian.PutUint16(hdr[:], uint16(len(data)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}

// ReadDatagram reads one length-prefixed datagram. Returns io.EOF at clean end.
func ReadDatagram(r io.Reader) ([]byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint16(hdr[:])
	if n == 0 {
		return nil, nil
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, err
	}
	return data, nil
}
