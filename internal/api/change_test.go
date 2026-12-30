package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/smithy-go"

	"github.com/CraigDevJohnson/foundry/internal/control"
	"github.com/CraigDevJohnson/foundry/internal/lambdaurl"
	"github.com/CraigDevJohnson/foundry/internal/status"
)

// answeredAt is when a change's answer is stamped, after the observation.
var answeredAt = now.Add(2 * time.Second)

const siteSession = "arn:aws:sts::123456789012:assumed-role/site-dev-server/"

// changer records the starts and stops asked for and answers as told.
type changer struct {
	mu            sync.Mutex
	starts, stops int
	startState    string
	startErr      error
	stopErr       error
	deadlines     []time.Duration
}

func (c *changer) RecordIdleSince(context.Context, time.Time) error {
	return errors.New("unexpected scheduled timer write")
}

func (c *changer) KeepOn(ctx context.Context, _ time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.record(ctx)
	return nil
}

func (c *changer) Start(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.starts++
	c.record(ctx)
	if c.startState == "" {
		c.startState = "pending"
	}
	return c.startState, c.startErr
}

func (c *changer) Stop(ctx context.Context, _ string, _ status.StopOrigin) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stops++
	c.record(ctx)
	if c.stopErr != nil && !errors.Is(c.stopErr, control.ErrStopNotRecorded) {
		return "", c.stopErr
	}
	return "0b1c2d3e-0000-4000-8000-000000000001", c.stopErr
}

func (c *changer) record(ctx context.Context) {
	if deadline, ok := ctx.Deadline(); ok {
		c.deadlines = append(c.deadlines, time.Until(deadline))
	}
}

func (c *changer) counts() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.starts, c.stops
}

func changeServer(observer Observer, change *changer) (http.Handler, *bytes.Buffer) {
	logs := &bytes.Buffer{}
	h := &Handler{
		Status: observer, Change: change, JoinURL: joinURL, SiteSession: siteSession,
		FunctionName: "foundry-prod-controller",
		Log:          slog.New(slog.NewJSONHandler(logs, nil)),
		Now:          func() time.Time { return answeredAt },
	}
	return h.Router(), logs
}

const confirmation = `{"nobody_playing":true}`

func post(h http.Handler, path, body string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	return recorder
}

func withStop(r status.Report, state string, requested time.Time) status.Report {
	r.Stop.State, r.Stop.Reason, r.Stop.RequestedAt = state, "observed", requested
	return r
}

// The answer to a change, in the shape GET /server answers.
func decodeStatus(t *testing.T, recorder *httptest.ResponseRecorder, code int) answer {
	t.Helper()
	if recorder.Code != code {
		t.Fatalf("status %d, want %d: %s", recorder.Code, code, recorder.Body)
	}
	checkJSONHeaders(t, recorder.Header())
	var a answer
	if err := json.Unmarshal(recorder.Body.Bytes(), &a); err != nil {
		t.Fatalf("decode %q: %v", recorder.Body, err)
	}
	if a.JoinURL != joinURL {
		t.Fatalf("join_url %q", a.JoinURL)
	}
	return a
}

func checkCode(t *testing.T, recorder *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	checkJSONHeaders(t, recorder.Header())
	if recorder.Code != status || strings.TrimSpace(recorder.Body.String()) != `{"code":"`+code+`"}` {
		t.Fatalf("%d %s, want %d %s", recorder.Code, recorder.Body, status, code)
	}
}

var (
	hourAgo   = now.Add(-time.Hour)
	recently  = now.Add(-2 * time.Minute)
	longAgo   = now.Add(-stopGrace)
	readyHost = report("running", "online", "responding", hourAgo)
)

func checkChangeMetric(t *testing.T, logs *bytes.Buffer, failedAction string) {
	t.Helper()
	count := 0
	for line := range bytes.Lines(logs.Bytes()) {
		var event map[string]any
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatalf("invalid log line: %v", err)
		}
		metadata, ok := event["_aws"]
		if !ok {
			continue
		}
		count++
		want := map[string]any{
			"Timestamp": float64(answeredAt.UnixMilli()),
			"CloudWatchMetrics": []any{map[string]any{
				"Namespace":  "Foundry",
				"Dimensions": []any{[]any{"Action"}, []any{"FunctionName"}},
				"Metrics":    []any{map[string]any{"Name": "ChangeFailed", "Unit": "Count"}},
			}},
		}
		if !reflect.DeepEqual(metadata, want) || event["ChangeFailed"] != float64(1) ||
			event["Action"] != failedAction || event["FunctionName"] != "foundry-prod-controller" {
			t.Errorf("unexpected %s failure metric: %s", failedAction, line)
		}
	}
	wantCount := 0
	if failedAction != "" {
		wantCount = 1
	}
	if count != wantCount {
		t.Errorf("got %d embedded metrics, want %d: %s", count, wantCount, logs)
	}
}

