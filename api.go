package a13n

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

type retryPolicy uint8

const (
	none retryPolicy = iota
	safe_read
	safe_repeat_post
	idempotent_keyed_post
)

type matchPolicy uint8

const (
	matchNone matchPolicy = iota
	matchRequired
	matchConditional
)

type operation struct {
	deviceCredential bool
	name             string
	statuses         []int
	retry            retryPolicy
	workspace        bool
	ifMatch          matchPolicy
	keyed            bool
	nullable         bool
	rateLimited      bool
}

// RawResponse records HTTP evidence for the most recent response to the call.
// Body is populated on successful buffered requests. Streaming bodies remain
// owned by the returned stream. Do not use the same target concurrently.
type RawResponse struct {
	StatusCode int
	Headers    http.Header
	RequestID  string
	Body       []byte
}

func (RawResponse) String() string     { return "a13n.RawResponse" }
func (r RawResponse) GoString() string { return r.String() }

// ETag returns the response's entity tag, or an empty string if absent.
func (r RawResponse) ETag() string { return r.Headers.Get("ETag") }

type requestConfig struct {
	deviceCredential string
	idempotencyKey   string
	ifMatch          string
	raw              *RawResponse
	disableRetry     bool
}

// RequestOption configures one request independently of the client scope.
type RequestOption func(*requestConfig)

// WithResponseInto captures status, headers, request ID, and buffered body.
func WithResponseInto(target *RawResponse) RequestOption {
	return func(r *requestConfig) { r.raw = target }
}

// WithIdempotencyKey supplies a stable key for a keyed write. If omitted, the
// client chooses a fresh key once per call and reuses it across safe retries.
func WithIdempotencyKey(key string) RequestOption {
	return func(r *requestConfig) { r.idempotencyKey = key }
}

// WithIfMatch supplies the conditional precondition for memory revision restore.
// Other CAS operations accept their required ETag as a method argument.
func WithIfMatch(etag string) RequestOption { return func(r *requestConfig) { r.ifMatch = etag } }

// WithDeviceCredential supplies the bare native device token for pairing claim
// or recognition. The request carries only device authentication. Use HTTPS
// outside of Service's explicit loopback development mode.
func WithDeviceCredential(token string) RequestOption {
	return func(r *requestConfig) { r.deviceCredential = token }
}

func noRetry() RequestOption { return func(r *requestConfig) { r.disableRetry = true } }

func newKey() string {
	var random [16]byte
	rand.Read(random[:])
	return hex.EncodeToString(random[:])
}

func configuration(op operation, match string, opts []RequestOption) (requestConfig, error) {
	var cfg requestConfig
	for _, apply := range opts {
		apply(&cfg)
	}
	if cfg.raw != nil {
		*cfg.raw = RawResponse{}
	}
	if op.deviceCredential && cfg.deviceCredential == "" {
		return cfg, errors.New("a13n: operation requires a device credential")
	}
	if !op.deviceCredential && cfg.deviceCredential != "" {
		return cfg, errors.New("a13n: operation does not accept a device credential")
	}
	if op.ifMatch == matchRequired {
		if match == "" {
			return cfg, ErrPreconditionRequired
		}
		if cfg.ifMatch != "" {
			return cfg, errors.New("a13n: pass one If-Match value")
		}
		cfg.ifMatch = match
	} else if op.ifMatch == matchNone && cfg.ifMatch != "" {
		return cfg, errors.New("a13n: operation does not accept If-Match")
	}
	if op.keyed && cfg.idempotencyKey == "" {
		cfg.idempotencyKey = newKey()
	}
	if !op.keyed && cfg.idempotencyKey != "" {
		return cfg, errors.New("a13n: operation does not accept an idempotency key")
	}
	return cfg, nil
}

const responseLimit = 16 << 20

