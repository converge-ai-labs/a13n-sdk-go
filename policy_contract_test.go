package a13n

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
)

type contractTransport func(*http.Request) (*http.Response, error)

func (f contractTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func readContractJSON(t *testing.T, file string, target any) {
	t.Helper()
	data, err := os.ReadFile("contract/" + file)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, target); err != nil {
		t.Fatal(err)
	}
}

func TestContractRequestPolicies(t *testing.T) {
	var overlay struct {
		Operations map[string]struct {
			Method    string
			Path      string
			Node      []string
			SDKMethod string `json:"sdk_method"`
			Workspace bool   `json:"workspace_scoped"`
		} `json:"operations"`
	}
	var spec struct {
		Paths map[string]map[string]struct {
			Security   []map[string][]string
			Parameters []struct {
				In, Name string
				Schema   struct{ Type string }
			}
		}
	}
	readContractJSON(t, "sdk-overlay.json", &overlay)
	readContractJSON(t, "openapi.json", &spec)
	const base = "https://service.example"
	const workspace = "wsp_0123456789abcdefghij"
	const token = "native-device-token"
	jar, _ := cookiejar.New(nil)
	origin, _ := url.Parse(base)
	jar.SetCookies(origin, []*http.Cookie{{Name: "__Host-a13n_session", Value: "cookie", Secure: true, Path: "/"}})
	var requests []*http.Request
	transport := WithRoundTripper(contractTransport(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r)
		return &http.Response{StatusCode: 400, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	}))
	cookie, err := NewLoginSessionClient(base, LoginSessionConfig{CookieJar: jar, CSRFToken: func() string { return "csrf" }}, transport)
	if err != nil {
		t.Fatal(err)
	}
	scoped, err := cookie.WithOptions(WithWorkspace(workspace))
	if err != nil {
		t.Fatal(err)
	}
	key, err := NewClient(WithServiceURL(base), WithAPIKey("api-key"), transport)
	if err != nil {
		t.Fatal(err)
	}
	for name, op := range overlay.Operations {
		t.Run(name, func(t *testing.T) {
			wire := spec.Paths[op.Path][strings.ToLower(op.Method)]
			wantPath := op.Path
			for _, param := range wire.Parameters {
				if param.In == "path" {
					value := "model"
					if param.Schema.Type == "integer" {
						value = "17"
					}
					wantPath = strings.ReplaceAll(wantPath, "{"+param.Name+"}", value)
				}
			}
			device := false
			for _, requirement := range wire.Security {
				if _, ok := requirement["deviceCredential"]; ok {
					device = true
				}
			}
			if device != (name == "claim_client_pairing" || name == "recognize_client_pairing") {
				t.Fatal("unexpected native device credential operation")
			}
			for _, test := range []struct {
				name   string
				client *Client
			}{
				{"cookie", cookie}, {"scoped cookie", scoped}, {"API key", key},
			} {
				t.Run(test.name, func(t *testing.T) {
					var call reflect.Value
					if name == "password_login" && test.client == key {
						// The public Login wrapper requires a cookie client. Check
						// the generated transport path for this one matrix cell.
						call = reflect.ValueOf(key.Auth.login)
					} else {
						call = contractOperation(t, test.client, op.Node, op.SDKMethod)
					}
					requests = nil
					// A credential on the wrong route, or a pairing call without a
					// credential, fails locally before reaching the transport.
					var rejected []RequestOption
					if !device {
						rejected = append(rejected, WithDeviceCredential(token))
					}
					if err := invokeContractOperation(call, rejected...); err == nil || len(requests) != 0 {
						t.Fatalf("wrong credential policy: error %v, requests %d", err, len(requests))
					}
					var opts []RequestOption
					if device {
						opts = append(opts, WithDeviceCredential(token))
					}
					err := invokeContractOperation(call, opts...)
					if len(requests) != 1 {
						t.Fatalf("expected exactly one request, got %d (error %v)", len(requests), err)
					}
					r := requests[0]
					if r.Method != op.Method || r.URL.Path != wantPath {
						t.Fatalf("got %s %s, want %s %s", r.Method, r.URL.Path, op.Method, wantPath)
					}
					want := map[string]string{"X-Workspace-ID": "", "Authorization": "", "X-A13n-Device-Credential": "", "Cookie": "", "X-CSRF-Token": ""}
					switch {
					case device:
						want["X-A13n-Device-Credential"] = "Bearer " + token
					case test.client == key:
						want["Authorization"] = "Bearer api-key"
					default:
						want["Cookie"] = "__Host-a13n_session=cookie"
						if test.client == scoped && op.Workspace {
							want["X-Workspace-ID"] = workspace
						}
						if r.Method != "GET" && r.Method != "HEAD" && name != "password_login" {
							want["X-CSRF-Token"] = "csrf"
						}
					}
					for header, value := range want {
						if got := r.Header.Get(header); got != value {
							t.Errorf("%s = %q, want %q", header, got, value)
						}
					}
				})
			}
		})
	}
}