// A stopped host is started, and the answer says it is starting, with the
// checks only a running host gets not taken.
func TestStartStartsAStoppedHost(t *testing.T) {
	change := &changer{}
	h, logs := changeServer(fixed(report("stopped", "not_checked", "not_checked", hourAgo)), change)
	a := decodeStatus(t, post(h, "/server/start", ""), http.StatusAccepted)
	checkChangeMetric(t, logs, "")
	want := map[string]string{"host": "pending", "agent": "not_checked", "foundry": "not_checked", "stop": "not_checked"}
	if a.State != Starting || a.StartedAt != nil || a.CheckedAt != "2026-10-13T18:03:14Z" || !reflect.DeepEqual(a.Checks, want) {
		t.Fatalf("%+v", a)
	}
	if starts, stops := change.counts(); starts != 1 || stops != 0 {
		t.Fatalf("starts=%d stops=%d", starts, stops)
	}
	if !strings.Contains(logs.String(), `"msg":"start","outcome":"started","caller":"local"`) {
		t.Errorf("logs %s", logs)
	}

	// EC2 may report it running by the time it answers; it is still starting
	// until the next status says otherwise.
	change = &changer{startState: "running"}
	h, _ = changeServer(fixed(report("stopped", "not_checked", "not_checked", hourAgo)), change)
	if a := decodeStatus(t, post(h, "/server/start", ""), http.StatusAccepted); a.State != Starting || a.Checks["host"] != "running" {
		t.Fatalf("%+v", a)
	}

	// A stop only counts while the host runs. A stopped host starts whatever
	// stop is recorded on it, including one whose record can't be read, as
	// when Systems Manager no longer keeps it after a month.
	for _, stop := range []string{"unknown", "failed", "succeeded"} {
		change = &changer{}
		h, _ = changeServer(fixed(withStop(report("stopped", "not_checked", "not_checked", hourAgo), stop, recently)), change)
		if a := decodeStatus(t, post(h, "/server/start", ""), http.StatusAccepted); a.State != Starting {
			t.Fatalf("stop %s: %+v", stop, a)
		}
		if starts, _ := change.counts(); starts != 1 {
			t.Fatalf("stop %s: starts=%d", stop, starts)
		}
	}
}

// When another start, such as the other site environment's, gets to the host
// between the observation and this start, there is nothing left to start: the
// answer is 200 with the host starting, and the log says so rather than that
// this request started it.
func TestStartAfterAnotherStart(t *testing.T) {
	for _, current := range []string{"pending", "running"} {
		change := &changer{startState: current, startErr: control.ErrStartedElsewhere}
		h, logs := changeServer(fixed(report("stopped", "not_checked", "not_checked", hourAgo)), change)
		a := decodeStatus(t, post(h, "/server/start", ""), http.StatusOK)
		checkChangeMetric(t, logs, "")
		if a.State != Starting || a.Checks["host"] != current || a.StartedAt != nil {
			t.Fatalf("%s: %+v", current, a)
		}
		if !strings.Contains(logs.String(), `"msg":"start","outcome":"started_elsewhere","caller":"local"`) || strings.Contains(logs.String(), `"outcome":"started"`) {
			t.Errorf("%s: logs %s", current, logs)
		}
	}
}

