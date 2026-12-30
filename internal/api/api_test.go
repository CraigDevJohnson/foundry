package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/smithy-go"

	"github.com/CraigDevJohnson/foundry/internal/lambdaurl"
	"github.com/CraigDevJohnson/foundry/internal/status"
)

const (
	joinURL    = "https://foundry.example.com:30000/join"
	instanceID = "i-0123456789abcdef0"
)

// now is when the fake observations finish.
var now = time.Date(2026, 10, 13, 18, 3, 12, 0, time.UTC)

type observeFunc func(context.Context) status.Report

func (f observeFunc) Observe(ctx context.Context) status.Report             { return f(ctx) }
func (f observeFunc) ObserveWithoutRetry(ctx context.Context) status.Report { return f(ctx) }

// fixed always reports the same observation.
func fixed(report status.Report) Observer {
	return observeFunc(func(context.Context) status.Report { return report })
}

// refuse fails the test if anything observes the host.
func refuse(t *testing.T) Observer {
	return observeFunc(func(context.Context) status.Report {
		t.Error("the host was observed")
		return status.Report{}
	})
}

// report is one observation. A running host has had its stops read and none
// found; any other host has not had them read.
func report(host, agent, foundry string, launched time.Time) status.Report {
	r := status.Report{ObservedAt: now}
	r.Host.State, r.Host.Reason, r.Host.LaunchTime = host, "observed", launched
	r.SSM.State, r.SSM.Reason = agent, "observed"
	r.HTTPS.State, r.HTTPS.Reason = foundry, "observed"
	r.Stop.State, r.Stop.Reason = stopFor(host, launched), "observed"
	return r
}

func stopFor(host string, launched time.Time) string {
	if host == "running" {
		return "none"
	}
	return "not_checked"
}

// unchanged fails the test if anything starts or stops the host.
type unchanged struct{ t *testing.T }

func (u unchanged) Start(context.Context) (string, error) {
	u.t.Error("the host was started")
	return "", errors.New("unexpected start")
}

func (u unchanged) Stop(context.Context, string, status.StopOrigin) (string, error) {
	u.t.Error("the host was stopped")
	return "", errors.New("unexpected stop")
}

func (u unchanged) RecordIdleSince(context.Context, time.Time) error {
	u.t.Error("the idle timer was written")
	return errors.New("unexpected idle timer")
}

func (u unchanged) KeepOn(context.Context, time.Time) error {
	u.t.Error("the host was kept on")
	return errors.New("unexpected keep-on")
}

func newServer(observer Observer) (http.Handler, *bytes.Buffer) {
	logs := &bytes.Buffer{}
	h := &Handler{Status: observer, Change: unchanged{}, JoinURL: joinURL, Log: slog.New(slog.NewJSONHandler(logs, nil))}
	return h.Router(), logs
}

func do(h http.Handler, method, target string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, httptest.NewRequest(method, target, nil))
	return recorder
}

type answer struct {
	State     string            `json:"state"`
	JoinURL   string            `json:"join_url"`
	StartedAt *string           `json:"started_at"`
	CheckedAt string            `json:"checked_at"`
	Checks    map[string]string `json:"checks"`
}

func decode(t *testing.T, recorder *httptest.ResponseRecorder) answer {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body)
	}
	var a answer
	if err := json.Unmarshal(recorder.Body.Bytes(), &a); err != nil {
		t.Fatalf("decode %q: %v", recorder.Body, err)
	}
	return a
}

func checkJSONHeaders(t *testing.T, header http.Header) {
	t.Helper()
	if header.Get("Content-Type") != "application/json" || header.Get("Cache-Control") != "no-store" {
		t.Errorf("headers %v", header)
	}
}

func TestStateRules(t *testing.T) {
	var missing time.Time
	tests := []struct {
		name                 string
		host, agent, foundry string
		launched             time.Time
		state                string
		started              bool
	}{
		{"stopped", "stopped", "not_checked", "not_checked", now.Add(-2 * time.Hour), Stopped, false},
		{"pending", "pending", "not_checked", "not_checked", now.Add(-5 * time.Second), Starting, true},
		{"pending without a start time", "pending", "not_checked", "not_checked", missing, Starting, false},
		{"ready just after start", "running", "online", "responding", now.Add(-30 * time.Second), Ready, true},
		{"ready long after start", "running", "online", "responding", now.Add(-5 * time.Hour), Ready, true},
		{"ready with the agent offline", "running", "offline", "responding", now.Add(-time.Hour), Ready, true},
		{"ready without a start time", "running", "unknown", "responding", missing, Ready, false},
		{"booting, no answer yet", "running", "online", "unreachable", now.Add(-time.Minute), Starting, true},
		{"one second inside the boot grace", "running", "online", "unexpected_response", now.Add(-10*time.Minute + time.Second), Starting, true},
		{"exactly at the boot grace", "running", "online", "unreachable", now.Add(-10 * time.Minute), Unresponsive, true},
		{"one second past the boot grace", "running", "online", "unknown", now.Add(-10*time.Minute - time.Second), Unresponsive, true},
		{"long past the boot grace", "running", "offline", "unexpected_response", now.Add(-3 * time.Hour), Unresponsive, true},
		{"no answer and no start time", "running", "online", "unreachable", missing, Unresponsive, false},
		{"stopping", "stopping", "not_checked", "not_checked", now.Add(-time.Hour), Stopping, false},
		{"shutting down", "shutting-down", "not_checked", "not_checked", now.Add(-time.Hour), Stopping, false},
		{"EC2 unreadable", "unknown", "not_checked", "not_checked", missing, Unknown, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h, _ := newServer(fixed(report(test.host, test.agent, test.foundry, test.launched)))
			recorder := do(h, http.MethodGet, "/server")
			checkJSONHeaders(t, recorder.Header())
			a := decode(t, recorder)
			if a.State != test.state {
				t.Errorf("state %q, want %q", a.State, test.state)
			}
			if test.started != (a.StartedAt != nil) {
				t.Errorf("started_at %v, want present=%v", a.StartedAt, test.started)
			}
			if a.StartedAt != nil && *a.StartedAt != test.launched.Format(time.RFC3339) {
				t.Errorf("started_at %q, want %q", *a.StartedAt, test.launched.Format(time.RFC3339))
			}
			want := map[string]string{"host": test.host, "agent": test.agent, "foundry": test.foundry, "stop": stopFor(test.host, test.launched)}
			if !reflect.DeepEqual(a.Checks, want) {
				t.Errorf("checks %v, want %v", a.Checks, want)
			}
		})
	}
}

