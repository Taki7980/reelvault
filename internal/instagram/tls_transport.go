package instagram

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
)

// tlsRoundTripper adapts bogdanfinn/tls-client (uTLS + fhttp Chrome HTTP/2 fingerprint)
// to Go's standard http.RoundTripper so ReelVault stays drop-in compatible with net/http.
type tlsRoundTripper struct {
	client tls_client.HttpClient
}

// NewChromeHTTPClient builds an *http.Client backed by a Chrome TLS/HTTP2 fingerprint profile.
// Pass proxyURL (http/https/socks5) to route traffic through a configured proxy.
func NewChromeHTTPClient(proxyURL string, checkRedirect func(req *http.Request, via []*http.Request) error) (*http.Client, error) {
	opts := []tls_client.HttpClientOption{
		tls_client.WithClientProfile(profiles.DefaultClientProfile),
		tls_client.WithNotFollowRedirects(), // let stdlib http.Client run CheckRedirect consistently
		tls_client.WithTimeoutSeconds(0),    // rely on per-request context + transport timeouts
	}
	if p := strings.TrimSpace(proxyURL); p != "" {
		opts = append(opts, tls_client.WithProxyUrl(p))
	}
	tc, err := tls_client.NewHttpClient(tls_client.NewNoopLogger(), opts...)
	if err != nil {
		return nil, fmt.Errorf("init tls-client: %w", err)
	}
	return &http.Client{
		Transport:     &tlsRoundTripper{client: tc},
		CheckRedirect: checkRedirect,
	}, nil
}

func (rt *tlsRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	freq, err := fhttp.NewRequestWithContext(req.Context(), req.Method, req.URL.String(), req.Body)
	if err != nil {
		return nil, err
	}
	freq.ContentLength = req.ContentLength
	freq.Host = req.Host
	for k, vals := range req.Header {
		for _, v := range vals {
			freq.Header.Add(k, v)
		}
	}
	// Preserve browser-like header ordering hints on Chrome profiles.
	if order := buildHeaderOrder(req.Header); len(order) > 0 {
		freq.Header[fhttp.HeaderOrderKey] = order
	}

	fresp, err := rt.client.Do(freq)
	if err != nil {
		return nil, err
	}
	hdr := make(http.Header, len(fresp.Header))
	for k, vals := range fresp.Header {
		for _, v := range vals {
			hdr.Add(k, v)
		}
	}
	return &http.Response{
		Status:           fresp.Status,
		StatusCode:       fresp.StatusCode,
		Proto:            fresp.Proto,
		ProtoMajor:       fresp.ProtoMajor,
		ProtoMinor:       fresp.ProtoMinor,
		Header:           hdr,
		Body:             fresp.Body,
		ContentLength:    fresp.ContentLength,
		TransferEncoding: fresp.TransferEncoding,
		Close:            fresp.Close,
		Uncompressed:     fresp.Uncompressed,
		Request:          req,
	}, nil
}

func buildHeaderOrder(h http.Header) []string {
	preferred := []string{
		"user-agent",
		"accept",
		"accept-language",
		"content-type",
		"x-ig-app-id",
		"x-asbd-id",
		"x-fb-friendly-name",
		"x-fb-lsd",
		"x-csrftoken",
		"x-requested-with",
		"origin",
		"referer",
		"sec-fetch-site",
		"sec-fetch-mode",
		"sec-fetch-dest",
		"cookie",
		"range",
	}
	out := make([]string, 0, len(h))
	seen := make(map[string]bool, len(h))
	for _, k := range preferred {
		if h.Get(k) != "" {
			out = append(out, k)
			seen[k] = true
		}
	}
	for k := range h {
		lk := strings.ToLower(k)
		if !seen[lk] {
			out = append(out, lk)
		}
	}
	return out
}

// standardProxyTransport returns a tuned stdlib HTTP/2 transport honoring explicit or env proxy URLs.
func standardProxyTransport(proxyURL string) *http.Transport {
	tr := &http.Transport{
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		Proxy:                 http.ProxyFromEnvironment,
	}
	if p := strings.TrimSpace(proxyURL); p != "" {
		if u, err := url.Parse(p); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	return tr
}