// A host that is starting or running is left as it is; one stopping, or with
// a stop under way, can't be started yet.
func TestStartLeavesOtherHostsAlone(t *testing.T) {
	for _, test := range []struct {
		name   string
		report status.Report
		code   int
		answer string
	}{
		{"pending", report("pending", "not_checked", "not_checked", recently), http.StatusOK, Starting},
		{"ready", readyHost, http.StatusOK, Ready},
		{"booting", report("running", "online", "unreachable", recently), http.StatusOK, Starting},
		{"unresponsive", report("running", "online", "unreachable", hourAgo), http.StatusOK, Unresponsive},
		{"stop failed", withStop(readyHost, "failed", recently), http.StatusOK, Ready},
		{"stop succeeded long ago", withStop(report("running", "online", "unreachable", hourAgo), "succeeded", longAgo), http.StatusOK, Unresponsive},
		{"stopping", report("stopping", "not_checked", "not_checked", hourAgo), http.StatusConflict, "stopping"},
		{"shutting down", report("shutting-down", "not_checked", "not_checked", hourAgo), http.StatusConflict, "stopping"},
		{"stop under way", withStop(readyHost, "in_progress", recently), http.StatusConflict, "stopping"},
		{"stop about to power off", withStop(report("running", "online", "unreachable", hourAgo), "succeeded", recently), http.StatusConflict, "stopping"},
		{"stop unreadable", withStop(readyHost, "unknown", time.Time{}), http.StatusServiceUnavailable, "status_unknown"},
		{"terminated", report("terminated", "not_checked", "not_checked", hourAgo), http.StatusNotFound, "no_server"},
		{"not found", report("not_found", "not_checked", "not_checked", time.Time{}), http.StatusNotFound, "no_server"},
		{"EC2 unreadable", report("unknown", "not_checked", "not_checked", time.Time{}), http.StatusServiceUnavailable, "status_unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			change := &changer{}
			h, logs := changeServer(fixed(test.report), change)
			recorder := post(h, "/server/start", "")
			checkChangeMetric(t, logs, "")
			if test.code == http.StatusOK {
				if a := decodeStatus(t, recorder, test.code); a.State != test.answer {
					t.Fatalf("state %q, want %q", a.State, test.answer)
				}
			} else {
				checkCode(t, recorder, test.code, test.answer)
			}
			if starts, stops := change.counts(); starts != 0 || stops != 0 {
				t.Fatalf("starts=%d stops=%d", starts, stops)
			}
		})
	}
}

// EC2 refusing because the host is not stopped yet is a 409; anything else
// is reported without its detail, which goes to the log.
func TestStartFailures(t *testing.T) {
	stopped := fixed(report("stopped", "not_checked", "not_checked", hourAgo))
	h, logs := changeServer(stopped, &changer{startState: "stopping", startErr: control.ErrNotStopped})
	checkCode(t, post(h, "/server/start", ""), http.StatusConflict, "stopping")
	checkChangeMetric(t, logs, "")
	if !strings.Contains(logs.String(), `"level":"INFO","msg":"start","outcome":"refused_stopping"`) || !strings.Contains(logs.String(), `"now":"stopping"`) {
		t.Errorf("logs %s", logs)
	}

	// A second look that couldn't read the host still refuses, and the line
	// is a warning that says why.
	looked := fmt.Errorf("%w; looking at the host again: %w", control.ErrNotStopped, errors.New("access denied"))
	h, logs = changeServer(stopped, &changer{startState: "", startErr: looked})
	checkCode(t, post(h, "/server/start", ""), http.StatusConflict, "stopping")
	checkChangeMetric(t, logs, "")
	if !strings.Contains(logs.String(), `"level":"WARN","msg":"start","outcome":"refused_stopping"`) || !strings.Contains(logs.String(), "access denied") {
		t.Errorf("logs %s", logs)
	}

	h, logs = changeServer(stopped, &changer{startErr: errors.New("sensitive provider detail")})
	checkCode(t, post(h, "/server/start", ""), http.StatusServiceUnavailable, "start_failed")
	checkChangeMetric(t, logs, "start")
	if !strings.Contains(logs.String(), `"level":"ERROR","msg":"start","outcome":"failed"`) || !strings.Contains(logs.String(), "sensitive provider detail") {
		t.Errorf("logs %s", logs)
	}
}