// A running host whose stop could not be read, or was recorded but not checked
// because EC2 gave no start time to place it, is unknown, whatever its join
// page answers: a stop may be under way.
func TestAnUnreadableStopIsUnknown(t *testing.T) {
	for _, test := range []struct {
		stop, reason string
		launched     time.Time
	}{
		{"unknown", "timeout", now.Add(-time.Hour)},
		{"not_checked", "no_launch_time", time.Time{}},
	} {
		r := report("running", "online", "responding", test.launched)
		r.Stop.State, r.Stop.Reason = test.stop, test.reason
		h, _ := newServer(fixed(r))
		a := decode(t, do(h, http.MethodGet, "/server"))
		if a.State != Unknown || a.Checks["stop"] != test.stop {
			t.Errorf("%s: %+v", test.stop, a)
		}
	}
}

// Nothing but a running host whose join page answered 200 is ever ready.
func TestOnlyAnAnsweringJoinPageIsReady(t *testing.T) {
	for _, host := range []string{"pending", "running", "stopping", "stopped", "shutting-down", "unknown"} {
		for _, agent := range []string{"online", "offline", "unknown", "not_checked"} {
			for _, foundry := range []string{"responding", "unexpected_response", "unreachable", "unknown", "not_checked"} {
				for _, launched := range []time.Time{{}, now.Add(-time.Minute), now.Add(-time.Hour)} {
					got := State(report(host, agent, foundry, launched))
					if want := host == "running" && foundry == "responding"; (got == Ready) != want {
						t.Errorf("host=%s agent=%s foundry=%s launched=%v: %s", host, agent, foundry, launched, got)
					}
				}
			}
		}
	}
}

func TestNoServer(t *testing.T) {
	for _, host := range []string{"terminated", "not_found"} {
		h, logs := newServer(fixed(report(host, "not_checked", "not_checked", now.Add(-time.Hour))))
		recorder := do(h, http.MethodGet, "/server")
		checkJSONHeaders(t, recorder.Header())
		if recorder.Code != http.StatusNotFound || recorder.Body.String() != "{\"code\":\"no_server\"}\n" {
			t.Errorf("%s: %d %q", host, recorder.Code, recorder.Body)
		}
		if !strings.Contains(logs.String(), `"state":"no_server"`) {
			t.Errorf("%s: logs %s", host, logs)
		}
	}
}

// The answer has exactly the contract's fields, times in UTC RFC 3339.
func TestAnswerShape(t *testing.T) {
	local := time.FixedZone("local", -7*3600)
	r := report("running", "online", "responding", time.Date(2026, 10, 13, 11, 0, 0, 0, local))
	r.ObservedAt = time.Date(2026, 10, 13, 11, 3, 12, 987654321, local)
	h, _ := newServer(fixed(r))
	recorder := do(h, http.MethodGet, "/server")
	var body map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for key := range body {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if !reflect.DeepEqual(keys, []string{"checked_at", "checks", "join_url", "started_at", "state"}) {
		t.Fatalf("keys %v", keys)
	}
	a := decode(t, recorder)
	if a.JoinURL != joinURL || a.CheckedAt != "2026-10-13T18:03:12Z" || a.StartedAt == nil || *a.StartedAt != "2026-10-13T18:00:00Z" {
		t.Fatalf("%+v body=%s", a, recorder.Body)
	}
}

type ec2Func func(context.Context) (*ec2.DescribeInstancesOutput, error)

func (f ec2Func) DescribeInstances(ctx context.Context, _ *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	return f(ctx)
}

type ssmFunc func(context.Context) (*ssm.DescribeInstanceInformationOutput, error)

func (f ssmFunc) DescribeInstanceInformation(ctx context.Context, _ *ssm.DescribeInstanceInformationInput, _ ...func(*ssm.Options)) (*ssm.DescribeInstanceInformationOutput, error) {
	return f(ctx)
}

type probeFunc func(context.Context) status.HTTPSObservation

func (f probeFunc) Probe(ctx context.Context, _ string) status.HTTPSObservation { return f(ctx) }

// running is EC2's record of the host, with the addresses the answer must
// never carry.
func running(launched time.Time) *ec2.DescribeInstancesOutput {
	return &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{Instances: []ec2types.Instance{{
		InstanceId:       aws.String(instanceID),
		State:            &ec2types.InstanceState{Name: ec2types.InstanceStateNameRunning},
		LaunchTime:       aws.Time(launched),
		PublicIpAddress:  aws.String("52.27.248.145"),
		PrivateIpAddress: aws.String("172.31.40.7"),
	}}}}}
}

// noStops answers for a host with no stop recorded on its tags, so it is
// never asked.
type noStops struct{}

