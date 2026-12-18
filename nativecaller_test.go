// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNCRequestWithContext(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		url     string
		mustErr bool
	}{
		{"normal", "repos/carabiner-dev/github/releases", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			nc, err := NewNativeHTTPCaller(&Options{
				Host:        "api.github.com",
				Token:       "",
				EnsureToken: false,
			})
			require.NoError(t, err)

			res, err := nc.RequestWithContext(t.Context(), http.MethodGet, tc.url, nil)
			require.NoError(t, err)
			defer res.Body.Close() //nolint:errcheck
			require.NotNil(t, res)
			require.Equal(t, 200, res.StatusCode)
		})
	}
}

// testCaller points a caller at a TLS test server, trusting its certificate,
// with the given per-attempt timeout and retries.
func testCaller(t *testing.T, srv *httptest.Server, timeout time.Duration, retries uint) *NativeHTTPCaller {
	t.Helper()
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	client := srv.Client()
	client.Timeout = timeout
	return &NativeHTTPCaller{
		client:    client,
		plain:     client,
		Hostname:  u.Hostname(),
		retries:   retries,
		retryWait: time.Millisecond,
	}
}

// Pointing the caller at a host:port means its Hostname carries the port.
func testCallerWithPort(t *testing.T, srv *httptest.Server, timeout time.Duration, retries uint) *NativeHTTPCaller {
	t.Helper()
	nc := testCaller(t, srv, timeout, retries)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	nc.Hostname = u.Host
	return nc
}

func TestNCRetries(t *testing.T) {
	t.Parallel()
	t.Run("server errors are retried until success", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) < 3 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		nc := testCallerWithPort(t, srv, time.Second, 3)
		res, err := nc.RequestWithContext(t.Context(), http.MethodGet, "x", nil)
		require.NoError(t, err)
		defer res.Body.Close() //nolint:errcheck
		require.Equal(t, http.StatusOK, res.StatusCode)
		require.Equal(t, int32(3), calls.Load())
	})
	t.Run("a stalled attempt times out and is retried", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) < 2 {
				time.Sleep(300 * time.Millisecond)
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		nc := testCallerWithPort(t, srv, 50*time.Millisecond, 3)
		res, err := nc.RequestWithContext(t.Context(), http.MethodGet, "x", nil)
		require.NoError(t, err)
		defer res.Body.Close() //nolint:errcheck
		require.Equal(t, http.StatusOK, res.StatusCode)
		require.Equal(t, int32(2), calls.Load())
	})
	t.Run("retries run out", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()
		nc := testCallerWithPort(t, srv, time.Second, 2)
		res, err := nc.RequestWithContext(t.Context(), http.MethodGet, "x", nil)
		require.Error(t, err)
		if res != nil {
			res.Body.Close() //nolint:errcheck,gosec
		}
		require.Equal(t, int32(3), calls.Load(), "one attempt plus two retries")
	})
	t.Run("client errors are not retried", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		nc := testCallerWithPort(t, srv, time.Second, 3)
		res, err := nc.RequestWithContext(t.Context(), http.MethodGet, "x", nil)
		require.Error(t, err)
		if res != nil {
			res.Body.Close() //nolint:errcheck,gosec
		}
		require.Equal(t, int32(1), calls.Load())
	})
	t.Run("a request with a body is not retried", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer srv.Close()
		nc := testCallerWithPort(t, srv, time.Second, 3)
		res, err := nc.RequestWithContext(t.Context(), http.MethodPost, "x", strings.NewReader("{}"))
		require.Error(t, err)
		if res != nil {
			res.Body.Close() //nolint:errcheck,gosec
		}
		require.Equal(t, int32(1), calls.Load())
	})
	t.Run("a cancelled context stops the retries", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer srv.Close()
		nc := testCallerWithPort(t, srv, time.Second, 5)
		nc.retryWait = time.Hour
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		res, err := nc.RequestWithContext(ctx, http.MethodGet, "x", nil)
		if res != nil {
			res.Body.Close() //nolint:errcheck,gosec
		}
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

func TestNCDefaults(t *testing.T) {
	t.Parallel()
	nc, err := NewNativeHTTPCaller(&Options{})
	require.NoError(t, err)
	require.Equal(t, DefaultTimeout, nc.client.Timeout)
	require.Equal(t, DefaultTimeout, nc.plain.Timeout)
	require.Equal(t, DefaultRetryWait, nc.retryWait)
	nc, err = NewNativeHTTPCaller(&Options{Token: "t", Timeout: time.Second, Retries: 7, RetryWait: time.Millisecond})
	require.NoError(t, err)
	require.Equal(t, time.Second, nc.client.Timeout, "the authenticated client is bounded too")
	require.Equal(t, uint(7), nc.retries)
	require.Equal(t, time.Millisecond, nc.retryWait)
}

// bearer puts a token on every request, as the authenticated client does.
type bearer struct{ base http.RoundTripper }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer the-token")
	return b.base.RoundTrip(r)
}

