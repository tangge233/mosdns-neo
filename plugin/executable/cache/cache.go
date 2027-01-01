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
 * along with this program.  If not, see <http://www.gnu.org/licenses/>.
 */

package cache

import (
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/miekg/dns"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/tangge233/mosdns-neo/coremain"
	pkgcache "github.com/tangge233/mosdns-neo/pkg/cache"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/pkg/utils"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
	"go.uber.org/zap"
	"golang.org/x/time/rate"
	"google.golang.org/protobuf/proto"
)

const (
	PluginType = "cache"
)

func init() {
	coremain.RegNewPluginFunc(PluginType, Init, func() any { return new(Args) })
	sequence.MustRegExecQuickSetup(PluginType, quickSetupCache)
}

const (
	minimumChangesToDump   = 1024
	dumpHeader             = "mosdns_neo_cache_v3"
	dumpBlockSize          = 128
	dumpMaximumBlockLength = 1 << 20 // 1M block. 8kb pre entry. Should be enough.
	maxDumpUploadSize      = 128 << 20
	maxDumpDecompressed    = 512 << 20
	maxDumpEntries         = 1 << 20
	maxDumpExpiration      = time.Hour * 24 * 365 * 10
	maxCacheTTLSeconds     = int64(maxDumpExpiration / time.Second)
)

var _ sequence.RecursiveExecutable = (*Cache)(nil)

type Args struct {
	Size         int    `yaml:"size"`
	LazyCacheTTL int    `yaml:"lazy_cache_ttl"`
	DumpFile     string `yaml:"dump_file"`
	DumpInterval int    `yaml:"dump_interval"`
	Algorithm    string `yaml:"algorithm"` // sieve (default) | clock | wtinylfu
	// LazyUpdateQPS caps how many background refreshes may start per second.
	// Zero disables background refreshes while still serving stale responses.
	LazyUpdateQPS *float64 `yaml:"lazy_update_qps"`
	// LazyUpdateConcurrent caps simultaneous background refreshes.
	LazyUpdateConcurrent int `yaml:"lazy_update_concurrent"`
	// LazyRetryInterval is the cooldown in seconds before retrying a key whose
	// last background refresh failed.
	LazyRetryInterval int `yaml:"lazy_update_retry_interval"`
	// LazyMaxRetry limits consecutive failed background refreshes per key.
	// Once exhausted, the cache slot expires so the next query goes upstream
	// through the normal foreground path.
	LazyMaxRetry int `yaml:"lazy_max_retry"`
}

func (a *Args) init() {
	utils.SetDefaultUnsignNum(&a.Size, 1024)
	if a.Size < 1024 {
		a.Size = 1024
	}
	utils.SetDefaultUnsignNum(&a.DumpInterval, 600)
	if a.Algorithm == "" {
		a.Algorithm = "sieve"
	}
	initLazyArgs(a)
}

func (a *Args) validate() error {
	if a.LazyCacheTTL < 0 {
		return fmt.Errorf("invalid lazy_cache_ttl %d: must be >= 0", a.LazyCacheTTL)
	}
	if int64(a.LazyCacheTTL) > maxCacheTTLSeconds {
		return fmt.Errorf("invalid lazy_cache_ttl %d: must be <= %d", a.LazyCacheTTL, maxCacheTTLSeconds)
	}
	if int64(a.DumpInterval) > maxCacheTTLSeconds {
		return fmt.Errorf("invalid dump_interval %d: must be <= %d", a.DumpInterval, maxCacheTTLSeconds)
	}
	if _, err := parseEvictionKind(a.Algorithm); err != nil {
		return err
	}
	return validateLazyArgs(a)
}

type Cache struct {
	args *Args

	logger      *zap.Logger
	backend     *store
	closeOnce   sync.Once
	closeNotify chan struct{}
	dumpMu      sync.Mutex
	dumpWG      sync.WaitGroup
	updatedKey  atomic.Uint64

	lazyMu             sync.Mutex
	lazyInflight       map[string]struct{}
	lazyClosing        bool
	lazyCtx            context.Context
	lazyCancel         context.CancelFunc
	lazyWG             sync.WaitGroup
	lazyTimeout        time.Duration
	lazyMaxConcurrent  int
	lazyLimiter        *rate.Limiter
	lazyCooldown       *pkgcache.Cache[lazyKey, lazyFailureState]
	lazyRetryInterval  time.Duration
	lazyMaxRetry       int
	lazyUpdateDisabled bool

	lazyMetrics
	inflightGauge prometheus.GaugeFunc
	queryTotal    prometheus.Counter
	hitTotal      prometheus.Counter
	lazyHitTotal  prometheus.Counter
	size          prometheus.GaugeFunc
}