func (noStops) GetCommandInvocation(context.Context, *ssm.GetCommandInvocationInput, ...func(*ssm.Options)) (*ssm.GetCommandInvocationOutput, error) {
	return nil, errors.New("no stop is recorded on the host")
}

// service is the real observation engine over fake providers.
func service(ec2Reader status.EC2Reader, ssmReader status.SSMReader, prober status.HTTPSProber) *status.Service {
	return &status.Service{
		Config: status.Config{Region: "us-west-2", InstanceID: instanceID, HTTPSURL: joinURL},
		EC2:    ec2Reader, SSM: ssmReader, HTTPS: prober, Commands: noStops{},
		Now: func() time.Time { return now },
	}
}

// Reasons, provider errors, page content, instance IDs and addresses stay out
// of every answer; the reasons go to the log for the operator.
func TestAnswersLeakNothing(t *testing.T) {
	secret := "sensitive provider detail"
	leaks := []string{instanceID, "52.27.248.145", "172.31.40.7", secret, "reason", "observed", "access_denied", "provider_error", "unexpected_status", "http_status", "302", "license"}
	tests := []struct {
		name     string
		observer Observer
		code     int
	}{
		{"EC2 denied", service(
			ec2Func(func(context.Context) (*ec2.DescribeInstancesOutput, error) {
				return nil, &smithy.GenericAPIError{Code: "UnauthorizedOperation", Message: secret + " " + instanceID}
			}), nil, nil), http.StatusOK},
		{"EC2 failed", service(
			ec2Func(func(context.Context) (*ec2.DescribeInstancesOutput, error) { return nil, errors.New(secret) }), nil, nil), http.StatusOK},
		{"agent denied and page redirected", service(
			ec2Func(func(context.Context) (*ec2.DescribeInstancesOutput, error) { return running(now.Add(-time.Hour)), nil }),
			ssmFunc(func(context.Context) (*ssm.DescribeInstanceInformationOutput, error) {
				return nil, &smithy.GenericAPIError{Code: "AccessDeniedException", Message: secret}
			}),
			probeFunc(func(context.Context) status.HTTPSObservation {
				return status.HTTPSObservation{Observation: status.Observation{State: "unexpected_response", Reason: "unexpected_status"}, HTTPStatus: 302}
			})), http.StatusOK},
		{"not found", service(
			ec2Func(func(context.Context) (*ec2.DescribeInstancesOutput, error) {
				return nil, &smithy.GenericAPIError{Code: "InvalidInstanceID.NotFound", Message: secret + " " + instanceID}
			}), nil, nil), http.StatusNotFound},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h, logs := newServer(test.observer)
			recorder := do(h, http.MethodGet, "/server")
			if recorder.Code != test.code {
				t.Fatalf("%d %s", recorder.Code, recorder.Body)
			}
			for _, leak := range leaks {
				if strings.Contains(recorder.Body.String(), leak) {
					t.Errorf("answer carries %q: %s", leak, recorder.Body)
				}
			}
			if !strings.Contains(logs.String(), `"host_reason"`) || strings.Contains(logs.String(), secret) {
				t.Errorf("logs %s", logs)
			}
		})
	}
}

func TestCertificateStatusLog(t *testing.T) {
	healthy := now.Add(60 * 24 * time.Hour)
	soon := now.Add(24 * time.Hour).In(time.FixedZone("local", -7*3600))
	for _, test := range []struct {
		name     string
		launched time.Time
		expires  *time.Time
		level    string
	}{
		{"healthy", hourAgo, &healthy, "INFO"},
		{"renewal due", hourAgo, &soon, "WARN"},
		{"during startup", recently, &soon, "INFO"},
		{"no date", hourAgo, nil, "INFO"},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := report("running", "online", "responding", test.launched)
			r.HTTPS.HTTPStatus = http.StatusOK
			r.HTTPS.CertificateExpires = test.expires
			h, logs := newServer(fixed(r))
			recorder := do(h, http.MethodGet, "/server")
			want := `{"state":"ready","join_url":"https://foundry.example.com:30000/join","started_at":"` + test.launched.Format(time.RFC3339) +
				`","checked_at":"2026-10-13T18:03:12Z","checks":{"host":"running","agent":"online","foundry":"responding","stop":"none"}}` + "\n"
			if recorder.Code != http.StatusOK || recorder.Body.String() != want {
				t.Errorf("GET /server: %d %s", recorder.Code, recorder.Body)
			}
			var line map[string]any
			if err := json.NewDecoder(logs).Decode(&line); err != nil {
				t.Fatal(err)
			}
			if line["msg"] != "status" || line["level"] != test.level || line["state"] != Ready {
				t.Errorf("status log: %v", line)
			}
			expiry, hasExpiry := line["certificate_expires"]
			if test.expires == nil {
				if hasExpiry {
					t.Errorf("unexpected certificate expiry: %v", line)
				}
			} else if expiry != test.expires.UTC().Format(time.RFC3339) {
				t.Errorf("certificate expiry: %v", line)
			}
			warning, hasWarning := line["certificate"]
			if hasWarning != (test.level == "WARN") || hasWarning && warning != "renewal_due" {
				t.Errorf("renewal warning: %v", line)
			}
		})
	}
}