// A stop needs the Member's word that nobody is playing, and nothing is
// observed or sent without it.
func TestStopNeedsTheConfirmation(t *testing.T) {
	for _, body := range []string{
		"",
		"{}",
		`{"nobody_playing":false}`,
		`{"nobody_playing":"true"}`,
		`{"nobody_playing":1}`,
		`{"nobody_playing":null}`,
		`[{"nobody_playing":true}]`,
		`{"nobody_playing":true}{"nobody_playing":true}`,
		`{"nobody_playing":true} trailing`,
		`{"nobody_playing":true,"pad":"` + strings.Repeat("x", maxConfirmation) + `"}`,
		"nobody_playing=true",
	} {
		change := &changer{}
		h, logs := changeServer(refuse(t), change)
		checkCode(t, post(h, "/server/stop", body), http.StatusBadRequest, "confirmation_required")
		checkChangeMetric(t, logs, "")
		if _, stops := change.counts(); stops != 0 {
			t.Fatalf("%q: stopped", body)
		}
		if !strings.Contains(logs.String(), `"level":"INFO","msg":"stop","outcome":"confirmation_required","caller":"local"`) {
			t.Fatalf("%q: logs %s", body, logs)
		}
	}
	change := &changer{}
	h, _ := changeServer(fixed(readyHost), change)
	decodeStatus(t, post(h, "/server/stop", ` {"nobody_playing": true, "note": "ignored"} `+"\n"), http.StatusAccepted)
	if _, stops := change.counts(); stops != 1 {
		t.Fatalf("stops=%d", stops)
	}
}

func TestUsersAndWorldDoNotChangeStartOrStop(t *testing.T) {
	zero, busy := uint64(0), uint64(876543210123)
	for _, users := range []*uint64{&zero, &busy, nil} {
		r := readyHost
		r.Host.Users = users
		if users == nil {
			r.Host.NoWorld = true
		} else {
			r.Host.World = "test-world"
		}
		change := &changer{}
		h, logs := changeServer(fixed(r), change)
		start := post(h, "/server/start", "")
		decodeStatus(t, start, http.StatusOK)
		checkCode(t, post(h, "/server/stop", "{}"), http.StatusBadRequest, "confirmation_required")
		stop := post(h, "/server/stop", confirmation)
		decodeStatus(t, stop, http.StatusAccepted)
		if starts, stops := change.counts(); starts != 0 || stops != 1 {
			t.Fatalf("starts=%d stops=%d", starts, stops)
		}
		for _, output := range []string{start.Body.String(), stop.Body.String(), logs.String()} {
			for _, private := range []string{"users", "876543210123", "world"} {
				if strings.Contains(output, private) {
					t.Errorf("%q exposed: %s", private, output)
				}
			}
		}
	}
}

// A running host is sent the stop, and the answer says it is stopping.
func TestStopStopsARunningHost(t *testing.T) {
	for _, test := range []struct {
		name   string
		report status.Report
	}{
		{"ready", readyHost},
		{"booting", report("running", "online", "unreachable", recently)},
		{"unresponsive", report("running", "offline", "unreachable", hourAgo)},
		{"after a failed stop", withStop(readyHost, "failed", recently)},
		{"a stop that never powered off", withStop(report("running", "online", "unreachable", hourAgo), "succeeded", longAgo)},
	} {
		t.Run(test.name, func(t *testing.T) {
			change := &changer{}
			h, logs := changeServer(fixed(test.report), change)
			a := decodeStatus(t, post(h, "/server/stop", confirmation), http.StatusAccepted)
			checkChangeMetric(t, logs, "")
			if a.State != Stopping || a.Checks["stop"] != "in_progress" || a.Checks["host"] != "running" || a.CheckedAt != "2026-10-13T18:03:14Z" {
				t.Fatalf("%+v", a)
			}
			if starts, stops := change.counts(); starts != 0 || stops != 1 {
				t.Fatalf("starts=%d stops=%d", starts, stops)
			}
			if !strings.Contains(logs.String(), `"msg":"stop","outcome":"sent","caller":"local"`) || !strings.Contains(logs.String(), `"command_id":"0b1c2d3e-0000-4000-8000-000000000001"`) {
				t.Errorf("logs %s", logs)
			}
		})
	}
}

