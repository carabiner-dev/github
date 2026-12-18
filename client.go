// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
)

const DefaultAPIHostname = "api.github.com"

// Replaceable caller interface
type Caller interface {
	RequestWithContext(context.Context, string, string, io.Reader) (*http.Response, error)
}

// HeaderCaller is a Caller that sends a request with headers of the
// caller's own, replacing the ones it sends by default.
type HeaderCaller interface {
	RequestWithHeaders(context.Context, string, string, http.Header, io.Reader) (*http.Response, error)
}

// ErrHeadersUnsupported is what CallWithHeaders answers when the client's
// caller cannot send headers.
var ErrHeadersUnsupported = errors.New("the client's caller cannot send request headers")

// NewClient creates a new client. It can take any number of optional functions
func NewClient(optFns ...fnOpt) (*Client, error) {
	opts := defaultOptions
	for _, fn := range optFns {
		fn(&opts)
	}
	return NewClientWithOptions(opts)
}

// NewClientWithOptions creates a new client, taking a full options set.
func NewClientWithOptions(opts Options) (*Client, error) { //nolint:gocritic // the client keeps its own copy of the options; by value is the API
	// Ensure the client has a token to connect
	if err := opts.Validate(); err != nil {
		return nil, err
	}

	// If we didn't get a caller in the options, default
	// to the stock github rest client.
	var rclient Caller
	var err error
	if opts.Caller == nil {
		rclient, err = NewNativeHTTPCaller(&opts)
		if err != nil {
			return nil, err
		}
		opts.Caller = rclient
	}

	return &Client{
		Options: opts,
		caller:  opts.Caller,
	}, nil
}

type Client struct {
	Options Options
	caller  Caller
}

// TokenScopes returns the scopes of the token as reflected by the GitHub API.
func (c *Client) TokenScopes() ([]string, error) {
	resp, err := c.caller.RequestWithContext(context.Background(), http.MethodGet, "/", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck

	scopesString := resp.Header.Get("X-Oauth-Scopes")
	if scopesString == "" {
		return []string{}, nil
	}
	return strings.Split(scopesString, ", "), nil
}

func (c *Client) Call(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	return c.caller.RequestWithContext(ctx, method, path, body)
}

// CallWithHeaders is Call with headers of the caller's own, which replace
// the ones the client sends by default. It is how a release asset is
// downloaded: its API URL answers the asset's bytes to
// "Accept: application/octet-stream" and its description otherwise, and
// is the only URL of an asset in a private repository a token opens.
func (c *Client) CallWithHeaders(ctx context.Context, method, path string, headers http.Header, body io.Reader) (*http.Response, error) {
	hc, ok := c.caller.(HeaderCaller)
	if !ok {
		return nil, ErrHeadersUnsupported
	}
	return hc.RequestWithHeaders(ctx, method, path, headers, body)
}
