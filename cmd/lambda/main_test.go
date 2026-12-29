package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-lambda-go/events"

	"github.com/CraigDevJohnson/foundry/internal/lambdaurl"
)

func environment(overrides map[string]string) func(string) string {
	values := map[string]string{
		"FOUNDRY_AWS_REGION":  "us-west-2",
		"FOUNDRY_INSTANCE_ID": "i-0123456789abcdef0",
		"FOUNDRY_HTTPS_URL":   "https://foundry.example.com:30000/join",
	}
	for key, value := range overrides {
		values[key] = value
	}
	return func(key string) string { return values[key] }
}

// Each missing or invalid setting stops the controller before it serves, and
// the error names the setting.
func TestInvalidConfigurationStopsBeforeServing(t *testing.T) {
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	for _, variable := range []string{"FOUNDRY_AWS_REGION", "FOUNDRY_INSTANCE_ID", "FOUNDRY_HTTPS_URL"} {
		handler, err := newHandler(context.Background(), environment(map[string]string{variable: ""}), log)
		if handler != nil || err == nil || !strings.Contains(err.Error(), variable) {
			t.Fatalf("%s unset: handler=%v err=%v", variable, handler, err)
		}
	}
}

// The site role is optional, but one that is not an IAM role ARN stops the
// controller too.
func TestInvalidSiteRoleStopsBeforeServing(t *testing.T) {
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	for _, value := range []string{"site-dev-server", "arn:aws:iam::123456789012:user/site-dev-server", "arn:aws:sts::123456789012:assumed-role/site-dev-server/x"} {
		handler, err := newHandler(context.Background(), environment(map[string]string{"FOUNDRY_SITE_ROLE_ARN": value}), log)
		if handler != nil || err == nil || !strings.Contains(err.Error(), "FOUNDRY_SITE_ROLE_ARN") {
			t.Fatalf("%q: handler=%v err=%v", value, handler, err)
		}
	}
	if _, err := newHandler(context.Background(), environment(map[string]string{"FOUNDRY_SITE_ROLE_ARN": "arn:aws:iam::123456789012:role/site-dev-server"}), log); err != nil {
		t.Fatal(err)
	}
}

// A valid configuration builds the routes without credentials or an AWS call.
func TestValidConfigurationServesWithoutAWS(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "none")
	for _, name := range []string{"AWS_PROFILE", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} {
		t.Setenv(name, "")
	}
	t.Setenv("AWS_CONFIG_FILE", empty)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", empty)
	handler, err := newHandler(context.Background(), environment(nil), slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	handler.Router().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recorder.Code != http.StatusNoContent || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", recorder.Code, recorder.Header())
	}
}

// The party bucket is optional, and with one the reads go to the endpoint in
// the environment with the bucket in the path.
func TestPartyBucket(t *testing.T) {
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	for _, value := range []string{"a", "Party", "party.bucket", "arn:aws:s3:::party", "party/x"} {
		handler, err := newHandler(t.Context(), environment(map[string]string{"FOUNDRY_PARTY_BUCKET": value}), log)
		if handler != nil || err == nil || !strings.Contains(err.Error(), "FOUNDRY_PARTY_BUCKET") {
			t.Fatalf("%q: handler=%v err=%v", value, handler, err)
		}
	}

	var asked []string
	standIn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.Path+" "+r.URL.Query().Get("prefix"))
		io.WriteString(w, `<ListBucketResult><Contents><Key>exports/current/test-world</Key></Contents></ListBucketResult>`)
	}))
	defer standIn.Close()
	t.Setenv("AWS_ENDPOINT_URL", standIn.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	handler, err := newHandler(t.Context(), environment(map[string]string{
		"FOUNDRY_PARTY_BUCKET": "party-bucket", "FOUNDRY_SITE_ROLE_ARN": "arn:aws:iam::123456789012:role/site-dev-server",
	}), log)
	if err != nil {
		t.Fatal(err)
	}
	response, err := lambdaurl.Wrap(handler.Router())(t.Context(), events.LambdaFunctionURLRequest{
		RawPath: "/parties",
		RequestContext: events.LambdaFunctionURLRequestContext{
			HTTP: events.LambdaFunctionURLRequestContextHTTPDescription{Method: http.MethodGet},
			Authorizer: &events.LambdaFunctionURLRequestContextAuthorizerDescription{IAM: &events.LambdaFunctionURLRequestContextAuthorizerIAMDescription{
				UserARN: "arn:aws:sts::123456789012:assumed-role/site-dev-server/site",
			}},
		},
	})
	if err != nil || response.Body != `{"worlds":["test-world"]}`+"\n" {
		t.Fatalf("%+v %v", response, err)
	}
	if len(asked) != 1 || asked[0] != "GET /party-bucket exports/current/" && asked[0] != "GET /party-bucket/ exports/current/" {
		t.Fatalf("asked %q", asked)
	}
}