// A host already stopped or stopping, or with a stop under way, is left as it
// is; one still starting is refused; and with the stops unreadable nothing is
// sent, so two stops never overlap. Nor is a stop sent that the status
// couldn't follow, for want of a start time.
func TestStopLeavesOtherHostsAlone(t *testing.T) {
	for _, test := range []struct {
		name   string
		report status.Report
		code   int
		answer string
	}{
		{"stopped", report("stopped", "not_checked", "not_checked", hourAgo), http.StatusOK, Stopped},
		{"stopping", report("stopping", "not_checked", "not_checked", hourAgo), http.StatusOK, Stopping},
		{"shutting down", report("shutting-down", "not_checked", "not_checked", hourAgo), http.StatusOK, Stopping},
		{"stop under way", withStop(readyHost, "in_progress", recently), http.StatusOK, Stopping},
		{"stop about to power off", withStop(report("running", "online", "unreachable", hourAgo), "succeeded", recently), http.StatusOK, Stopping},
		{"pending", report("pending", "not_checked", "not_checked", recently), http.StatusConflict, "starting"},
		{"stops unreadable", withStop(readyHost, "unknown", time.Time{}), http.StatusServiceUnavailable, "status_unknown"},
		{"stop recorded without a start time", withStop(report("running", "online", "responding", time.Time{}), "not_checked", time.Time{}), http.StatusServiceUnavailable, "status_unknown"},
		{"no start time and no stop recorded", report("running", "online", "responding", time.Time{}), http.StatusServiceUnavailable, "status_unknown"},
		{"EC2 unreadable", report("unknown", "not_checked", "not_checked", time.Time{}), http.StatusServiceUnavailable, "status_unknown"},
		{"terminated", report("terminated", "not_checked", "not_checked", hourAgo), http.StatusNotFound, "no_server"},
	} {
		t.Run(test.name, func(t *testing.T) {
			change := &changer{}
			h, logs := changeServer(fixed(test.report), change)
			recorder := post(h, "/server/stop", confirmation)
			checkChangeMetric(t, logs, "")
			if test.code == http.StatusOK {
				if a := decodeStatus(t, recorder, test.code); a.State != test.answer {
					t.Fatalf("state %q, want %q", a.State, test.answer)
				}
			} else {
				checkCode(t, recorder, test.code, test.answer)
			}
			if starts, stops := change.counts(); starts != 0 || stops != 0 {
				t.Fatalf("starts=%d stops=%d", starts, stops)
			}
		})
	}
}

// No connected agent to send the stop to is a 409; anything else is reported
// without its detail.
func TestStopFailures(t *testing.T) {
	h, logs := changeServer(fixed(readyHost), &changer{stopErr: control.ErrAgentOffline})
	checkCode(t, post(h, "/server/stop", confirmation), http.StatusConflict, "agent_offline")
	checkChangeMetric(t, logs, "")

	h, logs = changeServer(fixed(readyHost), &changer{stopErr: errors.New("sensitive provider detail")})
	recorder := post(h, "/server/stop", confirmation)
	checkCode(t, recorder, http.StatusServiceUnavailable, "stop_failed")
	checkChangeMetric(t, logs, "stop")
	if !strings.Contains(logs.String(), `"level":"ERROR","msg":"stop","outcome":"failed"`) {
		t.Errorf("logs %s", logs)
	}
}

// A stop that was sent but could not be recorded on the host is still under
// way: the answer says so, and the log says the status can't follow it.
func TestAStopNotRecordedIsStillSent(t *testing.T) {
	h, logs := changeServer(fixed(readyHost), &changer{stopErr: fmt.Errorf("%w: %w", control.ErrStopNotRecorded, errors.New("tagging refused"))})
	a := decodeStatus(t, post(h, "/server/stop", confirmation), http.StatusAccepted)
	checkChangeMetric(t, logs, "stop")
	if a.State != Stopping || a.Checks["stop"] != "in_progress" {
		t.Fatalf("%+v", a)
	}
	if !strings.Contains(logs.String(), `"level":"ERROR","msg":"stop","outcome":"sent_not_recorded"`) ||
		!strings.Contains(logs.String(), `"command_id":"0b1c2d3e-0000-4000-8000-000000000001"`) ||
		strings.Contains(logs.String(), `"outcome":"sent",`) {
		t.Errorf("logs %s", logs)
	}
}

// A change fits inside the site's 7 seconds: the observation gets at most 4,
// and the whole change at most 6.
func TestChangesAreBounded(t *testing.T) {
	var observed time.Duration
	observer := observeFunc(func(ctx context.Context) status.Report {
		deadline, _ := ctx.Deadline()
		observed = time.Until(deadline)
		return report("stopped", "not_checked", "not_checked", hourAgo)
	})
	change := &changer{}
	h, _ := changeServer(observer, change)
	post(h, "/server/start", "")
	if observed > changeObserveTimeout || observed < changeObserveTimeout-time.Second {
		t.Fatalf("observation had %v", observed)
	}
	if len(change.deadlines) != 1 || change.deadlines[0] > ChangeTimeout || change.deadlines[0] < ChangeTimeout-time.Second {
		t.Fatalf("change had %v", change.deadlines)
	}
}

