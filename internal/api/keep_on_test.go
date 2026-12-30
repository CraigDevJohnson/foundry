package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/aws"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/smithy-go"

	"github.com/CraigDevJohnson/foundry/internal/lambdaurl"
	"github.com/CraigDevJohnson/foundry/internal/status"
)

const keepOnMember = "member@example.com"

func keepOnHost(t *testing.T) *awsHost {
	f := newAWSHost(t)
	f.tags["foundry:idle-since"] = "2026-12-24T04:40:00Z"
	f.clock, f.lookTakes = time.Date(2026, 12, 24, 5, 0, 0, 900_000_000, time.UTC), 3*time.Second
	return f
}

func (f *awsHost) keepOn(caller string) events.LambdaFunctionURLResponse {
	f.t.Helper()
	request := changeRequest("/server/keep-on", caller, keepOnMember)
	request.Body = "ignored"
	response, err := lambdaurl.Wrap(f.handler.Router())(f.t.Context(), request)
	if err != nil {
		f.t.Fatal(err)
	}
	return response
}

func (f *awsHost) wantKeepOnLogged(level, outcome string) {
	f.t.Helper()
	lines := f.lines("keep_on")
	if len(lines) != 1 || lines[0]["level"] != level || lines[0]["outcome"] != outcome ||
		lines[0]["caller"] != siteSession+"site" || lines[0]["member"] != keepOnMember {
		f.t.Errorf("keep_on log %v, want one %s with outcome %s", lines, level, outcome)
	}
	if logs := f.logs.String(); strings.Count(logs, keepOnMember) != 1 || strings.Contains(logs, "users") || strings.Contains(logs, "world") {
		f.t.Errorf("logs %s", logs)
	}
}

func TestKeepOnRestartsTheIdleHour(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*awsHost)
	}{
		{"idle for 20 minutes", func(*awsHost) {}},
		{"idle for 61 minutes", func(f *awsHost) { f.tags["foundry:idle-since"] = "2026-12-24T03:59:00Z" }},
		{"no world open", func(f *awsHost) { f.users, f.noWorld = nil, true }},
		{"license screen", func(f *awsHost) { f.users, f.page = nil, licenseScreen }},
		{"a visit since the timer started", func(f *awsHost) { f.lastBusy = f.clock.Add(-5 * time.Minute) }},
		{"after a failed stop", func(f *awsHost) {
			f.tags["foundry:idle-since"] = "2026-12-24T02:20:00Z"
			f.recordStop(ssmtypes.CommandInvocationStatusFailed)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := keepOnHost(t)
			test.change(f)
			response := f.keepOn(siteSession + "site")
			checkLambdaResponse(t, response, http.StatusOK, `"idle_stop_at":"2026-12-24T06:00:00Z"`)
			if f.looks != 1 || len(f.writes) != 1 || len(f.writes[0].Tags) != 1 || f.tags["foundry:idle-since"] != "2026-12-24T05:00:00Z" {
				t.Fatalf("%d looks and %d tag writes left %v", f.looks, len(f.writes), f.tags)
			}
			f.wantKeepOnLogged("INFO", "kept_on")
			checkChangeMetric(t, &f.logs, "")

			var answered map[string]json.RawMessage
			if err := json.Unmarshal([]byte(response.Body), &answered); err != nil {
				t.Fatal(err)
			}
			read := f.ask("/admin/server")
			delete(answered, "checked_at")
			delete(read, "checked_at")
			if !reflect.DeepEqual(answered, read) {
				t.Errorf("answered %s, and the next admin read %s", answered, read)
			}
			if player := f.ask("/server"); player["idle_stop_at"] != nil {
				t.Errorf("the player route answered idle_stop_at %s", player["idle_stop_at"])
			}

			f.check(0)
			f.checkFor(55 * time.Minute)
			f.wantStops(0)
			if len(f.writes) != 1 {
				t.Errorf("the checks wrote the timer again: %v", f.tags)
			}
			f.check(5 * time.Minute)
			f.wantStops(1)
		})
	}
}