// Headers of the caller's own replace the defaults and go with the
// request where a redirect takes it, as a release asset's download does:
// the API answers its URL with a redirect to another host, which is
// followed there without the token. Without headers, the defaults are
// sent.
func TestNCRequestWithHeaders(t *testing.T) {
	t.Parallel()
	var seen []string
	record := func(r *http.Request) {
		seen = append(seen, r.URL.Path+" accept="+strings.Join(r.Header.Values("Accept"), ",")+" auth="+r.Header.Get("Authorization"))
	}
	blobs := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Write([]byte("bytes")) //nolint:errcheck,gosec
	}))
	defer blobs.Close()
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		if r.URL.Path == "/assets/1" {
			w.Header().Set("Location", blobs.URL+"/blob")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.Write([]byte("{}")) //nolint:errcheck,gosec
	}))
	defer api.Close()

	// Both servers are trusted by one pool; the clients are the caller's
	// own two, built as NewNativeHTTPCaller builds them.
	pool := x509.NewCertPool()
	pool.AddCert(api.Certificate())
	pool.AddCert(blobs.Certificate())
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	u, err := url.Parse(api.URL)
	require.NoError(t, err)
	nc := &NativeHTTPCaller{
		client:   &http.Client{Transport: bearer{transport}, CheckRedirect: leaveRedirects},
		plain:    &http.Client{Transport: transport, CheckRedirect: leaveRedirects},
		Hostname: u.Host,
	}

	res, err := nc.RequestWithHeaders(t.Context(), http.MethodGet, "assets/1",
		http.Header{"accept": []string{"application/octet-stream"}}, nil)
	require.NoError(t, err)
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	require.Equal(t, "bytes", string(body))

	res, err = nc.RequestWithContext(t.Context(), http.MethodGet, "other", nil)
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())

	require.Equal(t, []string{
		"/assets/1 accept=application/octet-stream auth=Bearer the-token",
		"/blob accept=application/octet-stream auth=",
		"/other accept=application/vnd.github+json auth=Bearer the-token",
	}, seen)
}

// The clients a caller is made with leave redirects to it.
func TestNCLeavesRedirects(t *testing.T) {
	t.Parallel()
	for _, token := range []string{"", "t"} {
		nc, err := NewNativeHTTPCaller(&Options{Host: "api.github.com", Token: token})
		require.NoError(t, err)
		require.NotNil(t, nc.client.CheckRedirect)
		require.NotNil(t, nc.plain.CheckRedirect)
	}
}

// A client whose caller cannot send headers says so.
func TestCallWithHeaders(t *testing.T) {
	t.Parallel()
	c, err := NewClient(WithCaller(&FileCaller{}))
	require.NoError(t, err)
	_, err = c.CallWithHeaders(t.Context(), http.MethodGet, "x", http.Header{}, nil) //nolint:bodyclose // no response
	require.ErrorIs(t, err, ErrHeadersUnsupported)
}