func Init(bp *coremain.BP, args any) (any, error) {
	c, err := NewCache(args.(*Args), Opts{
		Logger:       bp.L(),
		MetricsTag:   bp.Tag(),
		QueryTimeout: bp.M().QueryTimeout(),
	})
	if err != nil {
		return nil, err
	}

	if err := c.RegMetricsTo(prometheus.WrapRegistererWithPrefix(PluginType+"_", bp.M().GetMetricsReg())); err != nil {
		c.abort()
		return nil, fmt.Errorf("failed to register metrics, %w", err)
	}
	bp.RegAPI(c.Api())
	return c, nil
}

// QuickSetup format: [size]
// default is 1024. If size is < 1024, 1024 will be used.
func quickSetupCache(bq sequence.BQ, s string) (any, error) {
	size := 0
	if len(s) > 0 {
		i, err := strconv.Atoi(s)
		if err != nil {
			return nil, fmt.Errorf("invalid size, %w", err)
		}
		size = i
	}
	// Don't register metrics in quick setup.
	return NewCache(&Args{Size: size}, Opts{Logger: bq.L()})
}

type Opts struct {
	Logger       *zap.Logger
	MetricsTag   string
	QueryTimeout time.Duration
}

func NewCache(args *Args, opts Opts) (*Cache, error) {
	args.init()
	if err := args.validate(); err != nil {
		return nil, err
	}
	kind, err := parseEvictionKind(args.Algorithm)
	if err != nil {
		return nil, err
	}

	logger := opts.Logger
	if logger == nil {
		logger = zap.NewNop()
	}

	backend := newStore(args.Size, 0, kind)
	lazyCtx, lazyCancel := context.WithCancel(context.Background())
	lazyTimeout := opts.QueryTimeout
	if lazyTimeout <= 0 {
		lazyTimeout = defaultLazyUpdateTimeout
	}
	lazyUpdateQPS := *args.LazyUpdateQPS
	var lazyLimiter *rate.Limiter
	if lazyUpdateQPS > 0 {
		lazyLimiter = rate.NewLimiter(rate.Limit(lazyUpdateQPS), args.LazyUpdateConcurrent)
	}
	lb := map[string]string{"tag": opts.MetricsTag}
	p := &Cache{
		args:               args,
		logger:             logger,
		backend:            backend,
		closeNotify:        make(chan struct{}),
		lazyCtx:            lazyCtx,
		lazyCancel:         lazyCancel,
		lazyInflight:       make(map[string]struct{}),
		lazyTimeout:        lazyTimeout,
		lazyMaxConcurrent:  args.LazyUpdateConcurrent,
		lazyLimiter:        lazyLimiter,
		lazyCooldown:       pkgcache.New[lazyKey, lazyFailureState](pkgcache.Opts{Size: lazyCooldownSize}),
		lazyRetryInterval:  time.Duration(args.LazyRetryInterval) * time.Second,
		lazyMaxRetry:       args.LazyMaxRetry,
		lazyUpdateDisabled: lazyUpdateQPS <= 0,
		lazyMetrics:        newLazyMetrics(lb),

		queryTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "query_total",
			Help:        "The total number of processed queries",
			ConstLabels: lb,
		}),
		hitTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "hit_total",
			Help:        "The total number of queries that hit the cache",
			ConstLabels: lb,
		}),
		lazyHitTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "lazy_hit_total",
			Help:        "The total number of queries that hit the expired cache",
			ConstLabels: lb,
		}),
		size: prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name:        "size_current",
			Help:        "Current cache size in records",
			ConstLabels: lb,
		}, func() float64 {
			return float64(backend.Len())
		}),
	}

	p.inflightGauge = prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name:        "lazy_update_inflight",
		Help:        "The number of background cache refreshes currently in flight",
		ConstLabels: lb,
	}, p.lazyInflightLen)

	if err := p.loadDump(); err != nil {
		p.logger.Error("failed to load cache dump", zap.Error(err))
	}
	p.startDumpLoop()

	return p, nil
}

func (c *Cache) RegMetricsTo(r prometheus.Registerer) error {
	collectors := append([]prometheus.Collector{
		c.queryTotal, c.hitTotal, c.lazyHitTotal, c.size, c.inflightGauge,
	}, c.lazyMetrics.collectors()...)
	for _, collector := range collectors {
		if err := r.Register(collector); err != nil {
			return err
		}
	}
	return nil
}