func TestOnlyKeepOnDisablesReadRetries(t *testing.T) {
	f := keepOnHost(t)
	f.recordStop(ssmtypes.CommandInvocationStatusInProgress)
	checkLambdaResponse(t, f.keepOn(siteSession+"site"), http.StatusConflict, `{"code":"not_idle"}`)
	if f.attempts != (readAttempts{host: 1, agent: 1, stop: 1}) {
		t.Errorf("keep-on read attempts %+v", f.attempts)
	}
	f.check(0)
	if f.attempts != (readAttempts{host: 2, agent: 2, stop: 2}) {
		t.Errorf("idle check read attempts %+v", f.attempts)
	}
}

func TestASecondKeepOnCountsFromItself(t *testing.T) {
	f := keepOnHost(t)
	checkLambdaResponse(t, f.keepOn(siteSession+"site"), http.StatusOK, `"idle_stop_at":"2026-12-24T06:00:00Z"`)
	f.clock = f.clock.Add(4 * time.Second)
	checkLambdaResponse(t, f.keepOn(siteSession+"site"), http.StatusOK, `"idle_stop_at":"2026-12-24T06:00:07Z"`)
	if len(f.writes) != 2 || f.tags["foundry:idle-since"] != "2026-12-24T05:00:07Z" {
		t.Errorf("%d tag writes left %v", len(f.writes), f.tags)
	}
}

func TestKeepOnWritesNothingWithoutAnIdleStop(t *testing.T) {
	for _, test := range []struct {
		name    string
		change  func(*awsHost)
		status  int
		code    string
		outcome string
		level   string
	}{
		{"stopped", func(f *awsHost) { f.state = "stopped" }, 409, "not_idle", "refused_not_idle", "INFO"},
		{"starting", func(f *awsHost) { f.state = "pending" }, 409, "not_idle", "refused_not_idle", "INFO"},
		{"stopping", func(f *awsHost) { f.state = "stopping" }, 409, "not_idle", "refused_not_idle", "INFO"},
		{"stop under way", func(f *awsHost) { f.recordStop(ssmtypes.CommandInvocationStatusInProgress) }, 409, "not_idle", "refused_not_idle", "INFO"},
		{"powering off", func(f *awsHost) {
			f.recordStop(ssmtypes.CommandInvocationStatusSuccess)
			f.tags["foundry:stop-requested"] = "2026-12-24T04:55:00Z"
		}, 409, "not_idle", "refused_not_idle", "INFO"},
		{"somebody connected", func(f *awsHost) { f.users = aws.Uint64(1) }, 409, "not_idle", "refused_not_idle", "INFO"},
		{"no timer yet", func(f *awsHost) { delete(f.tags, "foundry:idle-since") }, 409, "not_idle", "refused_not_idle", "INFO"},
		{"timer ended", func(f *awsHost) { f.tags["foundry:idle-since"] = "" }, 409, "not_idle", "refused_not_idle", "INFO"},
		{"timer from an earlier start", func(f *awsHost) { f.launched = f.clock.Add(-15 * time.Minute) }, 409, "not_idle", "refused_not_idle", "INFO"},
		{"no fresh count", func(f *awsHost) { f.users = nil }, 409, "not_idle", "refused_not_idle", "INFO"},
		{"terminated", func(f *awsHost) { f.state = "terminated" }, 404, "no_server", "no_server", "INFO"},
		{"missing", func(f *awsHost) { f.describeErr = &smithy.GenericAPIError{Code: "InvalidInstanceID.NotFound"} }, 404, "no_server", "no_server", "INFO"},
		{"host unreadable", func(f *awsHost) { f.describeErr = &smithy.GenericAPIError{Code: "UnauthorizedOperation"} }, 503, "status_unknown", "status_unknown", "WARN"},
		{"stop unreadable", func(f *awsHost) { f.recordStop("Unheard-of") }, 503, "status_unknown", "status_unknown", "WARN"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := keepOnHost(t)
			test.change(f)
			response := f.keepOn(siteSession + "site")
			checkLambdaResponse(t, response, test.status, "")
			if response.Body != `{"code":"`+test.code+`"}`+"\n" {
				t.Errorf("answered %s", response.Body)
			}
			if f.looks != 1 || len(f.writes) != 0 || len(f.stops) != 0 {
				t.Errorf("%d looks, %d tag writes and %d stops", f.looks, len(f.writes), len(f.stops))
			}
			f.wantKeepOnLogged(test.level, test.outcome)
			checkChangeMetric(t, &f.logs, "")
		})
	}
}

