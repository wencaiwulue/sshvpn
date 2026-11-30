package netstack

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestDatagramRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	packets := [][]byte{[]byte("hello"), bytes.Repeat([]byte{0xAB}, 3000), []byte("")}
	for _, p := range packets {
		if err := WriteDatagram(&buf, p); err != nil {
			t.Fatalf("write %d bytes: %v", len(p), err)
		}
	}
	r := bytes.NewReader(buf.Bytes())
	for i, want := range packets {
		got, err := ReadDatagram(r)
		if err != nil {
			t.Fatalf("packet %d: %v", i, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("packet %d: got %d bytes, want %d", i, len(got), len(want))
		}
	}
	if _, err := ReadDatagram(r); !errors.Is(err, io.EOF) {
		t.Errorf("after last packet: err = %v, want io.EOF", err)
	}
}

func TestDatagramSequentialReadsPreserveBoundaries(t *testing.T) {
	var buf bytes.Buffer
	_ = WriteDatagram(&buf, []byte("GET"))
	_ = WriteDatagram(&buf, []byte("PI"))
	r := bytes.NewReader(buf.Bytes())
	first, _ := ReadDatagram(r)
	second, _ := ReadDatagram(r)
	if string(first) != "GET" || string(second) != "PI" {
		t.Errorf("boundaries lost: %q %q", first, second)
	}
}

func TestWriteDatagramRejectsOversized(t *testing.T) {
	err := WriteDatagram(&bytes.Buffer{}, make([]byte, MaxDatagram+1))
	if err == nil {
		t.Error("expected error for oversized datagram")
	}
}

func TestDatagramTruncated(t *testing.T) {
	var buf bytes.Buffer
	_ = WriteDatagram(&buf, []byte("0123456789"))
	if _, err := ReadDatagram(bytes.NewReader(buf.Bytes()[:7])); err == nil {
		t.Error("expected error on truncated datagram")
	}
}