func (c *Cache) Exec(ctx context.Context, qCtx *query_context.Context, next sequence.ChainWalker) error {
	c.queryTotal.Inc()
	msgKey, keyBuf, ok := getMsgKey(qCtx)
	if !ok { // skip cache
		return next.ExecNext(ctx, qCtx)
	}
	defer pool.ReleaseBuf(keyBuf)

	lazyTtl := 0
	if c.args.LazyCacheTTL > 0 {
		lazyTtl = expiredMsgTtl
	}
	it, fixedTTL, lazyHit := lookupCachedItem(msgKey, c.backend, lazyTtl, time.Now().UnixNano())
	if lazyHit {
		c.lazyHitTotal.Inc()
		c.doLazyUpdate(msgKey, qCtx, next)
	}
	hit := it != nil
	var respVer uint64
	if hit {
		c.hitTotal.Inc()
		// Keep the response packed so server handlers can write it directly
		// when no later plugin needs a dns.Msg. Passing a nil upstream OPT lets
		// the context resolve it lazily from the item only if a plugin asks.
		qCtx.SetPackedResponse(it, fixedTTL, nil)
		respVer = qCtx.ResponseVersion()
	}

	err := next.ExecNext(ctx, qCtx)

	// On a miss, any response set by the rest of the chain is cached. On a
	// hit, only cache a replacement response; reading or mutating the cached
	// response in place does not change its version and must not rewrite the
	// cache entry (matching the previous pointer-identity behavior).
	// Note: calling SetResponse with the same materialized pointer still bumps
	// ResponseVersion and causes one extra cache store. This is conservative
	// and harmless; plugins should not re-set a response they did not replace.
	if qCtx.HasResponse() && (!hit || qCtx.ResponseVersion() != respVer) {
		if r := qCtx.R(); r != nil {
			if saveRespToCache(msgKey, r, qCtx.UpstreamOpt(), c.backend, c.args.LazyCacheTTL) {
				c.updatedKey.Add(1)
				c.lazyCooldown.Delete(lazyKey(msgKey))
			}
		}
	}
	return err
}

func (c *Cache) Close() error {
	c.closeOnce.Do(func() {
		c.stopLazy()
		c.dumpWG.Wait()
		c.lazyWG.Wait()
		if err := c.dumpCache(); err != nil {
			c.logger.Error("failed to dump cache", zap.Error(err))
		}
	})
	return c.backend.Close()
}

// abort stops background workers without writing a dump. It is used when
// initialization fails after NewCache has already started them.
func (c *Cache) abort() {
	c.closeOnce.Do(func() {
		c.stopLazy()
		c.dumpWG.Wait()
		c.lazyWG.Wait()
	})
	_ = c.backend.Close()
}

func (c *Cache) loadDump() error {
	if len(c.args.DumpFile) == 0 {
		return nil
	}
	f, err := os.Open(c.args.DumpFile)
	if err != nil {
		return err
	}
	defer f.Close()
	en, err := c.readDump(f)
	if err != nil {
		return err
	}
	c.logger.Info("cache dump loaded", zap.Int("entries", en))
	return nil
}

// startDumpLoop starts a dump loop in another goroutine. It does not block.
func (c *Cache) startDumpLoop() {
	if len(c.args.DumpFile) == 0 {
		return
	}
	c.dumpWG.Add(1)
	go func() {
		defer c.dumpWG.Done()
		ticker := time.NewTicker(time.Duration(c.args.DumpInterval) * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				// Check if we have enough changes to dump.
				keyUpdated := c.updatedKey.Swap(0)
				if keyUpdated < minimumChangesToDump { // Nop.
					c.updatedKey.Add(keyUpdated)
					continue
				}

				if err := c.dumpCache(); err != nil {
					c.logger.Error("dump cache", zap.Error(err))
				}
			case <-c.closeNotify:
				return
			}
		}
	}()
}

func (c *Cache) dumpCache() error {
	path := c.args.DumpFile
	if len(path) == 0 {
		return nil
	}
	c.dumpMu.Lock()
	defer c.dumpMu.Unlock()

	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmpName)
	}

	en, err := c.writeDump(f)
	if err != nil {
		cleanup()
		return fmt.Errorf("failed to write dump, %w", err)
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	c.logger.Info("cache dumped", zap.Int("entries", en))
	return nil
}

