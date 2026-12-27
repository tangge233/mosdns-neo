/*
 * Copyright (C) 2020-2022, IrineSistiana
 *
 * This file is part of mosdns-neo.
 *
 * mosdns-neo is free software: you can redistribute it and/or modify
 * it under the terms of the GNU General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * mosdns-neo is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU General Public License for more details.
 *
 * You should have received a copy of the GNU General Public License
 * along with this program.  If not, see <https://www.gnu.org/licenses/>.
 */

package bootstrap

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/dnsutils"
	"go.uber.org/zap"
)

const (
	minimumUpdateInterval = time.Minute * 5
	retryInterval         = time.Second * 2
	queryTimeout          = time.Second * 5
	bootstrapUDPBufSize   = 1200

	// Cap bootstrap TTLs so a single response cannot pin a bootstrap address
	// for years. The updater still refreshes more frequently when TTL is short.
	maxBootstrapTTL = 3600
)

var (
	errNoAddrInResp = errors.New("resp does not have ip address")
	errInvalidResp  = errors.New("invalid bootstrap response")
	errAddrExpired  = errors.New("bootstrap address expired")
	errAddrNotReady = errors.New("bootstrap address is not ready")
)

// Resolver resolves fqdn for the given DNS query type.
type Resolver func(ctx context.Context, fqdn string, qt uint16) (netip.Addr, uint32, error)

func New(
	host string,
	port uint16,
	bootstrapServer netip.AddrPort,
	bootstrapVer int, // 0,4,6
	logger *zap.Logger, // not nil
) (*Bootstrap, error) {
	sp := new(Bootstrap)
	sp.fqdn = dns.Fqdn(host)
	sp.port = port
	if !bootstrapServer.IsValid() {
		return nil, errors.New("invalid bootstrap server address")
	}
	sp.bootstrap = net.UDPAddrFromAddrPort(bootstrapServer)
	qt, ok := bootstrapVer2Qt(bootstrapVer)
	if !ok {
		return nil, fmt.Errorf("invalid bootstrap version %d", bootstrapVer)
	}
	sp.qt = qt
	sp.logger = logger
	return sp, nil
}

// NewWithResolver creates a Bootstrap that resolves the upstream server
// address through resolver instead of querying a bootstrap DNS server directly.
func NewWithResolver(
	host string,
	port uint16,
	bootstrapVer int, // 0,4,6; 0 means 4
	resolver Resolver,
	logger *zap.Logger, // not nil
) (*Bootstrap, error) {
	if resolver == nil {
		return nil, errors.New("resolver is nil")
	}
	qt, ok := bootstrapVer2Qt(bootstrapVer)
	if !ok {
		return nil, fmt.Errorf("invalid bootstrap version %d", bootstrapVer)
	}
	sp := new(Bootstrap)
	sp.fqdn = dns.Fqdn(host)
	sp.port = port
	sp.qt = qt
	sp.resolver = resolver
	sp.logger = logger
	return sp, nil
}

type Bootstrap struct {
	fqdn      string
	port      uint16
	bootstrap *net.UDPAddr
	resolver  Resolver
	qt        uint16      // dns.TypeA or dns.TypeAAAA
	logger    *zap.Logger // not nil

	m          sync.Mutex
	updating   bool
	updateDone chan struct{}
	nextUpdate time.Time
	addrExpire time.Time
	addrStr    string
	lastErr    error
}

func (sp *Bootstrap) GetAddrPortStr(ctx context.Context) (string, error) {
	for {
		sp.tryUpdate()

		sp.m.Lock()
		addr := sp.addrStr
		expire := sp.addrExpire
		updating := sp.updating
		done := sp.updateDone
		lastErr := sp.lastErr
		sp.m.Unlock()

		if addr != "" && (expire.IsZero() || !time.Now().After(expire)) {
			return addr, nil
		}

		if updating {
			select {
			case <-ctx.Done():
				return "", context.Cause(ctx)
			case <-done:
			}
			continue
		}

		if addr == "" {
			if lastErr != nil {
				return "", lastErr
			}
			return "", errAddrNotReady
		}
		return "", errAddrExpired
	}
}