func TestStatusProbeCount(t *testing.T) {
	for _, test := range []struct {
		host   ec2types.InstanceStateName
		state  string
		probes int
	}{
		{ec2types.InstanceStateNameRunning, Ready, 1},
		{ec2types.InstanceStateNameStopped, Stopped, 0},
	} {
		t.Run(string(test.host), func(t *testing.T) {
			probes := 0
			observer := service(
				ec2Func(func(context.Context) (*ec2.DescribeInstancesOutput, error) {
					out := running(hourAgo)
					out.Reservations[0].Instances[0].State.Name = test.host
					return out, nil
				}),
				ssmFunc(func(context.Context) (*ssm.DescribeInstanceInformationOutput, error) {
					return &ssm.DescribeInstanceInformationOutput{}, nil
				}),
				probeFunc(func(context.Context) status.HTTPSObservation {
					probes++
					return status.HTTPSObservation{Observation: status.Observation{State: "responding"}}
				}))
			h, _ := newServer(observer)
			a := decode(t, do(h, http.MethodGet, "/server"))
			if a.State != test.state || probes != test.probes {
				t.Errorf("state=%s, probes=%d", a.State, probes)
			}
		})
	}
}

func TestLogsCarryTheReasons(t *testing.T) {
	ping := now.Add(-time.Minute)
	r := report("running", "online", "unexpected_response", now.Add(-time.Hour))
	r.SSM.LastPingAt = &ping
	r.HTTPS.Reason, r.HTTPS.HTTPStatus = "unexpected_status", 302
	h, logs := newServer(fixed(r))
	do(h, http.MethodGet, "/server")
	for _, want := range []string{
		`"level":"INFO","msg":"status","state":"unresponsive","host":"running","host_reason":"observed"`,
		`"foundry":"unexpected_response","foundry_reason":"unexpected_status"`,
		`"foundry_http_status":302`,
		`"agent_last_ping":"2026-10-13T18:02:12Z"`,
		`"msg":"request","method":"GET","route":"GET /server","status":200`,
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs lack %s: %s", want, logs)
		}
	}

	r = report("unknown", "not_checked", "not_checked", time.Time{})
	r.Host.Reason, r.SSM.Reason, r.HTTPS.Reason = "access_denied", "host_unknown", "host_unknown"
	h, logs = newServer(fixed(r))
	do(h, http.MethodGet, "/server")
	if !strings.Contains(logs.String(), `"level":"WARN","msg":"status","state":"unknown","host":"unknown","host_reason":"access_denied"`) {
		t.Errorf("an unreadable host is not a warning: %s", logs)
	}
}

// The Member header and any body change nothing and are never logged.
func TestRequestBodiesAndHeadersAreIgnored(t *testing.T) {
	h, logs := newServer(fixed(report("running", "online", "responding", now.Add(-time.Hour))))
	plain := do(h, http.MethodGet, "/server").Body.String()
	request := httptest.NewRequest(http.MethodGet, "/server?instance=i-fffffffffffffffff", strings.NewReader(`{"instance_id":"i-fffffffffffffffff"}`))
	request.Header.Set("X-Lobby-Member", "member@example.com")
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, request)
	if recorder.Body.String() != plain {
		t.Fatalf("%s != %s", recorder.Body, plain)
	}
	if strings.Contains(logs.String(), "member@example.com") || strings.Contains(logs.String(), "i-fffffffffffffffff") {
		t.Fatalf("logs %s", logs)
	}
}

func TestRoutes(t *testing.T) {
	h, _ := newServer(refuse(t))
	for _, test := range []struct {
		method, path string
		code         int
		body, allow  string
	}{
		{http.MethodGet, "/healthz", http.StatusNoContent, "", ""},
		{http.MethodHead, "/healthz", http.StatusNoContent, "", ""},
		{http.MethodPost, "/healthz", http.StatusMethodNotAllowed, `{"code":"method_not_allowed"}`, "GET, HEAD"},
		{http.MethodPost, "/server", http.StatusMethodNotAllowed, `{"code":"method_not_allowed"}`, "GET, HEAD"},
		{http.MethodPost, "/admin/server", http.StatusMethodNotAllowed, `{"code":"method_not_allowed"}`, "GET, HEAD"},
		{http.MethodGet, "/admin/server", http.StatusNotFound, `{"code":"not_found"}`, ""},
		{http.MethodDelete, "/server", http.StatusMethodNotAllowed, `{"code":"method_not_allowed"}`, "GET, HEAD"},
		{http.MethodGet, "/", http.StatusNotFound, `{"code":"not_found"}`, ""},
		{http.MethodGet, "/nowhere", http.StatusNotFound, `{"code":"not_found"}`, ""},
		{http.MethodGet, "/server/", http.StatusNotFound, `{"code":"not_found"}`, ""},
		{http.MethodGet, "/server/start", http.StatusMethodNotAllowed, `{"code":"method_not_allowed"}`, "POST"},
		{http.MethodPut, "/server/stop", http.StatusMethodNotAllowed, `{"code":"method_not_allowed"}`, "POST"},
		{http.MethodPost, "/server/stop", http.StatusBadRequest, `{"code":"confirmation_required"}`, ""},
		{http.MethodGet, "/server/keep-on", http.StatusMethodNotAllowed, `{"code":"method_not_allowed"}`, "POST"},
		{http.MethodPut, "/server/keep-on", http.StatusMethodNotAllowed, `{"code":"method_not_allowed"}`, "POST"},
		{http.MethodPost, "/server/keep-on", http.StatusNotFound, `{"code":"not_found"}`, ""},
		{http.MethodPost, "/server/restart", http.StatusNotFound, `{"code":"not_found"}`, ""},
		{http.MethodPost, "/server/start/", http.StatusNotFound, `{"code":"not_found"}`, ""},
		{http.MethodGet, "//server", http.StatusNotFound, `{"code":"not_found"}`, ""},
		{http.MethodGet, "/server/../server", http.StatusNotFound, `{"code":"not_found"}`, ""},
		{http.MethodGet, "/./healthz", http.StatusNotFound, `{"code":"not_found"}`, ""},
	} {
		recorder := do(h, test.method, test.path)
		if recorder.Code != test.code || strings.TrimSpace(recorder.Body.String()) != test.body || recorder.Header().Get("Allow") != test.allow {
			t.Errorf("%s %s: %d %q Allow=%q", test.method, test.path, recorder.Code, recorder.Body, recorder.Header().Get("Allow"))
		}
		if recorder.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s: Cache-Control %q", test.method, test.path, recorder.Header().Get("Cache-Control"))
		}
		if test.body != "" && recorder.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s %s: Content-Type %q", test.method, test.path, recorder.Header().Get("Content-Type"))
		}
	}
}

