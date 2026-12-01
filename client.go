package a13n

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strings"
	"sync"
)

type clientState struct {
	baseURL    string
	key        string
	http       *http.Client
	session    *loginSession
	workspace  string
	logger     *slog.Logger
	maxRetries int
}

func (*Client) String() string         { return "a13n.Client" }
func (c *Client) GoString() string     { return c.String() }
func (c *Client) LogValue() slog.Value { return slog.StringValue(c.String()) }

type loginSession struct {
	mu    sync.RWMutex
	csrf  string
	token func() string
}

func (s *loginSession) currentToken() string {
	s.mu.RLock()
	token := s.csrf
	s.mu.RUnlock()
	if token == "" && s.token != nil {
		return s.token()
	}
	return token
}
func (s *loginSession) setToken(token string) {
	s.mu.Lock()
	s.csrf = token
	s.mu.Unlock()
}

// LoginSessionConfig optionally supplies an existing CookieJar and a callback
// for its CSRF token. Callbacks must be safe for concurrent use. Auth.Login
// updates CSRF state shared by the client and its workspace-scoped derivatives.
type LoginSessionConfig struct {
	CookieJar http.CookieJar
	CSRFToken func() string
}

func (LoginSessionConfig) String() string     { return "a13n.LoginSessionConfig" }
func (c LoginSessionConfig) GoString() string { return c.String() }

type clientConfig struct {
	serviceURL, key, workspace string
	http                       *http.Client
	transport                  http.RoundTripper
	logger                     *slog.Logger
	retries                    int
	deriving                   bool
	session                    *LoginSessionConfig
}

// ClientOption configures a client before it is used.
type ClientOption func(*clientConfig) error

func clientOption(set func(*clientConfig)) ClientOption {
	return func(c *clientConfig) error {
		if c.deriving {
			return errors.New("a13n: WithOptions accepts WithWorkspace only")
		}
		set(c)
		return nil
	}
}

// WithServiceURL sets the Service origin or its reverse-proxy base path.
func WithServiceURL(url string) ClientOption {
	return clientOption(func(c *clientConfig) { c.serviceURL = url })
}

// WithAPIKey supplies the bearer credential for NewClient.
func WithAPIKey(key string) ClientOption { return clientOption(func(c *clientConfig) { c.key = key }) }

// WithHTTPClient uses the supplied client's configuration, disabling redirects.
func WithHTTPClient(client *http.Client) ClientOption {
	return clientOption(func(c *clientConfig) { c.http = client })
}

// WithRoundTripper sets the transport, overriding WithHTTPClient's transport.
func WithRoundTripper(transport http.RoundTripper) ClientOption {
	return clientOption(func(c *clientConfig) { c.transport = transport })
}

// WithLogger logs operation names, attempt numbers, and response statuses.
func WithLogger(logger *slog.Logger) ClientOption {
	return clientOption(func(c *clientConfig) { c.logger = logger })
}

// WithMaxRetries sets the retry count for replayable, admitted operations.
func WithMaxRetries(n int) ClientOption { return clientOption(func(c *clientConfig) { c.retries = n }) }

// WithWorkspace selects the workspace for a login-session client.
func WithWorkspace(id string) ClientOption {
	return func(c *clientConfig) error {
		if id == "" {
			return errors.New("a13n: workspace ID is empty")
		}
		c.workspace = id
		return nil
	}
}

// NewClient reads A13N_SERVICE_URL and A13N_API_KEY when not supplied. An
// explicit service URL also requires an explicit key; it never reads an env key.
func NewClient(opts ...ClientOption) (*Client, error) {
	cfg := clientConfig{retries: 2}
	if err := applyClientOptions(&cfg, opts); err != nil {
		return nil, err
	}
	if cfg.serviceURL == "" {
		cfg.serviceURL = os.Getenv("A13N_SERVICE_URL")
		if cfg.key == "" {
			cfg.key = os.Getenv("A13N_API_KEY")
		}
	}
	if cfg.serviceURL == "" || cfg.key == "" {
		return nil, errors.New("a13n: configure A13N_SERVICE_URL and A13N_API_KEY, or supply both WithServiceURL and WithAPIKey")
	}
	return newClient(cfg)
}

// NewPublicClient constructs a client with no key or login-session cookies.
func NewPublicClient(serviceURL string, opts ...ClientOption) (*Client, error) {
	cfg := clientConfig{retries: 2}
	if err := applyClientOptions(&cfg, opts); err != nil {
		return nil, err
	}
	if cfg.serviceURL != "" || cfg.key != "" {
		return nil, errors.New("a13n: public client accepts its URL as an argument and has no API key")
	}
	cfg.serviceURL = serviceURL
	return newClient(cfg)
}

// NewLoginSessionClient constructs a cookie-authenticated client. Call
// client.Auth.Login(ctx, credentials) to authenticate a new session.
func NewLoginSessionClient(serviceURL string, config LoginSessionConfig, opts ...ClientOption) (*Client, error) {
	cfg := clientConfig{retries: 2, session: &config}
	if err := applyClientOptions(&cfg, opts); err != nil {
		return nil, err
	}
	if cfg.serviceURL != "" || cfg.key != "" {
		return nil, errors.New("a13n: login session accepts its URL as an argument and has no API key")
	}
	cfg.serviceURL = serviceURL
	return newClient(cfg)
}

func applyClientOptions(cfg *clientConfig, opts []ClientOption) error {
	for _, apply := range opts {
		if err := apply(cfg); err != nil {
			return err
		}
	}
	return nil
}

func newClient(cfg clientConfig) (*Client, error) {
	u, err := url.Parse(cfg.serviceURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("a13n: service URL must be HTTP(S) without credentials, query, or fragment")
	}
	if cfg.workspace != "" && cfg.session == nil {
		return nil, errors.New("a13n: workspace scoping requires a login session")
	}
	if cfg.retries < 0 {
		return nil, errors.New("a13n: max retries must be nonnegative")
	}
	var httpClient http.Client
	if cfg.http != nil {
		httpClient = *cfg.http
	}
	if cfg.transport != nil {
		httpClient.Transport = cfg.transport
	}
	httpClient.CheckRedirect = refuseRedirect
	c := &Client{clientState: clientState{baseURL: strings.TrimRight(u.String(), "/") + "/", key: cfg.key, workspace: cfg.workspace,
		http: &httpClient, maxRetries: cfg.retries, logger: cfg.logger}}
	if cfg.session != nil {
		if cfg.session.CookieJar != nil {
			httpClient.Jar = cfg.session.CookieJar
		}
		if httpClient.Jar == nil {
			httpClient.Jar, _ = cookiejar.New(nil)
		}
		c.session = &loginSession{token: cfg.session.CSRFToken}
	} else {
		httpClient.Jar = nil
	}
	c.bindResources()
	return c, nil
}

func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// WithOptions derives a workspace-scoped client sharing transport, cookies and
// CSRF state. Existing handles retain the scope where they were bound.
func (c *Client) WithOptions(opts ...ClientOption) (*Client, error) {
	cfg := clientConfig{deriving: true, workspace: c.workspace}
	if err := applyClientOptions(&cfg, opts); err != nil {
		return nil, err
	}
	if cfg.workspace != "" && c.session == nil {
		return nil, errors.New("a13n: workspace scoping requires a login session")
	}
	scoped := *c
	scoped.workspace = cfg.workspace
	scoped.bindResources()
	return &scoped, nil
}
