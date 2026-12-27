package dnsutils

// DoQALPN is the ALPN token for DNS over QUIC (RFC 9250 section 8.1).
const DoQALPN = "doq"

// DoQ error codes defined by RFC 9250 section 4.3.
const (
	DoQNoError          = 0x0
	DoQInternalError    = 0x1
	DoQProtocolError    = 0x2
	DoQRequestCancelled = 0x3
	DoQExcessiveLoad    = 0x4
	DoQUnspecifiedError = 0x5
)