// The observation gets at most 6 seconds, or less when the caller has less.
func TestObservationIsBoundedAtSixSeconds(t *testing.T) {
	var left time.Duration
	h, _ := changeServer(observeFunc(func(ctx context.Context) status.Report {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Error("no deadline")
		}
		left = time.Until(deadline)
		return report("stopped", "not_checked", "not_checked", time.Time{})
	}), &changer{})
	for _, path := range []string{"/server", "/admin/server"} {
		left = 0
		response, err := lambdaurl.Wrap(h)(t.Context(), statusRequest(path, siteSession+"site"))
		if err != nil {
			t.Fatal(err)
		}
		checkLambdaResponse(t, response, http.StatusOK, `"state":"stopped"`)
		if left > ObserveTimeout || left < ObserveTimeout-time.Second {
			t.Fatalf("%s observation had %v", path, left)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/server", nil).WithContext(ctx))
	if left > time.Second {
		t.Fatalf("the caller's shorter deadline was lost: %v", left)
	}
}

// Providers that never answer still give an answer when the bound runs out,
// never a guess.
func TestSlowProvidersStillAnswerInTime(t *testing.T) {
	hang := ec2Func(func(ctx context.Context) (*ec2.DescribeInstancesOutput, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	up := ec2Func(func(context.Context) (*ec2.DescribeInstancesOutput, error) { return running(now.Add(-time.Hour)), nil })
	agentHangs := ssmFunc(func(ctx context.Context) (*ssm.DescribeInstanceInformationOutput, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	pageHangs := probeFunc(func(ctx context.Context) status.HTTPSObservation {
		<-ctx.Done()
		return status.HTTPSObservation{Observation: status.Observation{State: "unreachable", Reason: "timeout"}}
	})
	for _, test := range []struct {
		name     string
		observer Observer
		state    string
		checks   map[string]string
	}{
		{"EC2", service(hang, nil, nil), Unknown, map[string]string{"host": "unknown", "agent": "not_checked", "foundry": "not_checked", "stop": "not_checked"}},
		{"agent and page", service(up, agentHangs, pageHangs), Unresponsive, map[string]string{"host": "running", "agent": "unknown", "foundry": "unreachable", "stop": "none"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := (&Handler{Status: test.observer, Change: unchanged{t}, JoinURL: joinURL, Log: slog.New(slog.DiscardHandler), Timeout: 50 * time.Millisecond}).Router()
			start := time.Now()
			a := decode(t, do(h, http.MethodGet, "/server"))
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("answered after %v", elapsed)
			}
			if a.State != test.state || !reflect.DeepEqual(a.Checks, test.checks) {
				t.Fatalf("%+v", a)
			}
		})
	}
}

func TestLastRun(t *testing.T) {
	const (
		noTag   = "-"
		command = "0b1c2d3e-0000-4000-8000-000000000001"
		started = `{"started_at":"2026-12-24T02:00:00Z"}`
		stopped = `{"started_at":"2026-12-24T02:00:00Z","stop_requested_at":"2026-12-24T02:25:00Z"}`
		idle    = `{"started_at":"2026-12-24T02:00:00Z","stop_requested_at":"2026-12-24T02:25:00Z","stopped_by":"idle"}`
	)
	launched := time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name          string
		launched      time.Time
		requested, by string
		want          string
	}{
		{"idle stop", launched, "2026-12-24T02:25:00Z", "idle", idle},
		{"stop through The Lobby", launched, "2026-12-24T02:25:00Z", "lobby", strings.Replace(idle, "idle", "lobby", 1)},
		{"stop as the host started", launched, "2026-12-24T02:00:00Z", "idle", strings.Replace(idle, "02:25", "02:00", 1)},
		{"stop in another zone", launched, "2026-12-23T19:25:00-07:00", "idle", idle},
		{"stop with a fraction", launched, "2026-12-24T02:25:00.9Z", "idle", idle},
		{"start in another zone", launched.In(time.FixedZone("local", -7*3600)), "2026-12-24T02:25:00Z", "idle", idle},

		{"no cause tag", launched, "2026-12-24T02:25:00Z", noTag, stopped},
		{"empty cause", launched, "2026-12-24T02:25:00Z", "", stopped},
		{"unknown cause", launched, "2026-12-24T02:25:00Z", "member@example.com", stopped},
		{"cause in capitals", launched, "2026-12-24T02:25:00Z", "Idle", stopped},
		{"cause with a space", launched, "2026-12-24T02:25:00Z", "lobby ", stopped},

		{"no stop", launched, noTag, noTag, started},
		{"cause without a stop", launched, noTag, "idle", started},
		{"empty stop", launched, "", "idle", started},
		{"malformed stop", launched, "not-a-time", "idle", started},
		{"stop in Unix seconds", launched, "1798079100", "idle", started},
		{"stop from an earlier run", launched, "2026-12-24T01:59:59Z", "idle", started},
		{"stop earlier in the second the host started", launched.Add(500 * time.Millisecond), "2026-12-24T02:00:00Z", "idle", started},

		{"no start time", time.Time{}, "2026-12-24T02:25:00Z", "idle", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newAWSHost(t)
			f.state, f.launched = "stopped", test.launched
			f.tags["foundry:stop-command"] = command
			for key, value := range map[string]string{"foundry:stop-requested": test.requested, "foundry:stop-by": test.by} {
				if value != noTag {
					f.tags[key] = value
				}
			}
			admin, player := f.ask("/admin/server"), f.ask("/server")
			if got := string(admin["last_run"]); got != test.want {
				t.Errorf("last_run %s, want %s", got, test.want)
			}
			delete(admin, "last_run")
			if !reflect.DeepEqual(admin, player) {
				t.Errorf("beside last_run the admin answer is %s, want the player's %s", admin, player)
			}
			local := do(f.handler.Router(), http.MethodGet, "/server")
			if local.Code != http.StatusOK || strings.Contains(local.Body.String(), "last_run") {
				t.Errorf("the local port answered %d %s", local.Code, local.Body)
			}
			for _, private := range []string{"last_run", "stopped_by", "stop_requested_at", "2026-12-24T02:25", command, "member@example.com"} {
				if strings.Contains(f.logs.String(), private) {
					t.Errorf("a read logged %q: %s", private, &f.logs)
				}
			}
		})
	}

	f := newAWSHost(t)
	f.state, f.tags = "stopped", map[string]string{"foundry:stop-requested": "2026-12-24T02:25:00Z", "foundry:stop-by": "idle"}
	if got := string(f.ask("/admin/server")["last_run"]); got != idle {
		t.Errorf("without a command: last_run %s, want %s", got, idle)
	}
}

func TestLastRunIsOnlyForAStoppedHost(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*awsHost)
		state  string
	}{
		{"stopped", func(f *awsHost) { f.state = "stopped" }, Stopped},
		{"pending", func(f *awsHost) { f.state = "pending" }, Starting},
		{"ready", func(f *awsHost) { f.stop = ssmtypes.CommandInvocationStatusFailed }, Ready},
		{"stop under way", func(f *awsHost) { f.stop = ssmtypes.CommandInvocationStatusInProgress }, Stopping},
		{"powering off", func(f *awsHost) { f.stop = ssmtypes.CommandInvocationStatusSuccess }, Stopping},
		{"unresponsive", func(f *awsHost) { f.stop, f.page = ssmtypes.CommandInvocationStatusFailed, foundryDown }, Unresponsive},
		{"stop unreadable", func(f *awsHost) { f.stop = "Unheard-of" }, Unknown},
		{"stopping", func(f *awsHost) { f.state = "stopping" }, Stopping},
		{"shutting down", func(f *awsHost) { f.state = "shutting-down" }, Stopping},
		{"host unreadable", func(f *awsHost) { f.describeErr = &smithy.GenericAPIError{Code: "UnauthorizedOperation"} }, Unknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newAWSHost(t)
			f.clock = f.clock.Add(10 * time.Minute)
			f.recordStop(ssmtypes.CommandInvocationStatusInProgress)
			f.tags["foundry:stop-by"] = "idle"
			test.change(f)
			for _, path := range []string{"/admin/server", "/server"} {
				got := f.ask(path)
				_, answered := got["last_run"]
				if want := path == "/admin/server" && test.state == Stopped; string(got["state"]) != strconv.Quote(test.state) || answered != want {
					t.Errorf("%s: state %s, last_run %s", path, got["state"], got["last_run"])
				}
			}
		})
	}
	for _, state := range []string{"terminated", "not_found"} {
		r := report(state, "not_checked", "not_checked", hourAgo)
		r.Host.StopRequested, r.Host.StopBy = recently.Format(time.RFC3339), "idle"
		h, _ := changeServer(fixed(r), &changer{})
		response, err := lambdaurl.Wrap(h)(t.Context(), statusRequest("/admin/server", siteSession+"site"))
		if err != nil || response.StatusCode != http.StatusNotFound || response.Body != "{\"code\":\"no_server\"}\n" {
			t.Errorf("%s: %v %+v", state, err, response)
		}
	}
}

