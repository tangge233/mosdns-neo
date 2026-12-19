package dnsutils

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/IrineSistiana/mosdns/v5/pkg/pool"
)

func TestReadRawMsgFromTCP(t *testing.T) {
	payload := bytes.Repeat([]byte{0xab}, 9000)
	frame := make([]byte, 2+len(payload))
	binary.BigEndian.PutUint16(frame[:2], uint16(len(payload)))
	copy(frame[2:], payload)

	got, err := ReadRawMsgFromTCP(bytes.NewReader(frame))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.ReleaseBuf(got)
	if !bytes.Equal(*got, payload) {
		t.Fatalf("payload mismatch, got %d bytes", len(*got))
	}
}

func TestReadRawMsgFromTCP_RejectsShortAndTruncated(t *testing.T) {
	for name, frame := range map[string][]byte{
		"short":     {0x00, 0x0c},
		"truncated": {0x00, 0x20, 1, 2, 3},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := ReadRawMsgFromTCP(bytes.NewReader(frame)); err == nil {
				pool.ReleaseBuf(got)
				t.Fatal("expected error")
			}
		})
	}
}

func TestReadRawMsgFromTCP_StalledBody(t *testing.T) {
	r := io.MultiReader(bytes.NewReader([]byte{0xff, 0xff}), errReader{})
	if got, err := ReadRawMsgFromTCP(r); err == nil {
		pool.ReleaseBuf(got)
		t.Fatal("expected error")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("stalled") }
