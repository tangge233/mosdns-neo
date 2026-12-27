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

package http_server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/tangge233/mosdns-neo/coremain"
	"github.com/tangge233/mosdns-neo/pkg/server"
	"github.com/tangge233/mosdns-neo/pkg/utils"
	"github.com/tangge233/mosdns-neo/plugin/server/server_utils"
	"go.uber.org/zap"
)

const PluginType = "http_server"

func init() {
	coremain.RegNewPluginFunc(PluginType, Init, func() any { return new(Args) })
}

type Args struct {
	Entries []struct {
		Exec string `yaml:"exec"`
		Path string `yaml:"path"`
	} `yaml:"entries"`
	Listen      string `yaml:"listen"`
	SrcIPHeader string `yaml:"src_ip_header"`
	Cert        string `yaml:"cert"`
	Key         string `yaml:"key"`
	IdleTimeout int    `yaml:"idle_timeout"`
}

func (a *Args) init() {
	utils.SetDefaultNum(&a.IdleTimeout, 30)
}

type HttpServer struct {
	args *Args

	server *http.Server
}

func (s *HttpServer) Close() error {
	return s.server.Close()
}

func Init(bp *coremain.BP, args any) (any, error) {
	return StartServer(bp, args.(*Args))
}

const maxConcurrentHTTPQueries = 4096

func StartServer(bp *coremain.BP, args *Args) (*HttpServer, error) {
	args.init()
	if len(args.Listen) == 0 {
		return nil, fmt.Errorf("http_server listen address is required")
	}
	mux := http.NewServeMux()
	seenPaths := make(map[string]struct{}, len(args.Entries))
	for i, entry := range args.Entries {
		if len(entry.Path) == 0 || entry.Path[0] != '/' {
			return nil, fmt.Errorf("entries[%d].path must start with '/'", i)
		}
		if _, dup := seenPaths[entry.Path]; dup {
			return nil, fmt.Errorf("duplicated http entries path %s", entry.Path)
		}
		seenPaths[entry.Path] = struct{}{}
		dh, err := server_utils.NewHandler(bp, entry.Exec)
		if err != nil {
			return nil, fmt.Errorf("failed to init dns handler, %w", err)
		}
		hhOpts := server.HttpHandlerOpts{
			GetSrcIPFromHeader: args.SrcIPHeader,
			Logger:             bp.L(),
		}
		hh := server.NewHttpHandler(dh, hhOpts)
		mux.Handle(entry.Path, hh)
	}

	tlsConfig, err := newServerTLSConfig(args.Cert, args.Key)
	if err != nil {
		return nil, err
	}

	socketOpt := server_utils.ListenerSocketOpts{
		SO_REUSEPORT: true,
		SO_RCVBUF:    64 * 1024,
	}
	lc := net.ListenConfig{Control: server_utils.ListenerControl(socketOpt)}

	listenerNetwork := "tcp"
	if strings.HasPrefix(args.Listen, "@") {
		listenerNetwork = "unix"
	}
	l, err := lc.Listen(context.Background(), listenerNetwork, args.Listen)
	if err != nil {
		return nil, fmt.Errorf("failed to listen socket, %w", err)
	}
	bp.L().Info("http server started", zap.Stringer("addr", l.Addr()))

	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	querySem := make(chan struct{}, maxConcurrentHTTPQueries)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case querySem <- struct{}{}:
			defer func() { <-querySem }()
			mux.ServeHTTP(w, r)
		default:
			http.Error(w, "server busy", http.StatusServiceUnavailable)
		}
	})
	hs := &http.Server{
		Handler:           handler,
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: time.Second * 5,
		ReadTimeout:       time.Second * 10,
		WriteTimeout:      time.Second * 15,
		IdleTimeout:       time.Duration(args.IdleTimeout) * time.Second,
		MaxHeaderBytes:    16 * 1024,
		Protocols:         protocols,
		HTTP2: &http.HTTP2Config{
			MaxReadFrameSize:              16 * 1024,
			MaxReceiveBufferPerConnection: 64 * 1024,
			MaxReceiveBufferPerStream:     65535,
		},
	}

	go func() {
		var err error
		if tlsConfig != nil {
			err = hs.ServeTLS(l, "", "")
		} else {
			err = hs.Serve(l)
		}
		bp.M().GetSafeClose().SendCloseSignal(err)
	}()
	return &HttpServer{
		args:   args,
		server: hs,
	}, nil
}

func newServerTLSConfig(certFile, keyFile string) (*tls.Config, error) {
	if certFile == "" && keyFile == "" {
		return nil, nil
	}
	if certFile == "" || keyFile == "" {
		return nil, errors.New("http_server requires both cert and key")
	}
	tlsConfig := new(tls.Config)
	if err := server.LoadCert(tlsConfig, certFile, keyFile); err != nil {
		return nil, fmt.Errorf("failed to read tls cert, %w", err)
	}
	return tlsConfig, nil
}