func functionURLRequest(method, path, body string) events.LambdaFunctionURLRequest {
	return events.LambdaFunctionURLRequest{
		Version: "2.0",
		RawPath: path,
		Body:    body,
		Headers: map[string]string{"content-type": "application/json"},
		RequestContext: events.LambdaFunctionURLRequestContext{
			HTTP: events.LambdaFunctionURLRequestContextHTTPDescription{Method: method, Path: path},
		},
	}
}

func statusRequest(path, caller string) events.LambdaFunctionURLRequest {
	event := functionURLRequest(http.MethodGet, path, "")
	if caller != "" {
		event.RequestContext.Authorizer = &events.LambdaFunctionURLRequestContextAuthorizerDescription{
			IAM: &events.LambdaFunctionURLRequestContextAuthorizerIAMDescription{UserARN: caller},
		}
	}
	return event
}

var notTheSite = []string{
	"", siteSession, siteSession + "x", siteSession + "wrong/path", siteSession + "bad name",
	siteSession + strings.Repeat("a", 65),
	"arn:aws:sts::123456789012:assumed-role/site-prod-server/site",
	"arn:aws:sts::123456789012:assumed-role/site-dev-server-copy/site",
	"arn:aws:sts::999999999999:assumed-role/site-dev-server/site",
	"arn:aws:sts::123456789012:assumed-role/Operator/operator",
}