func (c *Cache) Api() *chi.Mux {
	r := chi.NewRouter()
	r.Post("/flush", func(w http.ResponseWriter, req *http.Request) {
		c.backend.Flush()
	})
	r.Get("/dump", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("content-type", "application/octet-stream")
		_, err := c.writeDump(w)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	})
	r.Post("/load_dump", func(w http.ResponseWriter, req *http.Request) {
		req.Body = http.MaxBytesReader(w, req.Body, maxDumpUploadSize)
		if _, err := c.readDump(req.Body); err != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(err, &maxBytesErr) {
				http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return r
}

func unixSeconds(ns int64) int64 {
	return ns / int64(time.Second)
}

// appendDumpMsg appends the v3 dump representation of it (body wire plus the
// upstream OPT with the extended RCODE applied) to dst.
func appendDumpMsg(dst []byte, it *item) ([]byte, error) {
	wire := it.wire()
	if len(wire) < 12 {
		return nil, errors.New("invalid cached response")
	}
	msgStart := len(dst)
	dst = append(dst, wire...)
	if it.optLen == 0 {
		if it.upperRcode != 0 {
			return nil, errors.New("cached response has extended rcode without OPT")
		}
		return dst, nil
	}

	optStart := len(dst)
	dst = append(dst, it.optBytes()...)
	if optStart+6 > len(dst) {
		return nil, errors.New("invalid cached upstream OPT")
	}
	arcount := binary.BigEndian.Uint16(dst[msgStart+10 : msgStart+12])
	if arcount == ^uint16(0) {
		return nil, errors.New("too many additional records in cached response")
	}
	binary.BigEndian.PutUint16(dst[msgStart+10:msgStart+12], arcount+1)
	// OPT layout: root name (1) + type (2) + class (2) + TTL (4).
	// The upper TTL byte carries the extended RCODE.
	dst[optStart+5] = it.upperRcode
	return dst, nil
}

func (c *Cache) writeDump(w io.Writer) (int, error) {
	gw, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return 0, err
	}
	gw.Name = dumpHeader

	block := new(CacheDumpBlock)
	blockMsgs := make([]byte, 0, dumpBlockSize*512)
	en := 0
	writeBlock := func() error {
		b, err := proto.Marshal(block)
		if err != nil {
			return fmt.Errorf("failed to marshal protobuf, %w", err)
		}
		var header [8]byte
		binary.BigEndian.PutUint64(header[:], uint64(len(b)))
		if _, err := gw.Write(header[:]); err != nil {
			return fmt.Errorf("failed to write header, %w", err)
		}
		if _, err := gw.Write(b); err != nil {
			return fmt.Errorf("failed to write data, %w", err)
		}
		en += len(block.GetEntries())
		block.Reset()
		blockMsgs = blockMsgs[:0]
		return nil
	}

	now := time.Now()
	maxExpiration := now.Add(maxDumpExpiration).UnixNano()
	err = c.backend.snapshot(now.UnixNano(), func(entries []storeEntry) error {
		for _, e := range entries {
			it := e.it
			if e.exp > maxExpiration || it.msgExp > maxExpiration {
				continue
			}
			var appendErr error
			blockMsgs, appendErr = appendDumpMsg(blockMsgs, it)
			if appendErr != nil {
				return appendErr
			}
			msg := blockMsgs[len(blockMsgs)-int(it.wireLen)-int(it.optLen):]
			block.Entries = append(block.Entries, &CachedEntry{
				Key:                 it.key(),
				CacheExpirationTime: unixSeconds(e.exp),
				MsgExpirationTime:   unixSeconds(it.msgExp),
				MsgStoredTime:       unixSeconds(it.storedAt),
				Msg:                 msg,
			})
			if len(block.Entries) >= dumpBlockSize {
				if err := writeBlock(); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil && len(block.GetEntries()) > 0 {
		err = writeBlock()
	}
	if err != nil {
		_ = gw.Close()
		return en, err
	}
	if err := gw.Close(); err != nil {
		return en, err
	}
	return en, nil
}

// readDump reads dumped data from r. It returns the number of entries read
// and any error encountered. Entries are validated and staged before being
// committed to the backend, so a failed load never applies partial data.
func (c *Cache) readDump(r io.Reader) (int, error) {
	en := 0
	gr, err := gzip.NewReader(r)
	if err != nil {
		return en, fmt.Errorf("failed to read gzip header, %w", err)
	}
	defer gr.Close()
	if gr.Name != dumpHeader {
		return en, fmt.Errorf("invalid or old cache dump, header is %s, want %s", gr.Name, dumpHeader)
	}

	type pendingEntry struct {
		it  *item
		exp int64
	}
	var pending []pendingEntry

	// Limit to maxDumpDecompressed+1 bytes so an input exactly at the limit
	// is distinguishable from an oversized input at a block boundary.
	limited := &io.LimitedReader{R: gr, N: maxDumpDecompressed + 1}
	var errReadHeaderEOF = errors.New("")
	readBlock := func() error {
		h := pool.GetBuf(8)
		defer pool.ReleaseBuf(h)
		_, err := io.ReadFull(limited, *h)
		if err != nil {
			if limited.N <= 0 {
				return fmt.Errorf("cache dump exceeds decompressed size limit")
			}
			if errors.Is(err, io.EOF) {
				return errReadHeaderEOF
			}
			return fmt.Errorf("failed to read block header, %w", err)
		}
		u := binary.BigEndian.Uint64(*h)
		if u > dumpMaximumBlockLength {
			return fmt.Errorf("invalid header, block length is big, %d", u)
		}

		b := pool.GetBuf(int(u))
		defer pool.ReleaseBuf(b)
		_, err = io.ReadFull(limited, *b)
		if err != nil {
			if limited.N <= 0 {
				return fmt.Errorf("cache dump exceeds decompressed size limit")
			}
			return fmt.Errorf("failed to read block data, %w", err)
		}

		block := new(CacheDumpBlock)
		if err := proto.Unmarshal(*b, block); err != nil {
			return fmt.Errorf("failed to decode block data, %w", err)
		}

		if en+len(block.GetEntries()) > maxDumpEntries {
			return fmt.Errorf("cache dump exceeds maximum entry count (%d)", maxDumpEntries)
		}
		en += len(block.GetEntries())
		now := time.Now()
		nowSec := now.Unix()
		maxExpSec := nowSec + maxCacheTTLSeconds
		for _, entry := range block.GetEntries() {
			cacheExpUnix := entry.GetCacheExpirationTime()
			msgExpUnix := entry.GetMsgExpirationTime()
			if cacheExpUnix < 0 || msgExpUnix < 0 || cacheExpUnix > maxExpSec || msgExpUnix > maxExpSec {
				return fmt.Errorf("invalid cache expiration time")
			}
			if msgExpUnix > cacheExpUnix {
				// Compatibility with older dumps created when lazy_cache_ttl
				// was misinterpreted as total retention; cap record expiry at
				// the cache slot expiry.
				msgExpUnix = cacheExpUnix
			}
			cacheExpTime := time.Unix(cacheExpUnix, 0)
			if now.After(cacheExpTime) {
				continue
			}
			msgExpTime := time.Unix(msgExpUnix, 0)
			storedUnix := entry.GetMsgStoredTime()
			var storedTime time.Time
			if storedUnix < 0 {
				return fmt.Errorf("invalid cache stored time")
			}
			if storedUnix > 0 {
				if storedUnix > maxExpSec {
					return fmt.Errorf("invalid cache stored time")
				}
				if storedUnix > nowSec {
					storedUnix = nowSec
				}
				storedTime = time.Unix(storedUnix, 0)
			} else {
				// Older dumps did not populate msg_stored_time. Avoid
				// subtracting the epoch and clamping every TTL to 1 second.
				storedTime = now
			}
			resp := new(dns.Msg)
			if err := resp.Unpack(entry.GetMsg()); err != nil {
				return fmt.Errorf("failed to decode dns msg, %w", err)
			}
			if !resp.Response {
				return fmt.Errorf("invalid cached dns msg: QR bit is not set")
			}
			upstreamOpt := popLastOPT(resp)
			i, err := newItemFromMsg(entry.GetKey(), resp, upstreamOpt, storedTime, msgExpTime)
			if err != nil {
				return fmt.Errorf("failed to encode cached dns msg, %w", err)
			}
			pending = append(pending, pendingEntry{it: i, exp: cacheExpTime.UnixNano()})
		}
		return nil
	}

	for {
		err = readBlock()
		if err != nil {
			if err == errReadHeaderEOF {
				err = nil // This is expected if there is no block to read.
			}
			break
		}
	}

	if err != nil {
		return en, err
	}
	commitNow := time.Now().UnixNano()
	for _, p := range pending {
		c.backend.put(p.it, p.exp, commitNow)
	}
	return en, nil
}
