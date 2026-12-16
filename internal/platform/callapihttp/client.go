package callapihttp

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/callapi"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type Request struct {
	Origin           string
	HTTP             *http.Request
	BeforeSend       func(context.Context) error
	ReadResponseJSON bool
}

// Client shares immutable configuration, not connections or request credentials.
type Client struct {
	transport *http.Transport
	resolve   func(context.Context, string, string) ([]netip.Addr, error)
	dial      func(context.Context, string, string) (net.Conn, error)
	roots     *x509.CertPool // Nil in production: system trust. Only private tests supply roots.
}

func New() *Client {
	c := &Client{resolve: net.DefaultResolver.LookupNetIP, dial: (&net.Dialer{}).DialContext}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	c.transport = &http.Transport{
		DialTLSContext: c.dialTLS, Protocols: protocols,
		DisableKeepAlives: true, DisableCompression: true,
		MaxResponseHeaderBytes: constants.CallAPIMaxHeaderBytes,
	}
	return c
}

func (c *Client) Close() {
	if c != nil && c.transport != nil {
		c.transport.CloseIdleConnections()
	}
}

type attemptKey struct{}
type attempt struct {
	ctx         context.Context
	plan        dialPlan
	guard       func(context.Context) error
	mu          sync.Mutex
	closing     bool
	dialStarted bool
	handed      bool
	conn        net.Conn
	failure     error
	dialDone    chan struct{}
	written     chan bool
}

// Do owns and closes the supplied request body, including on preflight rejection.
// Prepared bodies must support Close concurrently with Read and unblock that Read.
func (c *Client) Do(ctx context.Context, request Request) (result Result, err error) {
	result.RemoteOutcome = constants.CallAPIRemoteNotSent
	ownerContext := ctx
	var body *ownedBody
	if request.HTTP != nil && request.HTTP.Body != nil && request.HTTP.Body != http.NoBody {
		body = &ownedBody{source: request.HTTP.Body}
	}
	var state *attempt
	defer func() {
		var contextErr error
		if ownerContext != nil {
			contextErr = ownerContext.Err()
		}
		var conn net.Conn
		var started bool
		if state != nil {
			state.mu.Lock()
			state.closing = true
			conn, started = state.conn, state.dialStarted
			state.mu.Unlock()
		}
		if conn != nil {
			_ = conn.Close()
		}
		if body != nil && body.Close() != nil && err == nil {
			err = failure("close_http_body", "body_close_failed", constants.HTTPTransportFailed, nil)
		}
		if started {
			<-state.dialDone
		}
		if state != nil {
			state.mu.Lock()
			handed := state.handed
			state.mu.Unlock()
			if handed && result.RemoteOutcome == constants.CallAPIRemoteNotSent {
				result.RemoteOutcome = constants.CallAPIRemoteUnknown
				if err != nil {
					err = failure("send_http_request", "response_unknown", constants.HTTPOutcomeUnknown, contextErr)
				}
			}
			select {
			case result.RequestComplete = <-state.written:
			default:
			}
		}
		if err != nil {
			result.ResponseText, result.ResponseTruncated = "", false
			clear(result.ResponseJSON)
			result.ResponseJSON = nil
		}
	}()
	if ctx == nil || c == nil || c.transport == nil || c.resolve == nil || c.dial == nil {
		return result, configuration("dependency_invalid")
	}
	if ctx.Err() != nil {
		return result, contextFailure(ctx.Err())
	}
	if _, ok := ctx.Deadline(); !ok {
		return result, configuration("deadline_missing")
	}
	// An inherited Got1xxResponse callback would reset Go's cumulative header limit.
	if httptrace.ContextClientTrace(ctx) != nil {
		return result, configuration("external_trace_unsupported")
	}
	prepared, err := prepare(ctx, request)
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	port := prepared.URL.Port()
	if port == "" {
		port = "443"
	}
	plan, err := c.resolvePlan(ctx, prepared.URL.Hostname(), port)
	if err != nil {
		return result, currentContextError(ctx, err)
	}
	state = &attempt{ctx: ctx, plan: plan, guard: request.BeforeSend, dialDone: make(chan struct{}), written: make(chan bool, 1)}
	ctx = context.WithValue(ctx, attemptKey{}, state)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		select {
		case state.written <- info.Err == nil:
		default:
		}
	}})
	prepared = prepared.WithContext(ctx)
	if body != nil {
		body.reader = io.LimitReader(body.source, prepared.ContentLength+1)
		prepared.Body = body
		// net/http can wait for its writer before returning from a cancelled Do.
		// Close the producer during cancellation, not only in the return cleanup.
		closed := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			defer close(closed)
			_ = body.Close()
		})
		defer func() {
			if !stop() {
				<-closed
			}
		}()
	}
	client := &http.Client{Transport: c.transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	response, sendErr := client.Do(prepared)
	if response != nil && response.Body != nil {
		defer response.Body.Close()
	}
	if sendErr != nil {
		state.mu.Lock()
		safeErr := state.failure
		state.mu.Unlock()
		if safeErr != nil {
			return result, currentContextError(ctx, safeErr)
		}
		return result, failure("send_http_request", "request_failed", constants.HTTPTransportFailed, ctx.Err())
	}
	result.RemoteOutcome = constants.CallAPIRemoteResponseReceived
	if response.StatusCode >= http.StatusOK && response.StatusCode <= 599 {
		result.StatusCode = response.StatusCode
	}
	if result.StatusCode == 0 || !identityEncoding(response.Header.Values("Content-Encoding")) {
		return result, failure("read_http_response", "protocol_unsupported", constants.HTTPResponseUnsupported, ctx.Err())
	}
	select {
	case result.RequestComplete = <-state.written:
		if !result.RequestComplete {
			return result, failure("write_http_request", "incomplete_upload", constants.HTTPTransportFailed, ctx.Err())
		}
	case <-ctx.Done():
		return result, contextFailure(ctx.Err())
	}
	if request.ReadResponseJSON {
		result.ResponseJSON, err = readResponseJSON(ctx, response.Body)
		if err != nil {
			code := constants.HTTPTransportFailed
			if errors.Is(err, xerror.ErrCallAPIResponseInvalid) {
				code = constants.HTTPResponseExtractionFailed
			}
			return result, failure("read_http_response", "json_response_read_failed", code, ctx.Err())
		}
		result.ResponseText, result.ResponseTruncated, err = readPrefix(bytes.NewReader(result.ResponseJSON))
	} else if prepared.Method != http.MethodHead {
		result.ResponseText, result.ResponseTruncated, err = readPrefix(response.Body)
	}
	if err != nil {
		return result, failure("read_http_response", "body_read_failed", constants.HTTPTransportFailed, ctx.Err())
	}
	if ctx.Err() != nil {
		return result, contextFailure(ctx.Err())
	}
	return result, nil
}