func TestAdminServerRequiresSiteSession(t *testing.T) {
	h, logs := changeServer(refuse(t), &changer{})
	for _, caller := range notTheSite {
		event := statusRequest("/admin/server", caller)
		event.Headers["x-lobby-member"] = "private@example.com"
		event.Headers["x-lobby-admin"] = "true"
		event.Headers["x-amzn-caller-arn"] = siteSession + "forged"
		response, err := lambdaurl.Wrap(h)(t.Context(), event)
		if err != nil {
			t.Fatal(err)
		}
		checkLambdaResponse(t, response, http.StatusNotFound, `{"code":"not_found"}`)
	}
	if strings.Contains(logs.String(), "private@example.com") || strings.Contains(logs.String(), "arn:aws:") {
		t.Errorf("denied read logged caller: %s", logs)
	}
	noSite, _ := newServer(refuse(t))
	response, err := lambdaurl.Wrap(noSite)(t.Context(), statusRequest("/admin/server", siteSession+"site"))
	if err != nil {
		t.Fatal(err)
	}
	checkLambdaResponse(t, response, http.StatusNotFound, `{"code":"not_found"}`)
}

func TestLambdaServerUsers(t *testing.T) {
	const count = "876543210123"
	fresh := strconv.FormatInt(now.Unix(), 10) + ":"
	stale := strconv.FormatInt(now.Add(-31*time.Second).Unix(), 10) + ":"
	for _, test := range []struct {
		name, path, tag, page, state, users string
	}{
		{"admin", "/admin/server", fresh + count, "responding", Ready, count},
		{"zero", "/admin/server", fresh + "0", "responding", Ready, "0"},
		{"player", "/server", fresh + count, "responding", Ready, ""},
		{"unresponsive", "/admin/server", fresh + count, "unreachable", Unresponsive, ""},
		{"stale", "/admin/server", stale + count, "responding", Ready, ""},
		{"invalid", "/admin/server", fresh + "private-world", "responding", Ready, ""},
		{"invalid last-busy time", "/admin/server", fresh + count + ":private-world", "responding", Ready, count},
	} {
		t.Run(test.name, func(t *testing.T) {
			observer := service(
				ec2Func(func(context.Context) (*ec2.DescribeInstancesOutput, error) {
					out := running(hourAgo)
					out.Reservations[0].Instances[0].Tags = []ec2types.Tag{
						{Key: aws.String("foundry:users"), Value: aws.String(test.tag)},
						{Key: aws.String("world"), Value: aws.String("private-world")},
					}
					return out, nil
				}),
				ssmFunc(func(context.Context) (*ssm.DescribeInstanceInformationOutput, error) {
					return &ssm.DescribeInstanceInformationOutput{}, nil
				}),
				probeFunc(func(context.Context) status.HTTPSObservation {
					return status.HTTPSObservation{Observation: status.Observation{State: test.page}}
				}))
			h, logs := changeServer(observer, &changer{})
			event := statusRequest(test.path, siteSession+"site")
			if test.path == "/server" {
				event.Headers["x-lobby-admin"] = "true"
				event.Headers["x-lobby-member"] = "private@example.com"
				event.RawQueryString = "admin=true&users=true"
				event.Body = `{"admin":true}`
			}
			response, err := lambdaurl.Wrap(h)(t.Context(), event)
			if err != nil {
				t.Fatal(err)
			}
			checkLambdaResponse(t, response, http.StatusOK, `"state":"`+test.state+`"`)
			var answer struct{ Checks map[string]json.RawMessage }
			if err := json.Unmarshal([]byte(response.Body), &answer); err != nil {
				t.Fatal(err)
			}
			if got := string(answer.Checks["users"]); got != test.users {
				t.Errorf("users=%q, want %q", got, test.users)
			}
			for _, private := range []string{"private-world", "private@example.com", siteSession, test.tag} {
				if strings.Contains(response.Body, private) || strings.Contains(logs.String(), private) {
					t.Errorf("private data in response or logs: %q", private)
				}
			}
			if strings.Contains(logs.String(), count) || strings.Contains(logs.String(), "users") || (test.users == "" && strings.Contains(response.Body, count)) {
				t.Errorf("user count exposed: %s %s", response.Body, logs)
			}
		})
	}
}