func contractMember(goName, pathName string) bool {
	return strings.EqualFold(goName, strings.ReplaceAll(pathName, "_", ""))
}

// Walk the overlay's resource nodes using the installed SDK shape. Handle calls
// bind path arguments; resolving the generated operation by name alone would not
// exercise the actual request builder or the operation policy it selects.
func contractOperation(t *testing.T, c *Client, path []string, method string) reflect.Value {
	t.Helper()
	v := reflect.ValueOf(c)
	for _, part := range path {
		if strings.HasPrefix(part, "{") {
			handle := v.MethodByName("Handle")
			if !handle.IsValid() {
				t.Fatalf("missing Handle on %v", v.Type())
			}
			arg := reflect.New(handle.Type().In(0)).Elem()
			switch arg.Kind() {
			case reflect.String:
				arg.SetString("model")
			case reflect.Int, reflect.Int64:
				arg.SetInt(17)
			default:
				t.Fatalf("unsupported path argument %v", arg.Type())
			}
			v = handle.Call([]reflect.Value{arg})[0]
			continue
		}
		v = reflect.Indirect(v)
		child := v.FieldByNameFunc(func(name string) bool { return contractMember(name, part) })
		if !child.IsValid() {
			t.Fatalf("missing %s on %v", part, v.Type())
		}
		v = child
	}
	for i := range v.NumMethod() {
		if contractMember(v.Type().Method(i).Name, method) {
			return v.Method(i)
		}
	}
	t.Fatalf("missing %s on %v", method, v.Type())
	return reflect.Value{}
}

func invokeContractOperation(call reflect.Value, opts ...RequestOption) error {
	arg := []reflect.Value{reflect.ValueOf(context.Background())}
	for i := 1; i < call.Type().NumIn()-1; i++ {
		typeOf := call.Type().In(i)
		switch {
		case typeOf.Kind() == reflect.String:
			arg = append(arg, reflect.ValueOf(`"contract:1"`).Convert(typeOf))
		case typeOf == reflect.TypeFor[BudgetCreate]():
			arg = append(arg, reflect.ValueOf(BudgetCreate{LimitAmount: BudgetLimitNumber(25)}))
		case typeOf == reflect.TypeFor[UploadFile]():
			arg = append(arg, reflect.ValueOf(UploadFile{Filename: "fixture.txt", Body: strings.NewReader("fixture")}))
		case typeOf == reflect.TypeFor[io.Reader]():
			arg = append(arg, reflect.ValueOf(strings.NewReader("{}")))
		case typeOf.Kind() == reflect.Pointer:
			arg = append(arg, reflect.New(typeOf.Elem()))
		default:
			arg = append(arg, reflect.Zero(typeOf))
		}
	}
	if call.Type().In(call.Type().NumIn()-1) == reflect.TypeFor[[]ResumeOption]() {
		resume := make([]ResumeOption, len(opts))
		for i, opt := range opts {
			resume[i] = opt
		}
		arg = append(arg, reflect.ValueOf(resume))
	} else {
		arg = append(arg, reflect.ValueOf(opts))
	}
	result := call.CallSlice(arg)
	err, _ := result[len(result)-1].Interface().(error)
	return err
}

func TestDeviceCredentialTransportSecurity(t *testing.T) {
	for _, test := range []struct {
		url  string
		sent bool
	}{
		{"https://service.example", true},
		{"http://service.example", false},
		{"http://127.0.0.1:8080", true},
		{"http://[::1]:8080", true},
	} {
		t.Run(test.url, func(t *testing.T) {
			var sent bool
			client, err := NewPublicClient(test.url, WithRoundTripper(contractTransport(func(r *http.Request) (*http.Response, error) {
				sent = true
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
			})))
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Environments.Clients.Pairings.Handle("fixture").Claim(context.Background(), DeviceClaim{}, WithDeviceCredential("fixture-token"))
			if sent != test.sent || (err == nil) != test.sent {
				t.Fatalf("sent = %t, error = %v; want sent = %t", sent, err, test.sent)
			}
		})
	}
}
