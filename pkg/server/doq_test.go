package server

import "testing"

func TestSetDoQResponseIDZero(t *testing.T) {
	payload := make([]byte, 2+12)
	payload[0], payload[1] = 0x00, 0x0c
	payload[2], payload[3] = 0xab, 0xcd
	setDoQResponseIDZero(&payload)
	if payload[2] != 0 || payload[3] != 0 {
		t.Fatalf("message ID = %x%x, want 0000", payload[2], payload[3])
	}
	if payload[0] != 0x00 || payload[1] != 0x0c {
		t.Fatalf("length prefix modified: %x%x", payload[0], payload[1])
	}

	short := []byte{1, 2, 3}
	setDoQResponseIDZero(&short)
}