func (c *Client) dialTLS(ctx context.Context, network, authority string) (_ net.Conn, err error) {
	state, ok := ctx.Value(attemptKey{}).(*attempt)
	if !ok || network != "tcp" || authority != state.plan.authority {
		return nil, configuration("dial_plan_invalid")
	}
	state.mu.Lock()
	if state.closing || state.dialStarted {
		state.mu.Unlock()
		return nil, configuration("dial_not_eligible")
	}
	state.dialStarted = true
	state.mu.Unlock()
	defer func() {
		state.mu.Lock()
		state.failure = err // Always sanitized or an existing trusted control error.
		state.mu.Unlock()
		close(state.dialDone)
	}()
	// net/http detaches its dial context from request cancellation. Retain the
	// actual attempt context explicitly so DNS/TCP/TLS/guard share its deadline.
	ctx = state.ctx
	conn, err := c.connect(ctx, state.plan)
	if err != nil {
		return nil, currentContextError(ctx, err)
	}
	state.mu.Lock()
	if state.closing || ctx.Err() != nil {
		state.mu.Unlock()
		_ = conn.Close()
		return nil, contextFailure(ctx.Err())
	}
	state.conn = conn
	state.mu.Unlock()
	verified := tls.Client(conn, &tls.Config{
		MinVersion: tls.VersionTLS12, ServerName: state.plan.host, RootCAs: c.roots,
		NextProtos: []string{"http/1.1"},
	})
	if err := verified.HandshakeContext(ctx); err != nil {
		var identity *tls.CertificateVerificationError
		code := constants.HTTPTransportFailed
		if errors.As(err, &identity) {
			code = constants.HTTPDestinationBlocked
		}
		return nil, failure("verify_http_tls", "handshake_failed", code, ctx.Err())
	}
	if verified.ConnectionState().NegotiatedProtocol != "" && verified.ConnectionState().NegotiatedProtocol != "http/1.1" {
		return nil, failure("verify_http_tls", "protocol_unsupported", constants.HTTPResponseUnsupported, nil)
	}
	if err := ctx.Err(); err != nil {
		return nil, contextFailure(err)
	}
	if state.guard != nil {
		if err := state.guard(ctx); err != nil {
			return nil, xerror.WithOperation("authorize_http_send", err)
		}
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.closing || ctx.Err() != nil {
		return nil, contextFailure(ctx.Err())
	}
	state.handed = true
	return verified, nil
}

func prepare(ctx context.Context, request Request) (*http.Request, error) {
	bad := func() (*http.Request, error) {
		return nil, failure("prepare_http_request", "prepared_request_invalid", constants.CommandInputUnsupported, nil)
	}
	r := request.HTTP
	if r == nil || r.URL == nil || !callapi.ValidOrigin(request.Origin) {
		return bad()
	}
	u := r.URL
	if u.Scheme != "https" || "https://"+u.Host != request.Origin || u.User != nil || u.Opaque != "" ||
		u.Fragment != "" || u.RawFragment != "" || r.RequestURI != "" || r.Cancel != nil || r.Response != nil ||
		(r.Host != "" && r.Host != u.Host) || len(r.TransferEncoding) != 0 || len(r.Trailer) != 0 {
		return bad()
	}
	switch r.Method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions:
	default:
		return bad()
	}
	path, err := json.Marshal(u.Path)
	if err != nil || !utf8.ValidString(u.Path) || !utf8.ValidString(u.RawQuery) || !callapi.ValidValue(path, "path") || len(u.String()) > constants.CallAPIMaxURLBytes ||
		strings.ContainsFunc(u.RawQuery, func(r rune) bool { return r < 32 || r == 127 }) {
		return bad()
	}
	if u.RawPath != "" {
		decoded, err := url.PathUnescape(u.RawPath)
		if err != nil || decoded != u.Path {
			return bad()
		}
	}
	hasBody := r.Body != nil && r.Body != http.NoBody
	if r.ContentLength < 0 || r.ContentLength > constants.CallAPIMaxWireBodyBytes ||
		(hasBody != (r.ContentLength > 0)) || ((r.Method == http.MethodGet || r.Method == http.MethodHead) && hasBody) {
		return bad()
	}
	copy := r.Clone(ctx)
	copy.GetBody, copy.Close = nil, true
	headers := copy.Header
	copy.Header = make(http.Header, len(headers)+1)
	seen := make(map[string]bool, len(headers))
	for name, values := range headers {
		lower := strings.ToLower(name)
		if !headerNameValid(name) || seen[lower] || forbiddenHeader(lower) {
			return bad()
		}
		seen[lower] = true
		for _, value := range values {
			encoded, err := json.Marshal(value)
			if err != nil || !utf8.ValidString(value) || !callapi.ValidValue(encoded, "header") {
				return bad()
			}
		}
		copy.Header[http.CanonicalHeaderKey(name)] = values
	}
	copy.Header.Set("Accept-Encoding", "identity")
	if !seen["user-agent"] {
		copy.Header["User-Agent"] = []string{""} // Avoid an implicit, uncounted default.
	}
	headerBytes := len("Host: \r\nConnection: close\r\n\r\n") + len(u.Host)
	if hasBody || r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
		headerBytes += len("Content-Length: \r\n") + len(strconv.FormatInt(r.ContentLength, 10))
	}
	for name, values := range copy.Header {
		for _, value := range values {
			if name == "User-Agent" && value == "" {
				continue // net/http suppresses the default when explicitly empty.
			}
			headerBytes += len(name) + len(value) + len(": \r\n")
		}
	}
	if headerBytes > constants.CallAPIMaxHeaderBytes {
		return bad()
	}
	return copy, nil
}