func TestLambdaChanges(t *testing.T) {
	stopped := fixed(report("stopped", "not_checked", "not_checked", hourAgo))
	for _, test := range []struct {
		path, body    string
		observer      Observer
		code          int
		want          string
		starts, stops int
	}{
		{"/server/start", "ignored", stopped, http.StatusAccepted, `"state":"starting"`, 1, 0},
		{"/server/stop", confirmation, fixed(readyHost), http.StatusAccepted, `"state":"stopping"`, 0, 1},
		{"/server/stop", "{}", refuse(t), http.StatusBadRequest, `"code":"confirmation_required"`, 0, 0},
	} {
		for _, encoded := range []bool{false, true} {
			t.Run(fmt.Sprintf("POST %s/%d/base64=%t", test.path, test.code, encoded), func(t *testing.T) {
				change := &changer{}
				h, _ := changeServer(test.observer, change)
				event := functionURLRequest(http.MethodPost, test.path, test.body)
				if encoded {
					event.IsBase64Encoded = true
					event.Body = base64.StdEncoding.EncodeToString([]byte(test.body))
				}
				response, err := lambdaurl.Wrap(h)(context.Background(), event)
				if err != nil {
					t.Fatal(err)
				}
				checkLambdaResponse(t, response, test.code, test.want)
				if starts, stops := change.counts(); starts != test.starts || stops != test.stops {
					t.Errorf("starts=%d stops=%d, want %d and %d", starts, stops, test.starts, test.stops)
				}
			})
		}
	}
}

func TestLambdaRejectsInvalidBase64BeforeHandling(t *testing.T) {
	h, logs := newServer(refuse(t))
	event := functionURLRequest(http.MethodPost, "/server/stop", base64.StdEncoding.EncodeToString([]byte(confirmation))+"!")
	event.IsBase64Encoded = true
	if _, err := lambdaurl.Wrap(h)(context.Background(), event); err == nil || logs.Len() != 0 {
		t.Errorf("invalid base64 reached the controller or returned no error: err=%v logs=%s", err, logs)
	}
}

// Who asked is the caller AWS verified. The Member the site names is logged
// only when that caller is the site's own role, and only as a plain address.
func TestWhoAskedIsLogged(t *testing.T) {
	event := func(caller, member string) events.LambdaFunctionURLRequest {
		e := functionURLRequest(http.MethodPost, "/server/stop", confirmation)
		if member != "" {
			e.Headers["x-lobby-member"] = member
		}
		if caller != "" {
			e.RequestContext.Authorizer = &events.LambdaFunctionURLRequestContextAuthorizerDescription{
				IAM: &events.LambdaFunctionURLRequestContextAuthorizerIAMDescription{UserARN: caller},
			}
		}
		return e
	}
	for _, test := range []struct {
		name, caller, member string
		want, never          []string
	}{
		{"the site", siteSession + "1760400000000", "member@example.com",
			[]string{`"caller":"` + siteSession + `1760400000000"`, `"member":"member@example.com"`}, nil},
		{"the site with repeated headers", siteSession + "1", "member@example.com, another@example.com",
			[]string{`"member":"member@example.com"`}, []string{"another@example.com"}},
		{"the site with a strange header", siteSession + "1", "two@at@example.com",
			[]string{`"member":"unreadable"`}, []string{"two@at"}},
		{"the site without a Member", siteSession + "1", "",
			[]string{`"member":"unreadable"`}, nil},
		{"an operator", "arn:aws:sts::123456789012:assumed-role/WorkloadsAdmin/craig", "member@example.com",
			[]string{`"caller":"arn:aws:sts::123456789012:assumed-role/WorkloadsAdmin/craig"`}, []string{"member@example.com", `"member"`}},
		{"another environment's site", "arn:aws:sts::123456789012:assumed-role/site-prod-server/1", "member@example.com",
			nil, []string{"member@example.com"}},
		{"a look-alike role", "arn:aws:sts::123456789012:assumed-role/site-dev-server-copy/1", "member@example.com",
			nil, []string{"member@example.com"}},
		{"unsigned", "", "member@example.com",
			[]string{`"caller":"local"`}, []string{"member@example.com"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, logs := changeServer(fixed(readyHost), &changer{})
			response, err := lambdaurl.Wrap(h)(context.Background(), event(test.caller, test.member))
			if err != nil || response.StatusCode != http.StatusAccepted {
				t.Fatalf("%v %d %s", err, response.StatusCode, response.Body)
			}
			for _, want := range test.want {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("logs lack %s: %s", want, logs)
				}
			}
			for _, never := range test.never {
				if strings.Contains(logs.String(), never) {
					t.Errorf("logs carry %s: %s", never, logs)
				}
			}
		})
	}

	// A status read never logs who asked.
	h, logs := changeServer(fixed(readyHost), &changer{})
	read := event(siteSession+"1", "member@example.com")
	read.RawPath, read.RequestContext.HTTP.Method, read.RequestContext.HTTP.Path = "/server", http.MethodGet, "/server"
	if _, err := lambdaurl.Wrap(h)(context.Background(), read); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "member@example.com") || strings.Contains(logs.String(), siteSession) {
		t.Errorf("a read logged who asked: %s", logs)
	}
}

