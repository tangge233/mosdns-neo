package transport

import (
	"encoding/binary"
	"errors"
	"testing"

	"github.com/tangge233/mosdns-neo/pkg/dnsutils"
)

func TestApplyDoQResponseID(t *testing.T) {
	t.Run("zero id restored", func(t *testing.T) {
		payload := make([]byte, dnsutils.DnsHeaderLen)
		if err := applyDoQResponseID(&payload, 0xabcd); err != nil {
			t.Fatal(err)
		}
		if got := binary.BigEndian.Uint16(payload); got != 0xabcd {
			t.Fatalf("message ID = %#x, want %#x", got, 0xabcd)
		}
	})

	t.Run("non-zero id rejected", func(t *testing.T) {
		payload := make([]byte, dnsutils.DnsHeaderLen)
		payload[0], payload[1] = 0x00, 0x01
		if err := applyDoQResponseID(&payload, 0xabcd); !errors.Is(err, errDoQNonZeroMessageID) {
			t.Fatalf("err = %v, want non-zero message ID error", err)
		}
		if got := binary.BigEndian.Uint16(payload); got != 1 {
			t.Fatalf("payload modified: message ID = %#x", got)
		}
	})

	t.Run("short payload rejected", func(t *testing.T) {
		payload := []byte{0, 0}
		if err := applyDoQResponseID(&payload, 0xabcd); !errors.Is(err, dnsutils.ErrPayloadTooSmall) {
			t.Fatalf("err = %v, want payload too small", err)
		}
	})
}