func headerNameValid(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", r) {
			continue
		}
		return false
	}
	return true
}

func forbiddenHeader(name string) bool {
	if strings.HasPrefix(name, "proxy-") {
		return true
	}
	switch name {
	case "cookie", "host", "content-length", "transfer-encoding", "connection", "trailer", "te", "upgrade", "expect", "keep-alive", "accept-encoding":
		return true
	}
	return false
}

func identityEncoding(values []string) bool {
	for _, value := range values {
		if !strings.EqualFold(strings.TrimSpace(value), "identity") {
			return false
		}
	}
	return true
}

// ownedBody prevents late transport reads after Do returns and reads at most one
// extra byte to detect ContentLength mismatches instead of draining arbitrary data.
type ownedBody struct {
	source io.ReadCloser
	reader io.Reader
	mu     sync.Mutex
	closed bool
	reads  sync.WaitGroup
	once   sync.Once
	err    error
}

func (b *ownedBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	b.reads.Add(1)
	b.mu.Unlock()
	defer b.reads.Done()
	return b.reader.Read(p)
}

func (b *ownedBody) Close() error {
	b.once.Do(func() {
		b.mu.Lock()
		b.closed = true
		b.mu.Unlock()
		b.err = b.source.Close()
		b.reads.Wait()
	})
	return b.err
}
