package upstream

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"time"

	"github.com/quic-go/quic-go"
)

const (
	defaultQuicIdleTimeout = time.Second * 30
	quicKeepAlivePeriod    = time.Second * 25

	// Cover one maximum-size DNS message per stream while bounding buffered
	// data per connection for untrusted upstream responses.
	doqStreamReceiveWindow      = 128 * 1024
	doqInitialConnReceiveWindow = 256 * 1024
	doqMaxConnReceiveWindow     = 2 * 1024 * 1024
)

func newClientQuicConfig(idleTimeout time.Duration) *quic.Config {
	if idleTimeout <= 0 {
		idleTimeout = defaultQuicIdleTimeout
	}
	return &quic.Config{
		TokenStore:           quic.NewLRUTokenStore(4, 8),
		MaxIdleTimeout:       idleTimeout,
		KeepAlivePeriod:      quicKeepAlivePeriod,
		HandshakeIdleTimeout: tlsHandshakeTimeout,
	}
}

func newDoQClientQuicConfig(idleTimeout time.Duration) *quic.Config {
	cfg := newClientQuicConfig(idleTimeout)
	// DoQ clients never accept streams initiated by the server.
	cfg.MaxIncomingStreams = -1
	cfg.MaxIncomingUniStreams = -1
	cfg.InitialStreamReceiveWindow = doqStreamReceiveWindow
	cfg.MaxStreamReceiveWindow = doqStreamReceiveWindow
	cfg.InitialConnectionReceiveWindow = doqInitialConnReceiveWindow
	cfg.MaxConnectionReceiveWindow = doqMaxConnReceiveWindow
	return cfg
}

func newHTTP3DialFunc(
	transport *quic.Transport,
	resolve func(context.Context) (*net.UDPAddr, error),
	timeout time.Duration,
) func(context.Context, string, *tls.Config, *quic.Config) (*quic.Conn, error) {
	return func(ctx context.Context, _ string, tlsCfg *tls.Config, quicCfg *quic.Config) (*quic.Conn, error) {
		dialCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		addr, err := resolve(dialCtx)
		if err != nil {
			return nil, err
		}
		return transport.Dial(dialCtx, addr, tlsCfg, quicCfg)
	}
}

func newClientQuicTransport(opt Opt, statelessResetKey *quic.StatelessResetKey) (*quic.Transport, net.PacketConn, error) {
	lc := net.ListenConfig{Control: getSocketControlFunc(socketOpts{
		so_mark:        opt.SoMark,
		bind_to_device: opt.BindToDevice,
	})}
	pc, err := lc.ListenPacket(context.Background(), "udp", "")
	if err != nil {
		return nil, nil, fmt.Errorf("failed to init udp socket for quic, %w", err)
	}
	return &quic.Transport{
		Conn:              pc,
		StatelessResetKey: statelessResetKey,
	}, pc, nil
}
