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

package dynamic_domain_set

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

const (
	maxResponseBytes      int64 = 16 << 20
	maxResponseHeaderSize int64 = 1 << 20
	maxRedirects                = 5
	requestUserAgent            = "mosdns-neo"
)

type sourceJob struct {
	index        int
	url          *url.URL
	etag         string
	lastModified string
	hasText      bool
}

type fetchOutcome struct {
	notModified  bool
	text         string
	etag         string
	lastModified string
}

func parseSourceURL(raw string) (*url.URL, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("URL is empty")
	}
	if strings.IndexFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) != -1 {
		return nil, errors.New("invalid URL")
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil {
		return nil, errors.New("invalid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	if u.Host == "" || u.Hostname() == "" {
		return nil, errors.New("URL host is empty")
	}
	return u, nil
}

func sourceLabel(index int, u *url.URL) string {
	host := ""
	if u != nil {
		host = u.Hostname()
	}
	if host == "" {
		return fmt.Sprintf("source#%d", index)
	}
	return fmt.Sprintf("source#%d(%s)", index, host)
}

func newHTTPClient() *http.Client {
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = base.Clone()
	} else {
		tr = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	tr.MaxResponseHeaderBytes = maxResponseHeaderSize
	return &http.Client{
		Transport:     tr,
		CheckRedirect: checkRedirect,
	}
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	if req.URL == nil {
		return errors.New("redirect without URL")
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return errors.New("redirect to unsupported scheme")
	}
	if len(via) > 0 && via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme == "http" {
		return errors.New("redirect from https to http is not allowed")
	}
	return nil
}

// scrubHTTPError removes the *url.Error wrapper so error messages and logs
// never include the raw request URL (which may contain credentials or tokens).
func scrubHTTPError(err error) error {
	for {
		var uerr *url.Error
		if !errors.As(err, &uerr) {
			return err
		}
		if uerr.Err == nil {
			return errors.New("http request failed")
		}
		err = uerr.Err
	}
}

func fetchSource(ctx context.Context, client *http.Client, job sourceJob, timeout time.Duration, maxBytes int64) (*fetchOutcome, error) {
	if timeout <= 0 {
		timeout = time.Duration(defaultTimeoutSeconds) * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, job.url.String(), nil)
	if err != nil {
		return nil, errors.New("failed to create HTTP request")
	}
	req.Header.Set("User-Agent", requestUserAgent)
	if job.hasText {
		if job.etag != "" {
			req.Header.Set("If-None-Match", job.etag)
		}
		if job.lastModified != "" {
			req.Header.Set("If-Modified-Since", job.lastModified)
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, scrubHTTPError(err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNotModified:
		if !job.hasText {
			return nil, errors.New("server returned 304 without cached content")
		}
		out := &fetchOutcome{notModified: true, etag: job.etag, lastModified: job.lastModified}
		if etag := resp.Header.Get("ETag"); etag != "" {
			out.etag = etag
		}
		if lm := resp.Header.Get("Last-Modified"); lm != "" {
			out.lastModified = lm
		}
		return out, nil
	case http.StatusOK:
	default:
		return nil, fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}

	if resp.ContentLength > maxBytes {
		return nil, fmt.Errorf("response body exceeds %d bytes", maxBytes)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, scrubHTTPError(err)
	}
	if int64(len(body)) > maxBytes {
		return nil, fmt.Errorf("response body exceeds %d bytes", maxBytes)
	}
	return &fetchOutcome{
		text:         string(body),
		etag:         resp.Header.Get("ETag"),
		lastModified: resp.Header.Get("Last-Modified"),
	}, nil
}

// looksLikeHTML rejects common HTML error pages returned with HTTP 200.
func looksLikeHTML(text string) bool {
	s := strings.TrimPrefix(text, "\xef\xbb\xbf")
	s = strings.TrimLeft(s, " \t\r\n")
	return strings.HasPrefix(s, "<")
}