func TestAKeepOnThatCannotBeWrittenIsAFailedChange(t *testing.T) {
	f := newAWSHost(t)
	f.launched, f.clock = hourAgo, answeredAt
	timer := recently.Format(time.RFC3339)
	f.tags["foundry:idle-since"] = timer
	f.tagErr = &smithy.GenericAPIError{Code: "UnauthorizedOperation", Message: "sensitive provider detail"}
	response := f.keepOn(siteSession + "site")
	checkLambdaResponse(t, response, http.StatusServiceUnavailable, "")
	if response.Body != `{"code":"keep_on_failed"}`+"\n" {
		t.Errorf("answered %s", response.Body)
	}
	if len(f.writes) != 1 || f.tags["foundry:idle-since"] != timer {
		t.Errorf("%d tag writes left %v", len(f.writes), f.tags)
	}
	f.wantKeepOnLogged("ERROR", "failed")
	if !strings.Contains(f.logs.String(), "sensitive provider detail") {
		t.Errorf("the log leaves the error out: %s", &f.logs)
	}
	checkChangeMetric(t, &f.logs, "keep_on")
}

func TestOnlyTheSiteKeepsTheHostOn(t *testing.T) {
	refused := func(f *awsHost, response events.LambdaFunctionURLResponse) {
		t.Helper()
		checkLambdaResponse(t, response, http.StatusNotFound, `{"code":"not_found"}`)
		if f.looks != 0 || len(f.writes) != 0 {
			t.Errorf("%d looks and %d tag writes", f.looks, len(f.writes))
		}
		if logs := f.logs.String(); strings.Contains(logs, keepOnMember) || strings.Contains(logs, "arn:aws:") || len(f.lines("keep_on")) != 0 {
			t.Errorf("a refused caller was logged: %s", logs)
		}
	}
	for _, caller := range notTheSite {
		f := keepOnHost(t)
		refused(f, f.keepOn(caller))
	}
	f := keepOnHost(t)
	f.handler.SiteSession = ""
	refused(f, f.keepOn(siteSession+"site"))

	f = keepOnHost(t)
	checkCode(t, post(f.handler.Router(), "/server/keep-on", ""), http.StatusNotFound, "not_found")
	if f.looks != 0 || len(f.writes) != 0 {
		t.Errorf("on the local port: %d looks and %d tag writes", f.looks, len(f.writes))
	}
}

func TestKeepOnIsBounded(t *testing.T) {
	idle := readyHost
	idle.Host.Users, idle.Host.IdleSince = aws.Uint64(0), recently
	change := &changer{}
	h, _ := changeServer(observeFunc(func(ctx context.Context) status.Report {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > changeObserveTimeout {
			t.Errorf("observation deadline %v", deadline)
		}
		return idle
	}), change)
	response, err := lambdaurl.Wrap(h)(t.Context(), changeRequest("/server/keep-on", siteSession+"site", keepOnMember))
	if err != nil {
		t.Fatal(err)
	}
	checkLambdaResponse(t, response, http.StatusOK, `"idle_stop_at":"2026-10-13T19:03:14Z"`)
	if len(change.deadlines) != 1 || change.deadlines[0] > ChangeTimeout {
		t.Errorf("tag write deadlines %v", change.deadlines)
	}
}