func capture(raw *RawResponse, res *http.Response) {
	if raw != nil {
		*raw = RawResponse{StatusCode: res.StatusCode, Headers: res.Header.Clone(), RequestID: res.Header.Get("X-Request-ID")}
	}
}

func readResponse(response *http.Response) ([]byte, error) {
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, responseLimit+1))
	if err != nil {
		return nil, ErrTransport
	}
	if len(data) > responseLimit {
		return nil, unexpected(response, "response body exceeds 16 MiB")
	}
	return data, nil
}

func unexpected(res *http.Response, problem string) error {
	return &UnexpectedResponseError{StatusCode: res.StatusCode, RequestID: res.Header.Get("X-Request-ID"), Problem: problem}
}

func unsuccessful(res *http.Response, data []byte) *APIStatusError {
	var body struct {
		Error struct {
			Code      string                     `json:"code"`
			Message   string                     `json:"message"`
			Details   map[string]json.RawMessage `json:"details"`
			RequestID string                     `json:"request_id"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &body)
	e := body.Error
	requestID := res.Header.Get("X-Request-ID")
	if requestID == "" {
		requestID = e.RequestID
	}
	if e.Message == "" {
		e.Message = http.StatusText(res.StatusCode)
	}
	var reason string
	_ = json.Unmarshal(e.Details["reason"], &reason)
	return &APIStatusError{StatusCode: res.StatusCode, Code: e.Code, Reason: reason, Message: e.Message, Details: e.Details, RequestID: requestID, retryAfter: res.Header.Get("Retry-After")}
}

func sleep(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

const maxRetryAfter = 60 * time.Second

func retryAfter(header string) (time.Duration, bool) {
	// A valid but unrepresentably large delay also prohibits a retry.
	if seconds, err := strconv.ParseUint(header, 10, 32); err == nil {
		return time.Duration(seconds) * time.Second, true
	} else if errors.Is(err, strconv.ErrRange) {
		return maxRetryAfter + time.Second, true
	}
	if date, err := http.ParseTime(header); err == nil {
		return max(0, time.Until(date)), true
	}
	return 0, false
}

func canWaitForRetryAfter(ctx context.Context, delay time.Duration) bool {
	deadline, bounded := ctx.Deadline()
	return delay <= maxRetryAfter && (!bounded || delay < time.Until(deadline))
}

func retryBackoff(attempt int) time.Duration {
	return 100 * time.Millisecond << min(attempt, 6)
}

func (op operation) retryStatus(code int) bool {
	return (code == 429 && op.rateLimited) || code == 500 || code == 502 || code == 503 || code == 504
}

func dispatchedError(ctx context.Context, op operation, key string, write bool, res *http.Response, cause error) error {
	if err := ctx.Err(); err != nil {
		cause = err
	}
	if !write {
		return cause
	}
	e := &UnknownOutcomeError{Operation: op.name, IdempotencyKey: key, Cause: cause}
	if res != nil {
		e.StatusCode, e.RequestID = res.StatusCode, res.Header.Get("X-Request-ID")
	}
	return e
}

func invalidHeader(h http.Header) bool {
	for _, values := range h {
		for _, value := range values {
			for i := 0; i < len(value); i++ {
				if value[i] < 32 && value[i] != '\t' || value[i] == 127 {
					return true
				}
			}
		}
	}
	return false
}

func dispatch(ctx context.Context, c *Client, op operation, request *http.Request, buildErr error, match string, opts []RequestOption) (*http.Response, requestConfig, error) {
	cfg, err := configuration(op, match, opts)
	if err == nil && buildErr != nil {
		err = errors.New("a13n: could not encode request for " + op.name)
	}
	if err == nil && op.deviceCredential && request.URL.Scheme != "https" {
		host := request.URL.Hostname()
		if !strings.EqualFold(host, "localhost") && !net.ParseIP(host).IsLoopback() {
			err = errors.New("a13n: device credentials require HTTPS or loopback HTTP")
		}
	}
	if request != nil && err != nil && request.Body != nil {
		request.Body.Close()
	}
	if err != nil {
		return nil, cfg, err
	}
	if err = ctx.Err(); err != nil {
		if request.Body != nil {
			request.Body.Close()
		}
		return nil, cfg, err
	}
	if request.Header.Get("Accept") == "" {
		request.Header.Set("Accept", "application/json")
	}
	write := request.Method != http.MethodGet && request.Method != http.MethodHead
	httpClient := c.http
	if op.deviceCredential {
		request.Header.Set("X-A13n-Device-Credential", "Bearer "+cfg.deviceCredential)
		// net/http adds Cookie after request construction. Use the same transport
		// without its jar so pairing cannot carry a browser login session.
		isolated := *httpClient
		isolated.Jar = nil
		httpClient = &isolated
	} else {
		if c.key != "" {
			request.Header.Set("Authorization", "Bearer "+c.key)
		}
		if op.workspace && c.workspace != "" {
			request.Header.Set("X-Workspace-ID", c.workspace)
		}
		if write && c.session != nil && op.name != "password_login" {
			if token := c.session.currentToken(); token != "" {
				request.Header.Set("X-CSRF-Token", token)
			}
		}
	}
	if cfg.ifMatch != "" {
		request.Header.Set("If-Match", cfg.ifMatch)
	}
	if cfg.idempotencyKey != "" {
		request.Header.Set("Idempotency-Key", cfg.idempotencyKey)
	}
	if invalidHeader(request.Header) {
		if request.Body != nil {
			request.Body.Close()
		}
		return nil, cfg, errors.New("a13n: invalid request header value")
	}
	replayable := request.Body == nil || request.Body == http.NoBody || request.GetBody != nil
	retry := !cfg.disableRetry && replayable && cfg.ifMatch == "" && op.retry != none
	var uncertain error
	for attempt := 0; ; attempt++ {
		req := request.Clone(ctx)
		if attempt > 0 && request.GetBody != nil {
			req.Body, err = request.GetBody()
			if err != nil {
				return nil, cfg, dispatchedError(ctx, op, cfg.idempotencyKey, write, nil, ErrTransport)
			}
		}
		if write {
			// net/http may implicitly retry a request carrying Idempotency-Key. All
			// writes are replayed only through the operation policy above.
			req.GetBody = nil
			if req.Body == nil || req.Body == http.NoBody {
				req.Body = io.NopCloser(strings.NewReader(""))
				req.ContentLength = -1
			}
		}
		response, sendErr := httpClient.Do(req)
		status := 0
		if response != nil {
			status = response.StatusCode
			capture(cfg.raw, response)
		}
		if c.logger != nil {
			c.logger.DebugContext(ctx, "a13n HTTP request", "operation", op.name, "status", status, "attempt", attempt+1)
		}
		if sendErr != nil {
			cause := ErrTransport
			var netErr net.Error
			if errors.As(sendErr, &netErr) && netErr.Timeout() {
				cause = errors.Join(ErrTransport, context.DeadlineExceeded)
			}
			uncertain = dispatchedError(ctx, op, cfg.idempotencyKey, write, response, cause)
			if !retry || attempt >= c.maxRetries || ctx.Err() != nil {
				return nil, cfg, uncertain
			}
			if err := sleep(ctx, retryBackoff(attempt)); err != nil {
				return nil, cfg, dispatchedError(ctx, op, cfg.idempotencyKey, write, response, err)
			}
			continue
		}
		if slices.Contains(op.statuses, status) {
			return response, cfg, nil
		}
		if status >= 200 && status < 300 {
			response.Body.Close()
			return nil, cfg, dispatchedError(ctx, op, cfg.idempotencyKey, write, response, unexpected(response, "undocumented success status"))
		}
		data, bodyErr := readResponse(response)
		apiErr := unsuccessful(response, data)
		if cfg.raw != nil && cfg.raw.RequestID == "" {
			cfg.raw.RequestID = apiErr.RequestID
		}
		// A gateway error or truncated reply does not establish whether a write
		// reached Service. A later non-success cannot erase earlier uncertainty.
		if write && (bodyErr != nil || apiErr.Code == "") {
			uncertain = dispatchedError(ctx, op, cfg.idempotencyKey, true, response, errors.Join(apiErr, bodyErr))
		}
		if !retry || attempt >= c.maxRetries || !op.retryStatus(status) {
			if write && uncertain != nil {
				return nil, cfg, uncertain
			}
			return nil, cfg, apiErr
		}
		delay, advised := retryAfter(apiErr.retryAfter)
		if !advised {
			delay = retryBackoff(attempt)
		} else if !canWaitForRetryAfter(ctx, delay) {
			if write && uncertain != nil {
				return nil, cfg, uncertain
			}
			return nil, cfg, apiErr
		}
		if err := sleep(ctx, delay); err != nil {
			if uncertain != nil && write {
				return nil, cfg, dispatchedError(ctx, op, cfg.idempotencyKey, true, response, err)
			}
			return nil, cfg, err
		}
	}
}

func doJSON[T any](ctx context.Context, c *Client, op operation, req *http.Request, reqErr error, match string, opts []RequestOption) (*T, error) {
	res, cfg, err := dispatch(ctx, c, op, req, reqErr, match, opts)
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusNoContent {
		res.Body.Close()
		return nil, nil
	}
	write := req.Method != http.MethodGet && req.Method != http.MethodHead
	data, err := readResponse(res)
	if err != nil {
		return nil, dispatchedError(ctx, op, cfg.idempotencyKey, write, res, err)
	}
	if cfg.raw != nil {
		cfg.raw.Body = data
	}
	if op.name == "get_run" || op.name == "get_inbox_entry" || op.name == "get_model_catalog" {
		// These operations expose a default typed result. Explicit section or
		// compact selectors can change the wire shape; never decode their
		// response as an empty model/page.
		var shape struct {
			Representation string `json:"representation"`
			View           string `json:"view"`
		}
		if json.Unmarshal(data, &shape) == nil && (shape.Representation == "fragment" || (op.name != "get_model_catalog" && shape.View == "compact")) {
			if cfg.raw != nil {
				return nil, nil
			}
			return nil, unexpected(res, "alternate representation requires WithResponseInto")
		}
	}
	var model *T
	if err := decodeJSON(data, &model); err != nil || (model == nil && !op.nullable) {
		return nil, dispatchedError(ctx, op, cfg.idempotencyKey, write, res, unexpected(res, "invalid JSON success body"))
	}
	return model, nil
}

func doEmpty(ctx context.Context, c *Client, op operation, req *http.Request, reqErr error, match string, opts []RequestOption) error {
	res, _, err := dispatch(ctx, c, op, req, reqErr, match, opts)
	if res != nil {
		res.Body.Close()
	}
	return err
}

// BinaryBody gives the caller ownership of a streaming response body.
type BinaryBody struct {
	io.ReadCloser
	ContentType string
}

// BinaryRequest is a typed binary content transfer.
type BinaryRequest struct {
	Body        io.Reader
	ContentType string
}

func doBinary(ctx context.Context, c *Client, op operation, req *http.Request, err error, match string, opts []RequestOption) (*BinaryBody, error) {
	res, _, err := dispatch(ctx, c, op, req, err, match, opts)
	if err != nil {
		return nil, err
	}
	return &BinaryBody{ReadCloser: res.Body, ContentType: res.Header.Get("Content-Type")}, nil
}

func decodeJSON(data []byte, model any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := d.Decode(model); err != nil {
		return err
	}
	if d.Decode(new(json.RawMessage)) != io.EOF {
		return ErrProtocol
	}
	return nil
}