// Only the schedule's exact input runs the idle check. Everything else goes to
// the routes, as it did before the check, whatever a caller of the Function URL
// puts in its request.
func TestOnlyTheScheduleRunsTheIdleCheck(t *testing.T) {
	const input = `{"foundry":"idle-check"}`
	request := func(path, query, body string) string {
		event, err := json.Marshal(events.LambdaFunctionURLRequest{
			Version: "2.0", RawPath: path, RawQueryString: query, Body: body,
			Headers:               map[string]string{"foundry": "idle-check"},
			QueryStringParameters: map[string]string{"foundry": "idle-check"},
			RequestContext: events.LambdaFunctionURLRequestContext{
				HTTP: events.LambdaFunctionURLRequestContextHTTPDescription{Method: http.MethodPost, Path: path},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(event)
	}
	for _, test := range []struct {
		name, payload  string
		checks, routed int
		wantErr        bool
	}{
		{"schedule", input, 1, 0, false},
		{"schedule, spaced", `{ "foundry" : "idle-check" }`, 1, 0, false},
		{"body", request("/", "", input), 0, 1, false},
		{"query", request("/server", "foundry=idle-check", input), 0, 1, false},
		{"path", request("/idle-check", "", ""), 0, 1, false},
		{"extra field", `{"foundry":"idle-check","rawPath":"/healthz"}`, 0, 1, false},
		{"other value", `{"foundry":"stop"}`, 0, 1, false},
		{"other case", `{"Foundry":"idle-check"}`, 0, 1, false},
		{"plain scheduled event", `{"source":"aws.events","detail-type":"Scheduled Event","detail":{"foundry":"idle-check"}}`, 0, 1, false},
		{"empty", `{}`, 0, 1, false},
		{"null", `null`, 0, 1, false},
		{"not an object", `["foundry","idle-check"]`, 0, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			checks, routed := 0, 0
			handle := function(
				lambdaurl.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					routed++
					w.WriteHeader(http.StatusNoContent)
				})),
				func(context.Context) { checks++ })
			_, err := handle(t.Context(), json.RawMessage(test.payload))
			if checks != test.checks || routed != test.routed || (err != nil) != test.wantErr {
				t.Errorf("%d checks, %d requests, err=%v", checks, routed, err)
			}
		})
	}
}

// The local listener stays on a loopback address: anything another computer
// could reach is refused.
func TestListenAddress(t *testing.T) {
	if got, err := listenAddr(environment(nil)); got != "127.0.0.1:8083" || err != nil {
		t.Fatalf("default address %q %v", got, err)
	}
	for _, addr := range []string{"127.0.0.1:9000", "localhost:9000", "[::1]:9000", "127.1.2.3:9000"} {
		if got, err := listenAddr(environment(map[string]string{"FOUNDRY_ADDR": addr})); got != addr || err != nil {
			t.Errorf("FOUNDRY_ADDR %s gave %q %v", addr, got, err)
		}
	}
	for _, addr := range []string{"0.0.0.0:8083", ":8083", "192.168.1.20:8083", "[::]:8083", "foundry.example:8083", "127.0.0.1"} {
		if got, err := listenAddr(environment(map[string]string{"FOUNDRY_ADDR": addr})); err == nil {
			t.Errorf("FOUNDRY_ADDR %s was allowed as %q", addr, got)
		}
	}
}

// The local listener answers only requests addressed to this computer, and
// refuses a browser's cross-origin POST, while curl's requests pass.
func TestLocalOnly(t *testing.T) {
	handler := localOnly(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, test := range []struct {
		name, method, host string
		header             map[string]string
		want               int
	}{
		{"curl status", http.MethodGet, "127.0.0.1:8083", nil, http.StatusNoContent},
		{"curl stop", http.MethodPost, "127.0.0.1:8083", nil, http.StatusNoContent},
		{"localhost", http.MethodPost, "LocalHost:8083", nil, http.StatusNoContent},
		{"IPv6", http.MethodGet, "[::1]:8083", nil, http.StatusNoContent},
		{"no port", http.MethodGet, "127.0.0.1", nil, http.StatusNoContent},
		{"LAN address", http.MethodPost, "192.168.1.20:8083", nil, http.StatusMisdirectedRequest},
		{"any address", http.MethodPost, "0.0.0.0:8083", nil, http.StatusMisdirectedRequest},
		{"same origin", http.MethodPost, "127.0.0.1:8083", map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusNoContent},
		{"another domain", http.MethodGet, "rebound.example:8083", nil, http.StatusMisdirectedRequest},
		{"localhost subdomain", http.MethodGet, "localhost.rebound.example", nil, http.StatusMisdirectedRequest},
		{"empty", http.MethodGet, "", nil, http.StatusMisdirectedRequest},
		{"cross site", http.MethodPost, "127.0.0.1:8083", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"other origin", http.MethodPost, "127.0.0.1:8083", map[string]string{"Origin": "https://page.example"}, http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, "/server/stop", strings.NewReader(`{"nobody_playing":true}`))
			request.Host = test.host
			for key, value := range test.header {
				request.Header.Set(key, value)
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != test.want {
				t.Fatalf("%d, want %d", recorder.Code, test.want)
			}
		})
	}
}