func (sp *Bootstrap) tryUpdate() {
	sp.m.Lock()
	if sp.updating || time.Now().Before(sp.nextUpdate) {
		sp.m.Unlock()
		return
	}
	sp.updating = true
	done := make(chan struct{})
	sp.updateDone = done
	sp.m.Unlock()

	go func() {
		defer func() {
			sp.m.Lock()
			sp.updating = false
			close(done)
			sp.m.Unlock()
		}()

		ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
		defer cancel()
		start := time.Now()
		addr, ttl, err := sp.updateAddr(ctx)
		now := time.Now()
		if err != nil {
			sp.m.Lock()
			sp.nextUpdate = now.Add(retryInterval)
			sp.lastErr = err
			sp.m.Unlock()
			sp.logger.Check(zap.WarnLevel, "failed to update bootstrap addr").Write(
				zap.String("fqdn", sp.fqdn),
				zap.Error(err),
			)
			return
		}
		updateInterval := time.Second * time.Duration(ttl)
		if updateInterval < minimumUpdateInterval {
			updateInterval = minimumUpdateInterval
		}
		sp.m.Lock()
		sp.nextUpdate = now.Add(updateInterval)
		sp.m.Unlock()
		sp.logger.Check(zap.DebugLevel, "bootstrap addr updated").Write(
			zap.String("fqdn", sp.fqdn),
			zap.Stringer("addr", addr),
			zap.Duration("ttl", updateInterval),
			zap.Duration("elapse", time.Since(start)),
		)
	}()
}

func (sp *Bootstrap) updateAddr(ctx context.Context) (netip.Addr, uint32, error) {
	addr, ttl, err := sp.resolveWith(ctx, sp.qt)
	if err != nil {
		return netip.Addr{}, 0, err
	}

	addrPort := netip.AddrPortFrom(addr, sp.port).String()
	validity := time.Second * time.Duration(ttl)
	if validity < minimumUpdateInterval {
		validity = minimumUpdateInterval
	}
	sp.m.Lock()
	sp.addrStr = addrPort
	// Keep a refresh grace window before rejecting the cached address.
	sp.addrExpire = time.Now().Add(validity + minimumUpdateInterval)
	sp.lastErr = nil
	sp.m.Unlock()
	return addr, ttl, nil
}

func (sp *Bootstrap) resolveWith(ctx context.Context, qt uint16) (netip.Addr, uint32, error) {
	if sp.resolver == nil {
		return sp.resolve(ctx, qt)
	}
	addr, ttl, err := sp.resolver(ctx, sp.fqdn, qt)
	if err != nil {
		return netip.Addr{}, 0, err
	}
	if !addr.IsValid() {
		return netip.Addr{}, 0, fmt.Errorf("%w: resolver returned invalid address", errInvalidResp)
	}
	switch qt {
	case dns.TypeA:
		if !addr.Is4() {
			return netip.Addr{}, 0, fmt.Errorf("%w: resolver returned non-IPv4 address %s", errInvalidResp, addr)
		}
	case dns.TypeAAAA:
		if !addr.Is6() || addr.Is4In6() {
			return netip.Addr{}, 0, fmt.Errorf("%w: resolver returned non-IPv6 address %s", errInvalidResp, addr)
		}
	}
	return addr, clampBootstrapTTL(ttl), nil
}

func (sp *Bootstrap) resolve(ctx context.Context, qt uint16) (netip.Addr, uint32, error) {
	q := new(dns.Msg)
	q.SetQuestion(sp.fqdn, qt)
	q.SetEdns0(bootstrapUDPBufSize, false)
	q.Id = randomDNSID()

	c, err := net.DialUDP("udp", nil, sp.bootstrap)
	if err != nil {
		return netip.Addr{}, 0, err
	}
	defer c.Close()

	if _, err := dnsutils.WriteMsgToUDP(c, q); err != nil {
		return netip.Addr{}, 0, fmt.Errorf("failed to write query, %w", err)
	}

	stopWrite := make(chan struct{})
	defer close(stopWrite)
	writeErrC := make(chan error, 1)
	go func() {
		retryTicker := time.NewTicker(time.Second)
		defer retryTicker.Stop()
		for {
			select {
			case <-stopWrite:
				return
			case <-ctx.Done():
				return
			case <-retryTicker.C:
				if _, err := dnsutils.WriteMsgToUDP(c, q); err != nil {
					select {
					case writeErrC <- err:
					default:
					}
					return
				}
			}
		}
	}()

	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(queryTimeout)
	}
	if err := c.SetReadDeadline(deadline); err != nil {
		return netip.Addr{}, 0, fmt.Errorf("failed to set read deadline, %w", err)
	}

	var lastErr error
	for {
		if err := ctx.Err(); err != nil {
			return netip.Addr{}, 0, context.Cause(ctx)
		}
		select {
		case err := <-writeErrC:
			return netip.Addr{}, 0, fmt.Errorf("failed to write query, %w", err)
		default:
		}

		resp, _, err := dnsutils.ReadMsgFromUDP(c, bootstrapUDPBufSize)
		if err != nil {
			if ctx.Err() != nil {
				return netip.Addr{}, 0, context.Cause(ctx)
			}
			select {
			case writeErr := <-writeErrC:
				return netip.Addr{}, 0, fmt.Errorf("failed to write query, %w", writeErr)
			default:
			}
			if lastErr != nil {
				return netip.Addr{}, 0, fmt.Errorf("failed to read bootstrap resp: %w (last rejected resp: %v)", err, lastErr)
			}
			return netip.Addr{}, 0, fmt.Errorf("failed to read bootstrap resp, %w", err)
		}

		addr, ttl, err := sp.validateResp(q, qt, resp)
		if err == nil {
			return addr, ttl, nil
		}
		if errors.Is(err, errInvalidResp) {
			lastErr = err
			continue
		}
		return netip.Addr{}, 0, err
	}
}