func changeRequest(path, caller, member string) events.LambdaFunctionURLRequest {
	event := statusRequest(path, caller)
	event.RequestContext.HTTP.Method, event.Body = http.MethodPost, confirmation
	if member != "" {
		event.Headers["x-lobby-member"] = member
	}
	return event
}

func TestAStopRecordsWhatSentIt(t *testing.T) {
	const operator = "arn:aws:sts::123456789012:assumed-role/Operator/test-session"
	for _, test := range []struct {
		name, site, caller, member string
		want                       string
	}{
		{"the site", siteSession, siteSession + "1760400000000", "member@example.com", "lobby"},
		{"the site without a Member", siteSession, siteSession + "1760400000000", "", "lobby"},
		{"the site with a strange header", siteSession, siteSession + "1760400000000", "two@at@example.com", "lobby"},
		{"an operator", siteSession, operator, "member@example.com", ""},
		{"another environment's site", siteSession, "arn:aws:sts::123456789012:assumed-role/site-prod-server/1760400000000", "member@example.com", ""},
		{"a look-alike role", siteSession, "arn:aws:sts::123456789012:assumed-role/site-dev-server-copy/1760400000000", "member@example.com", ""},
		{"no role session name", siteSession, siteSession, "member@example.com", ""},
		{"a malformed role session name", siteSession, siteSession + "wrong/path", "member@example.com", ""},
		{"unsigned", siteSession, "", "member@example.com", ""},
		{"no configured site", "", siteSession + "1760400000000", "member@example.com", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newAWSHost(t)
			f.handler.SiteSession = test.site
			f.tags["foundry:stop-command"], f.tags["foundry:stop-requested"], f.tags["foundry:stop-by"] = "0b1c2d3e-0000-4000-8000-000000000099", "2026-12-23T04:00:00Z", "idle"
			if test.want == "" {
				f.tags["foundry:stop-by"] = "lobby"
			}
			response, err := lambdaurl.Wrap(f.handler.Router())(t.Context(), changeRequest("/server/stop", test.caller, test.member))
			if err != nil {
				t.Fatal(err)
			}
			checkLambdaResponse(t, response, http.StatusAccepted, `"state":"stopping"`)
			want := map[string]string{"foundry:stop-command": f.stopID(), "foundry:stop-requested": "2026-12-24T02:20:00Z", "foundry:stop-by": test.want}
			if !maps.Equal(f.tags, want) {
				t.Errorf("the host's tags are %q, want %q", f.tags, want)
			}

			f.state, f.handler.SiteSession = "stopped", siteSession
			lastRun := `{"started_at":"2026-12-24T02:00:00Z","stop_requested_at":"2026-12-24T02:20:00Z"}`
			if test.want != "" {
				lastRun = strings.TrimSuffix(lastRun, "}") + `,"stopped_by":"` + test.want + `"}`
			}
			if got := string(f.ask("/admin/server")["last_run"]); got != lastRun {
				t.Errorf("last_run %s, want %s", got, lastRun)
			}
		})
	}
}

