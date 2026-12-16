package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"syscall"
	"time"
)

// newHTTPClient returns the shared upstream client: keep-alive pool tuned for
// many concurrent model calls, HTTP/2 where available.
func newHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          512,
		MaxIdleConnsPerHost:   128,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{Transport: transport}
}

func (h *Handler) buildHTTPRequest(ctx context.Context, req *upstreamRequest) (*http.Request, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, req.URL, bytes.NewReader(req.Body))
	if err != nil {
		return nil, err
	}
	for _, pair := range req.Headers {
		if pair[0] == "content-type" {
			httpReq.Header.Set(pair[0], pair[1])
			continue
		}
		httpReq.Header.Add(pair[0], pair[1])
	}
	return httpReq, nil
}

// doJSON performs one non-streaming upstream call.
func (h *Handler) doJSON(ctx context.Context, req *upstreamRequest, timeout time.Duration) (int, []byte, *upstreamError) {
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	httpReq, err := h.buildHTTPRequest(ctx, req)
	if err != nil {
		return 0, nil, badResponseError("Invalid upstream request: " + err.Error())
	}
	resp, err := h.client.Do(httpReq)
	if err != nil {
		return 0, nil, transportError(ctx, err, "Upstream timeout", "Upstream connection failed: "+err.Error())
	}
	defer func() { _ = resp.Body.Close() }()
	limit := h.cfg.Int("upstream_max_body_bytes")
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return resp.StatusCode, nil, transportError(ctx, err, "Upstream timeout", "Upstream response failed: "+err.Error())
	}
	if int64(len(body)) > limit {
		e := badResponseError("Upstream response too large (limit " + itoa(int(limit)) + " bytes)")
		e.UpstreamStatus = resp.StatusCode
		return resp.StatusCode, nil, e
	}
	return resp.StatusCode, body, nil
}

// openStream opens a streaming upstream call. The returned cancel must be called
// when the stream is finished; the timer covers the wait for response headers
// only, so a slow but progressing body is not cut off.
func (h *Handler) openStream(ctx context.Context, req *upstreamRequest) (*http.Response, context.CancelFunc, *upstreamError) {
	timeout := time.Duration(h.cfg.Int("upstream_timeout_ms")) * time.Millisecond
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	streamCtx, cancel := context.WithCancel(ctx)
	httpReq, err := h.buildHTTPRequest(streamCtx, req)
	if err != nil {
		cancel()
		return nil, nil, badResponseError("Invalid upstream request: " + err.Error())
	}
	timer := time.AfterFunc(timeout, cancel)
	resp, err := h.client.Do(httpReq)
	timer.Stop()
	if err != nil {
		cancel()
		return nil, nil, transportError(streamCtx, err, "Upstream timeout", "Upstream connection failed: "+err.Error())
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		limit := h.cfg.Int("upstream_max_body_bytes")
		body, _ := io.ReadAll(io.LimitReader(resp.Body, limit))
		_ = resp.Body.Close()
		cancel()
		return nil, nil, classifyHTTP(resp.StatusCode, body)
	}
	return resp, cancel, nil
}

// transportError distinguishes a cancelled client from an upstream timeout.
func transportError(ctx context.Context, err error, timeoutMsg, netMsg string) *upstreamError {
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && !errors.Is(ctx.Err(), context.Canceled) {
			return timeoutError(timeoutMsg)
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			// The caller cancelled: report it as a network failure so the caller
			// can stop retrying; the client_closed path logs 499 separately.
			return &upstreamError{Kind: "client_closed", Status: 499, Message: netMsg}
		}
		return timeoutError(timeoutMsg)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return timeoutError(timeoutMsg)
	}
	return &upstreamError{
		Kind: "network", Status: http.StatusBadGateway, Message: netMsg, Retryable: true,
		ExplainKey: networkCause(err),
	}
}

// networkCause maps a transport failure to the explain note key of
// lg_llm_explain:net_cause/2; "" means no note.
func networkCause(err error) string {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		switch {
		case dnsErr.IsNotFound:
			return "nxdomain"
		case dnsErr.IsTimeout:
			return "connect_timeout"
		}
	}
	var certErr x509.UnknownAuthorityError
	if errors.As(err, &certErr) {
		return "bad_cert"
	}
	var hostErr x509.HostnameError
	if errors.As(err, &hostErr) {
		return "bad_cert"
	}
	var invalidErr x509.CertificateInvalidError
	if errors.As(err, &invalidErr) {
		return "bad_cert"
	}
	var tlsErr tls.RecordHeaderError
	if errors.As(err, &tlsErr) {
		return "not_tls"
	}
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "econnrefused"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "unreachable"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, net.ErrClosed):
		return "closed"
	}
	return ""
}