func (sp *Bootstrap) validateResp(q *dns.Msg, qt uint16, resp *dns.Msg) (netip.Addr, uint32, error) {
	return ValidateResponse(sp.fqdn, qt, q, resp)
}

// ValidateResponse validates resp against query q for fqdn and qt and returns
// the resolved address and clamped TTL.
func ValidateResponse(fqdn string, qt uint16, q, resp *dns.Msg) (netip.Addr, uint32, error) {
	if resp == nil {
		return netip.Addr{}, 0, fmt.Errorf("%w: nil message", errInvalidResp)
	}
	if !resp.Response {
		return netip.Addr{}, 0, fmt.Errorf("%w: QR bit is not set", errInvalidResp)
	}
	if resp.Id != q.Id {
		return netip.Addr{}, 0, fmt.Errorf("%w: transaction ID mismatch", errInvalidResp)
	}
	if resp.Opcode != q.Opcode {
		return netip.Addr{}, 0, fmt.Errorf("%w: opcode mismatch", errInvalidResp)
	}
	if len(resp.Question) != 1 {
		return netip.Addr{}, 0, fmt.Errorf("%w: expected one question", errInvalidResp)
	}
	gotQ := resp.Question[0]
	wantQ := q.Question[0]
	if !strings.EqualFold(dns.Fqdn(gotQ.Name), dns.Fqdn(wantQ.Name)) {
		return netip.Addr{}, 0, fmt.Errorf("%w: question name mismatch", errInvalidResp)
	}
	if gotQ.Qtype != wantQ.Qtype || gotQ.Qclass != wantQ.Qclass {
		return netip.Addr{}, 0, fmt.Errorf("%w: question type or class mismatch", errInvalidResp)
	}
	if resp.Rcode != dns.RcodeSuccess {
		return netip.Addr{}, 0, errNoAddrInResp
	}

	// Follow a CNAME chain in the answer section. Only records owned by the
	// queried name or by a CNAME target reachable from it are trusted.
	allowed := map[string]struct{}{
		strings.ToLower(dns.Fqdn(fqdn)): {},
	}
	for changed := true; changed; {
		changed = false
		for _, rr := range resp.Answer {
			cname, ok := rr.(*dns.CNAME)
			if !ok {
				continue
			}
			owner := strings.ToLower(dns.Fqdn(cname.Hdr.Name))
			if _, ok := allowed[owner]; !ok {
				continue
			}
			target := strings.ToLower(dns.Fqdn(cname.Target))
			if _, ok := allowed[target]; !ok {
				allowed[target] = struct{}{}
				changed = true
			}
		}
	}

	for _, rr := range resp.Answer {
		switch v := rr.(type) {
		case *dns.A:
			if qt != dns.TypeA {
				continue
			}
			if _, ok := allowed[strings.ToLower(dns.Fqdn(v.Hdr.Name))]; !ok {
				continue
			}
			addr, ok := netip.AddrFromSlice(v.A)
			if !ok {
				continue
			}
			addr = addr.Unmap()
			if addr.Is4() {
				return addr, clampBootstrapTTL(v.Hdr.Ttl), nil
			}
		case *dns.AAAA:
			if qt != dns.TypeAAAA {
				continue
			}
			if _, ok := allowed[strings.ToLower(dns.Fqdn(v.Hdr.Name))]; !ok {
				continue
			}
			addr, ok := netip.AddrFromSlice(v.AAAA)
			if !ok || !addr.Is6() || addr.Is4In6() {
				continue
			}
			return addr, clampBootstrapTTL(v.Hdr.Ttl), nil
		}
	}

	return netip.Addr{}, 0, errNoAddrInResp
}

func clampBootstrapTTL(ttl uint32) uint32 {
	if ttl > maxBootstrapTTL {
		return maxBootstrapTTL
	}
	return ttl
}

func randomDNSID() uint16 {
	var b [2]byte
	if _, err := rand.Read(b[:]); err == nil {
		return binary.BigEndian.Uint16(b[:])
	}
	return dns.Id()
}

func bootstrapVer2Qt(ver int) (uint16, bool) {
	switch ver {
	case 0, 4:
		return dns.TypeA, true
	case 6:
		return dns.TypeAAAA, true
	default:
		return 0, false
	}
}