func TestAStopNotRecordedKeepsTheEarlierRecord(t *testing.T) {
	for _, test := range []struct{ name, requested, lastRun string }{
		{"from an earlier run", "2026-12-23T04:00:00Z", `{"started_at":"2026-12-24T02:00:00Z"}`},
		{"from this run", "2026-12-24T02:05:00Z", `{"started_at":"2026-12-24T02:00:00Z","stop_requested_at":"2026-12-24T02:05:00Z","stopped_by":"idle"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newAWSHost(t)
			f.stop = ssmtypes.CommandInvocationStatusFailed
			f.tags["foundry:stop-command"], f.tags["foundry:stop-requested"], f.tags["foundry:stop-by"] = f.stopID(), test.requested, "idle"
			before := maps.Clone(f.tags)
			f.tagErr = &smithy.GenericAPIError{Code: "UnauthorizedOperation"}
			response, err := lambdaurl.Wrap(f.handler.Router())(t.Context(), changeRequest("/server/stop", siteSession+"site", "member@example.com"))
			if err != nil {
				t.Fatal(err)
			}
			checkLambdaResponse(t, response, http.StatusAccepted, `"state":"stopping"`)
			f.wantStops(1)
			if lines := f.lines("stop"); len(lines) != 1 || lines[0]["outcome"] != "sent_not_recorded" || lines[0]["ChangeFailed"] != float64(1) {
				t.Errorf("change log %v", lines)
			}
			if !maps.Equal(f.tags, before) {
				t.Errorf("the host's tags are %q, want %q", f.tags, before)
			}
			f.state = "stopped"
			if got := string(f.ask("/admin/server")["last_run"]); got != test.lastRun {
				t.Errorf("last_run %s, want %s", got, test.lastRun)
			}
		})
	}
}

func TestChangesNeverAnswerLastRun(t *testing.T) {
	stopped := report("stopped", "not_checked", "not_checked", hourAgo)
	stopped.Host.StopRequested, stopped.Host.StopBy = recently.Format(time.RFC3339), "lobby"
	running := readyHost
	running.Host.StopRequested, running.Host.StopBy = stopped.Host.StopRequested, "lobby"
	for _, test := range []struct {
		name, path string
		report     status.Report
		change     *changer
		code       int
	}{
		{"start", "/server/start", stopped, &changer{}, http.StatusAccepted},
		{"started elsewhere", "/server/start", stopped, &changer{startErr: control.ErrStartedElsewhere}, http.StatusOK},
		{"nothing to start", "/server/start", running, &changer{}, http.StatusOK},
		{"stop", "/server/stop", running, &changer{}, http.StatusAccepted},
		{"nothing to stop", "/server/stop", stopped, &changer{}, http.StatusOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, _ := changeServer(fixed(test.report), test.change)
			response, err := lambdaurl.Wrap(h)(t.Context(), changeRequest(test.path, siteSession+"site", "member@example.com"))
			if err != nil {
				t.Fatal(err)
			}
			checkLambdaResponse(t, response, test.code, `"state":`)
			if strings.Contains(response.Body, "last_run") {
				t.Errorf("answered %s", response.Body)
			}
		})
	}
	h, _ := changeServer(fixed(stopped), &changer{})
	response, err := lambdaurl.Wrap(h)(t.Context(), statusRequest("/admin/server", siteSession+"site"))
	if err != nil {
		t.Fatal(err)
	}
	checkLambdaResponse(t, response, http.StatusOK, `"last_run":{"started_at":"2026-10-13T17:03:12Z","stop_requested_at":"2026-10-13T18:01:12Z","stopped_by":"lobby"}`)
}

func TestSiteSession(t *testing.T) {
	for role, want := range map[string]string{
		"": "",
		"arn:aws:iam::123456789012:role/site-dev-server":               "arn:aws:sts::123456789012:assumed-role/site-dev-server/",
		"arn:aws:iam::123456789012:role/service/site-prod-server":      "arn:aws:sts::123456789012:assumed-role/site-prod-server/",
		"arn:aws:iam::123456789012:role/a/b/site-dev-server@x.y=z,1+2": "arn:aws:sts::123456789012:assumed-role/site-dev-server@x.y=z,1+2/",
	} {
		if got, err := SiteSession(role); err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", role, got, err, want)
		}
	}
	for _, role := range []string{
		"site-dev-server",
		"arn:aws:iam::123456789012:user/site-dev-server",
		"arn:aws:iam::12345678901:role/site-dev-server",
		"arn:aws:iam::123456789012:role/",
		"arn:aws:sts::123456789012:assumed-role/site-dev-server/1",
		"arn:aws:iam::123456789012:role/site dev",
	} {
		if got, err := SiteSession(role); err == nil {
			t.Errorf("%q accepted as %q", role, got)
		}
	}
}