// Both status routes distinguish an open world, setup and an unknown sample.
// The tag changes nothing else in the answer or the logs.
func TestLambdaServerWorld(t *testing.T) {
	stamp := strconv.FormatInt(now.Unix(), 10)
	stale := strconv.FormatInt(now.Add(-31*time.Second).Unix(), 10)
	future := strconv.FormatInt(now.Add(time.Second).Unix(), 10)
	beforeLaunch := strconv.FormatInt(hourAgo.Add(-time.Second).Unix(), 10)
	read := func(t *testing.T, path, tag, page, users string) (answer map[string]any, logged string) {
		observer := service(
			ec2Func(func(context.Context) (*ec2.DescribeInstancesOutput, error) {
				out := running(hourAgo)
				out.Reservations[0].Instances[0].Tags = []ec2types.Tag{{Key: aws.String("foundry:users"), Value: aws.String(users)}}
				if tag != "" {
					out.Reservations[0].Instances[0].Tags = append(out.Reservations[0].Instances[0].Tags,
						ec2types.Tag{Key: aws.String("foundry:world"), Value: aws.String(tag)})
				}
				return out, nil
			}),
			ssmFunc(func(context.Context) (*ssm.DescribeInstanceInformationOutput, error) {
				return &ssm.DescribeInstanceInformationOutput{}, nil
			}),
			probeFunc(func(context.Context) status.HTTPSObservation {
				return status.HTTPSObservation{Observation: status.Observation{State: page}}
			}))
		h, logs := changeServer(observer, &changer{})
		response, err := lambdaurl.Wrap(h)(t.Context(), statusRequest(path, siteSession+"site"))
		if err != nil {
			t.Fatal(err)
		}
		checkLambdaResponse(t, response, http.StatusOK, `"state":`)
		if err := json.Unmarshal([]byte(response.Body), &answer); err != nil {
			t.Fatal(err)
		}
		return answer, logs.String()
	}
	busy, zero := stamp+":2", stamp+":0"
	for _, path := range []string{"/server", "/admin/server"} {
		for _, test := range []struct {
			name, tag, page, users, world string
			noWorld                       bool
		}{
			{"open", stamp + ":test-world", "responding", busy, "test-world", false},
			{"open and empty", stamp + ":test-world", "responding", zero, "test-world", false},
			{"unresponsive", stamp + ":test-world", "unreachable", busy, "", false},
			{"no world open", stamp + ":", "responding", "unknown", "", true},
			{"no world and zero", stamp + ":", "responding", zero, "", true},
			{"no world but connected", stamp + ":", "responding", busy, "", false},
			{"no world and old count", stamp + ":", "responding", stale + ":2", "", true},
			{"no world and no answer", stamp + ":", "unreachable", "unknown", "", false},
			{"no sample and zero", "", "responding", zero, "", false},
			{"failed reading", "unknown", "responding", "unknown", "", false},
			{"stale", stale + ":test-world", "responding", busy, "", false},
			{"stale setup", stale + ":", "responding", "unknown", "", false},
			{"future", future + ":test-world", "responding", busy, "", false},
			{"before launch", beforeLaunch + ":test-world", "responding", busy, "", false},
			{"malformed", stamp + ":A Test Campaign", "responding", "unknown", "", false},
		} {
			t.Run(path+" "+test.name, func(t *testing.T) {
				got, logged := read(t, path, test.tag, test.page, test.users)
				want, _ := read(t, path, "", test.page, test.users)
				checks := want["checks"].(map[string]any)
				if _, ok := checks["no_world"]; ok {
					t.Fatal("no_world without a world sample")
				}
				if test.world != "" {
					checks["world"] = test.world
				}
				if test.noWorld {
					checks["no_world"] = true
				}
				if flag := got["checks"].(map[string]any)["no_world"]; flag != checks["no_world"] {
					t.Fatalf("no_world = %v, want %v", flag, checks["no_world"])
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("got %v, want %v", got, want)
				}
				for _, private := range []string{"test-world", "Test Campaign", "world"} {
					if strings.Contains(logged, private) {
						t.Errorf("the log holds %q: %s", private, logged)
					}
				}
			})
		}
	}
}

func TestNoWorldRespectsStopStatus(t *testing.T) {
	for _, tc := range []struct {
		stop    ssmtypes.CommandInvocationStatus
		state   string
		noWorld string
	}{
		{ssmtypes.CommandInvocationStatusInProgress, Stopping, ""},
		{ssmtypes.CommandInvocationStatusSuccess, Stopping, ""},
		{"Unheard-of", Unknown, ""},
		{ssmtypes.CommandInvocationStatusFailed, Ready, "true"},
	} {
		f := newAWSHost(t)
		f.clock = f.clock.Add(10 * time.Minute)
		f.users, f.noWorld = nil, true
		f.recordStop(tc.stop)
		for _, path := range []string{"/server", "/admin/server"} {
			got := f.ask(path)
			var checks map[string]json.RawMessage
			if err := json.Unmarshal(got["checks"], &checks); err != nil {
				t.Fatal(err)
			}
			if string(got["state"]) != strconv.Quote(tc.state) || string(checks["no_world"]) != tc.noWorld {
				t.Errorf("%s after %s: state %s, no_world %s", path, tc.stop, got["state"], checks["no_world"])
			}
		}
	}
}

func checkLambdaResponse(t *testing.T, response events.LambdaFunctionURLResponse, code int, body string) {
	t.Helper()
	if response.StatusCode != code || response.IsBase64Encoded || response.Headers["Cache-Control"] != "no-store" {
		t.Errorf("want status %d, plain body and no-store, got %+v", code, response)
	}
	if code == http.StatusNoContent {
		if response.Body != "" {
			t.Errorf("unexpected body %q", response.Body)
		}
	} else if response.Headers["Content-Type"] != "application/json" || !strings.Contains(response.Body, body) {
		t.Errorf("want JSON containing %s, got %+v", body, response)
	}
}

// The same routes answer through the Lambda adapter main.go uses, given a
// Function URL event (payload format 2.0).
func TestLambdaAdapter(t *testing.T) {
	h, _ := newServer(fixed(report("running", "online", "responding", now.Add(-time.Hour))))
	adapter := lambdaurl.Wrap(h)
	for _, test := range []struct {
		method, path string
		code         int
		body, allow  string
	}{
		{http.MethodGet, "/server", http.StatusOK, `"state":"ready"`, ""},
		{http.MethodGet, "/healthz", http.StatusNoContent, "", ""},
		{http.MethodPost, "/server", http.StatusMethodNotAllowed, `"code":"method_not_allowed"`, "GET, HEAD"},
		{http.MethodGet, "/", http.StatusNotFound, `"code":"not_found"`, ""},
		{http.MethodGet, "//server", http.StatusNotFound, `"code":"not_found"`, ""},
	} {
		event := functionURLRequest(test.method, test.path, "")
		event.Headers["x-lobby-member"] = "member@example.com"
		response, err := adapter(context.Background(), event)
		if err != nil {
			t.Fatal(err)
		}
		checkLambdaResponse(t, response, test.code, test.body)
		if allow := response.Headers["Allow"]; allow != test.allow {
			t.Errorf("%s %s: Allow=%q, want %q", test.method, test.path, allow, test.allow)
		}
	}
}
