package server

import (
	"errors"
	"strings"

	"go.uber.org/zap"
)

var (
	errListenerCtxCanceled   = errors.New("listener ctx canceled")
	errConnectionCtxCanceled = errors.New("connection ctx canceled")
)

var (
	nopLogger = zap.NewNop()
)

// normalizeServerName canonicalizes a TLS SNI server name for DNS policy
// matching. DNS names are case-insensitive (RFC 4343).
func normalizeServerName(s string) string {
	return strings.ToLower(s)
}
