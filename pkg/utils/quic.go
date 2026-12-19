package utils

import "crypto/rand"

// InitQUICStatelessResetKey generates a per-process random stateless reset
// key. Deriving it from a public interface MAC would let an attacker forge
// stateless reset packets.
func InitQUICStatelessResetKey() (*[32]byte, error) {
	var k [32]byte
	if _, err := rand.Read(k[:]); err != nil {
		return nil, err
	}
	return &k, nil
}
