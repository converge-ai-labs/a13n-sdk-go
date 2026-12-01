# Authentication

Set `A13N_SERVICE_URL` and `A13N_API_KEY`, then call `a13n.NewClient()`. The API key selects its own workspace. An explicit origin must be paired with an explicit key:

```go
client, err := a13n.NewClient(
    a13n.WithServiceURL("https://service.example.com"),
    a13n.WithAPIKey(key),
)
```

Use `a13n.NewPublicClient(origin)` for unauthenticated requests such as health checks. For account and identity administration, establish a login session:

```go
client, err := a13n.NewLoginSessionClient(origin, a13n.LoginSessionConfig{})
if err != nil { return err }
_, err = client.Auth.Login(ctx, a13n.LoginInput{Email: email, Password: &password})
if err != nil { return err }
workspace, err := client.WithOptions(a13n.WithWorkspace(workspaceID))
```

The workspace client shares transport, cookies, and current CSRF state with the original. Workspace-scoped operations send `X-Workspace-ID`; account and public operations retain their own scope. A client created from `LoginSessionConfig{CookieJar: jar}` can call `client.Auth.Session.Get(ctx)` to read and retain the session's CSRF token.

Use `WithHTTPClient` or `WithRoundTripper` for custom CA bundles, proxies, telemetry, or test transports. The SDK disables redirects on its client copy. `WithLogger` accepts `*slog.Logger` and logs operation names, HTTP statuses, and attempt counts. It omits request URLs, headers, and bodies.
