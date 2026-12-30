package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/smithy-go"

	"github.com/CraigDevJohnson/foundry/internal/control"
	"github.com/CraigDevJohnson/foundry/internal/lambdaurl"
	"github.com/CraigDevJohnson/foundry/internal/status"
)

func page(state string, code int) status.HTTPSObservation {
	observation := status.Observation{State: state}
	if state == "unexpected_response" {
		observation.Reason = "unexpected_status"
	}
	return status.HTTPSObservation{Observation: observation, HTTPStatus: code}
}

func oversize(code int) status.HTTPSObservation {
	return status.HTTPSObservation{Observation: status.Observation{State: "unexpected_response", Reason: "response_too_large"}, HTTPStatus: code}
}

var (
	joinPage      = page("responding", 200)
	licenseScreen = page("unexpected_response", 302)
	foundryDown   = page("unexpected_response", 502)
	noAnswer      = page("unreachable", 0)
	oversizePage  = oversize(200)
	cutOffPage    = page("unknown", 302)
)

func TestIdleVerdicts(t *testing.T) {
	zero, one := aws.Uint64(0), aws.Uint64(1)
	for _, test := range []struct {
		name  string
		host  string
		stop  string
		users *uint64
		page  status.HTTPSObservation
		want  idleVerdict
	}{
		{"nobody connected", "running", "none", zero, joinPage, verdictIdle},
		{"nobody connected, page lost", "running", "none", zero, noAnswer, verdictIdle},
		{"license screen", "running", "none", nil, licenseScreen, verdictIdle},
		{"Foundry down behind nginx", "running", "none", nil, foundryDown, verdictIdle},
		{"after a failed stop", "running", "failed", nil, foundryDown, verdictIdle},
		{"connected", "running", "none", one, joinPage, verdictBusy},
		{"connected, page lost", "running", "none", one, licenseScreen, verdictBusy},
		{"connected, stop unreadable", "running", "unknown", one, joinPage, verdictBusy},
		{"count missing", "running", "none", nil, joinPage, verdictUnreadable},
		{"page unreachable", "running", "none", nil, noAnswer, verdictUnreadable},
		{"page too large", "running", "none", nil, oversizePage, verdictUnreadable},
		{"redirect too large", "running", "none", nil, oversize(302), verdictUnreadable},
		{"page cut off", "running", "none", nil, cutOffPage, verdictUnreadable},
		{"page without a status", "running", "none", nil, page("unexpected_response", 0), verdictUnreadable},
		{"stop unreadable", "running", "unknown", zero, joinPage, verdictUnreadable},
		{"stop not placed", "running", "not_checked", zero, joinPage, verdictUnreadable},
		{"host unreadable", "unknown", "not_checked", nil, status.HTTPSObservation{}, verdictUnreadable},
		{"stop sent", "running", "in_progress", zero, joinPage, verdictStopping},
		{"stop sent, connected", "running", "in_progress", one, joinPage, verdictStopping},
		{"powering off", "running", "succeeded", nil, foundryDown, verdictStopping},
		{"stopped", "stopped", "not_checked", nil, status.HTTPSObservation{}, verdictOff},
		{"pending", "pending", "not_checked", nil, status.HTTPSObservation{}, verdictOff},
		{"stopping", "stopping", "not_checked", nil, status.HTTPSObservation{}, verdictOff},
		{"terminated", "terminated", "not_checked", nil, status.HTTPSObservation{}, verdictOff},
		{"gone", "not_found", "not_checked", nil, status.HTTPSObservation{}, verdictOff},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := withStop(report(test.host, "online", "", hourAgo), test.stop, recently)
			r.Host.Users, r.HTTPS = test.users, test.page
			if got := classifyIdle(r); got != test.want {
				t.Errorf("%s, want %s", got, test.want)
			}
		})
	}
	// The host's sample found no world open. The sampler gives no count then,
	// and a count above zero still wins if one ever comes with it.
	for _, test := range []struct {
		name  string
		host  string
		stop  string
		users *uint64
		page  status.HTTPSObservation
		want  idleVerdict
	}{
		{"no world open", "running", "none", nil, joinPage, verdictIdle},
		{"no world open, page lost", "running", "none", nil, noAnswer, verdictIdle},
		{"no world open, stop unreadable", "running", "unknown", nil, joinPage, verdictUnreadable},
		{"no world open, stop sent", "running", "in_progress", nil, joinPage, verdictStopping},
		{"no world open, connected", "running", "none", one, joinPage, verdictBusy},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := withStop(report(test.host, "online", "", hourAgo), test.stop, recently)
			r.Host.Users, r.Host.NoWorld, r.HTTPS = test.users, true, test.page
			if got := classifyIdle(r); got != test.want {
				t.Errorf("%s, want %s", got, test.want)
			}
		})
	}
	r := report("running", "online", "", time.Time{})
	r.HTTPS = licenseScreen
	if got := classifyIdle(r); got != verdictUnreadable {
		t.Errorf("without a start time: %s", got)
	}
}

func TestIdleActions(t *testing.T) {
	none := idleTimer{}
	justUnder, full := idleTimer{since: now.Add(-60*time.Minute + time.Second)}, idleTimer{since: now.Add(-60 * time.Minute)}
	for _, test := range []struct {
		verdict idleVerdict
		timer   idleTimer
		want    idleAction
	}{
		{verdictIdle, none, idleStartTimer},
		{verdictIdle, justUnder, idleNothing},
		{verdictIdle, full, idleSendStop},
		{verdictBusy, none, idleNothing},
		{verdictBusy, full, idleClearTimer},
		{verdictUnreadable, none, idleNothing},
		{verdictUnreadable, full, idleClearTimer},
		{verdictUnreadable, idleTimer{unread: true}, idleClearTimer},
		{verdictStopping, full, idleNothing},
		{verdictOff, full, idleNothing},
	} {
		if got := nextIdleAction(test.verdict, test.timer, now); got != test.want {
			t.Errorf("%s with %+v: %s, want %s", test.verdict, test.timer, got, test.want)
		}
	}
}

// awsHost stands in for EC2, Systems Manager, the join page and the clock. The
// real status and control services run against it, so what a check writes is
// what the next one reads.
type awsHost struct {
	t        *testing.T
	clock    time.Time
	state    string
	launched time.Time
	tags     map[string]string
	// users is the count the host's sampler has just published, or nil when it
	// had none. lastBusy is the last time it saw somebody, or zero.
	users    *uint64
	lastBusy time.Time
	// noWorld is whether that sample found Foundry with no world open.
	noWorld   bool
	page      status.HTTPSObservation
	stop      ssmtypes.CommandInvocationStatus
	stops     []*ssm.SendCommandInput
	started   time.Time
	looks     int
	lookTakes time.Duration
	writes    []*ec2.CreateTagsInput
	attempts  readAttempts

	describeErr, sendErr, tagErr error

	handler *Handler
	logs    bytes.Buffer
}

func newAWSHost(t *testing.T) *awsHost {
	launched := time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC)
	f := &awsHost{
		t: t, clock: launched.Add(20 * time.Minute), state: "running", launched: launched,
		tags: map[string]string{}, users: aws.Uint64(0), page: joinPage,
	}
	f.started = f.clock
	tick := func() time.Time { return f.clock }
	f.handler = &Handler{
		Status: &status.Service{
			Config: status.Config{Region: "us-west-2", InstanceID: instanceID, HTTPSURL: joinURL},
			EC2:    f, SSM: f, HTTPS: f, Commands: f, Now: tick,
		},
		Change:  &control.Service{InstanceID: instanceID, EC2: f, SSM: f, Now: tick},
		JoinURL: joinURL, SiteSession: siteSession, FunctionName: "foundry-prod-controller",
		Log: slog.New(slog.NewJSONHandler(&f.logs, nil)), Now: tick,
	}
	return f
}

type readAttempts struct{ host, agent, stop int }

func (f *awsHost) DescribeInstances(_ context.Context, _ *ec2.DescribeInstancesInput, options ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	f.looks++
	opts := ec2.Options{RetryMaxAttempts: 2}
	for _, option := range options {
		option(&opts)
	}
	f.attempts.host = opts.RetryMaxAttempts
	defer func() { f.clock = f.clock.Add(f.lookTakes) }()
	if f.describeErr != nil {
		return nil, f.describeErr
	}
	out := running(f.launched)
	host := &out.Reservations[0].Instances[0]
	host.State.Name = ec2types.InstanceStateName(f.state)
	host.Tags = nil
	for key, value := range f.tags {
		host.Tags = append(host.Tags, ec2types.Tag{Key: aws.String(key), Value: aws.String(value)})
	}
	sample := "unknown"
	if f.users != nil {
		sample = fmt.Sprintf("%d:%d", f.clock.Unix(), *f.users)
	}
	if !f.lastBusy.IsZero() {
		sample += fmt.Sprintf(":%d", f.lastBusy.Unix())
	}
	host.Tags = append(host.Tags, ec2types.Tag{Key: aws.String("foundry:users"), Value: aws.String(sample)})
	if f.noWorld {
		host.Tags = append(host.Tags, ec2types.Tag{Key: aws.String("foundry:world"), Value: aws.String(fmt.Sprintf("%d:", f.clock.Unix()))})
	}
	return out, nil
}

func (f *awsHost) StartInstances(context.Context, *ec2.StartInstancesInput, ...func(*ec2.Options)) (*ec2.StartInstancesOutput, error) {
	f.t.Error("the host was started")
	return nil, errors.New("unexpected start")
}

func (f *awsHost) CreateTags(_ context.Context, in *ec2.CreateTagsInput, _ ...func(*ec2.Options)) (*ec2.CreateTagsOutput, error) {
	f.writes = append(f.writes, in)
	if f.tagErr != nil {
		return nil, f.tagErr
	}
	for _, tag := range in.Tags {
		f.tags[*tag.Key] = *tag.Value
	}
	return &ec2.CreateTagsOutput{}, nil
}

func ssmAttempts(options []func(*ssm.Options)) int {
	opts := ssm.Options{RetryMaxAttempts: 2}
	for _, option := range options {
		option(&opts)
	}
	return opts.RetryMaxAttempts
}

func (f *awsHost) DescribeInstanceInformation(_ context.Context, _ *ssm.DescribeInstanceInformationInput, options ...func(*ssm.Options)) (*ssm.DescribeInstanceInformationOutput, error) {
	f.attempts.agent = ssmAttempts(options)
	return &ssm.DescribeInstanceInformationOutput{}, nil
}

func (f *awsHost) SendCommand(_ context.Context, in *ssm.SendCommandInput, _ ...func(*ssm.Options)) (*ssm.SendCommandOutput, error) {
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	f.stops = append(f.stops, in)
	f.stop = ssmtypes.CommandInvocationStatusInProgress
	return &ssm.SendCommandOutput{Command: &ssmtypes.Command{CommandId: aws.String(f.stopID())}}, nil
}

func (f *awsHost) stopID() string {
	return fmt.Sprintf("0b1c2d3e-0000-4000-8000-%012d", len(f.stops))
}

func (f *awsHost) GetCommandInvocation(_ context.Context, in *ssm.GetCommandInvocationInput, options ...func(*ssm.Options)) (*ssm.GetCommandInvocationOutput, error) {
	f.attempts.stop = ssmAttempts(options)
	return &ssm.GetCommandInvocationOutput{CommandId: in.CommandId, InstanceId: in.InstanceId, DocumentName: aws.String("foundry-stop"), Status: f.stop}, nil
}

func (f *awsHost) Probe(context.Context, string) status.HTTPSObservation { return f.page }

// check runs one scheduled check after the clock moves on.
func (f *awsHost) check(after time.Duration) {
	f.clock = f.clock.Add(after)
	f.handler.CheckIdle(f.t.Context())
}

// checkFor runs the five-minute schedule for a while.
func (f *awsHost) checkFor(d time.Duration) {
	for range d / (5 * time.Minute) {
		f.check(5 * time.Minute)
	}
}

func (f *awsHost) wantStops(want int) {
	f.t.Helper()
	if len(f.stops) != want {
		f.t.Fatalf("%d stops sent by %v, want %d\n%s", len(f.stops), f.clock.Sub(f.started), want, &f.logs)
	}
}

func (f *awsHost) wantTimer(want time.Time) {
	f.t.Helper()
	value := ""
	if !want.IsZero() {
		value = want.Format(time.RFC3339)
	}
	if got := f.tags["foundry:idle-since"]; got != value {
		f.t.Fatalf("idle timer %q, want %q", got, value)
	}
}

// lines returns the log lines with this message.
func (f *awsHost) lines(message string) []map[string]any {
	f.t.Helper()
	var found []map[string]any
	for line := range bytes.Lines(f.logs.Bytes()) {
		var entry map[string]any
		if err := json.Unmarshal(line, &entry); err != nil {
			f.t.Fatalf("invalid log line: %v", err)
		}
		if entry["msg"] == message {
			found = append(found, entry)
		}
	}
	return found
}

// failedChecks counts IdleCheckFailed as CloudWatch would, for the alarm's
// FunctionName dimension.
func (f *awsHost) failedChecks() int {
	f.t.Helper()
	count := 0
	for _, line := range f.lines("idle_check") {
		metadata, ok := line["_aws"]
		if !ok {
			continue
		}
		count++
		want := []any{map[string]any{
			"Namespace":  "Foundry",
			"Dimensions": []any{[]any{"FunctionName"}},
			"Metrics":    []any{map[string]any{"Name": "IdleCheckFailed", "Unit": "Count"}},
		}}
		if !reflect.DeepEqual(metadata.(map[string]any)["CloudWatchMetrics"], want) ||
			line["IdleCheckFailed"] != float64(1) || line["FunctionName"] != "foundry-prod-controller" {
			f.t.Errorf("unexpected metric: %v", line)
		}
	}
	return count
}

func TestIdleHostStopsOnceAfterAnHour(t *testing.T) {
	for _, test := range []struct {
		name    string
		users   *uint64
		noWorld bool
		page    status.HTTPSObservation
	}{
		{"nobody connected", aws.Uint64(0), false, joinPage},
		{"no world open", nil, true, joinPage},
		{"license screen", nil, false, licenseScreen},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newAWSHost(t)
			f.users, f.noWorld, f.page = test.users, test.noWorld, test.page
			f.check(0)
			f.wantTimer(f.started)
			f.checkFor(55 * time.Minute)
			f.wantStops(0)
			f.check(5 * time.Minute)
			f.wantStops(1)
			if stop := f.stops[0]; *stop.DocumentName != "foundry-stop" || !strings.Contains(*stop.Comment, "idle check") {
				t.Errorf("sent %s with the comment %q", *stop.DocumentName, *stop.Comment)
			}
			lines := f.lines("stop")
			if len(lines) != 1 || lines[0]["caller"] != "idle-stop" || lines[0]["outcome"] != "sent" || lines[0]["command_id"] != f.stopID() {
				t.Errorf("change log %v", lines)
			}
			sent := f.clock.Format(time.RFC3339)
			if f.tags["foundry:stop-command"] != f.stopID() || f.tags["foundry:stop-requested"] != sent || f.tags["foundry:stop-by"] != "idle" {
				t.Errorf("the stop was recorded as %q", f.tags)
			}

			// The shutdown runs, powers the host off, and EC2 stops it.
			f.users, f.page = nil, foundryDown
			f.check(5 * time.Minute)
			f.stop = ssmtypes.CommandInvocationStatusSuccess
			f.check(5 * time.Minute)
			f.state = "stopped"
			f.checkFor(2 * time.Hour)
			f.wantStops(1)
			if f.failedChecks() != 0 {
				t.Errorf("failed checks: %s", &f.logs)
			}
			want := `{"started_at":"2026-12-24T02:00:00Z","stop_requested_at":"` + sent + `","stopped_by":"idle"}`
			if got := string(f.ask("/admin/server")["last_run"]); got != want {
				t.Errorf("last_run %s, want %s", got, want)
			}
		})
	}
}

func TestAConnectedUserResetsTheIdleTimer(t *testing.T) {
	f := newAWSHost(t)
	f.check(0)
	f.checkFor(55 * time.Minute)
	f.users = aws.Uint64(1)
	f.check(5 * time.Minute)
	f.wantTimer(time.Time{})
	f.users = aws.Uint64(0)
	f.check(5 * time.Minute)
	f.wantTimer(f.clock)
	f.checkFor(55 * time.Minute)
	f.wantStops(0)
	f.check(5 * time.Minute)
	f.wantStops(1)
}

// Somebody connects after the look at 55 minutes and leaves 20 seconds before
// the one at 60. The hour counts from when they left.
func TestAVisitBetweenTwoChecksRestartsTheHour(t *testing.T) {
	f := newAWSHost(t)
	f.check(0)
	f.checkFor(55 * time.Minute)
	f.lastBusy = f.clock.Add(5*time.Minute - 20*time.Second)
	f.check(5 * time.Minute)
	f.wantStops(0)
	f.wantTimer(f.started)
	f.checkFor(55 * time.Minute)
	f.wantStops(0)
	f.check(5 * time.Minute)
	f.wantStops(1)
}

// The schedule is off for 80 minutes, and people play for an hour of them.
func TestPlayDuringAPauseRestartsTheHour(t *testing.T) {
	f := newAWSHost(t)
	f.check(0)
	f.lastBusy = f.clock.Add(80 * time.Minute)
	f.check(85 * time.Minute)
	f.checkFor(50 * time.Minute)
	f.wantStops(0)
	f.check(5 * time.Minute)
	f.wantStops(1)
}

// A visit from before the timer started never brings the stop forward, and
// one from before a failed stop doesn't shorten the wait after it.
func TestAnEarlierVisitLeavesTheTimerAlone(t *testing.T) {
	f := newAWSHost(t)
	f.lastBusy = f.clock.Add(-10 * time.Minute)
	f.check(0)
	f.checkFor(55 * time.Minute)
	f.wantStops(0)
	f.check(5 * time.Minute)
	f.wantStops(1)
	f.stop, f.lastBusy = ssmtypes.CommandInvocationStatusFailed, f.clock.Add(-5*time.Minute)
	f.checkFor(55 * time.Minute)
	f.wantStops(1)
	f.check(5 * time.Minute)
	f.wantStops(2)
}

func TestAnUnreadableStatusNeverStopsTheHost(t *testing.T) {
	denied := &smithy.GenericAPIError{Code: "UnauthorizedOperation"}
	for _, test := range []struct {
		name     string
		obstruct func(*awsHost)
	}{
		{"count missing", func(f *awsHost) { f.users = nil }},
		{"join page unreachable", func(f *awsHost) { f.users, f.page = nil, noAnswer }},
		{"host unreadable", func(f *awsHost) { f.describeErr = denied }},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newAWSHost(t)
			f.check(0)
			f.checkFor(55 * time.Minute)
			if f.failedChecks() != 0 {
				t.Fatalf("a readable host counted as failed: %s", &f.logs)
			}
			test.obstruct(f)
			f.check(5 * time.Minute)
			f.wantTimer(time.Time{})
			f.checkFor(3 * time.Hour)
			f.wantStops(0)
			if got := f.failedChecks(); got != 37 {
				t.Errorf("%d failed checks, want one for each of 37", got)
			}

			// Once readable again, the full hour starts over.
			f.users, f.page, f.describeErr = aws.Uint64(0), joinPage, nil
			f.check(5 * time.Minute)
			f.checkFor(55 * time.Minute)
			f.wantStops(0)
			f.check(5 * time.Minute)
			f.wantStops(1)
		})
	}
}

// A join page that does not answer is expected for ten minutes after a start.
func TestABootingHostIsNotAFailedCheck(t *testing.T) {
	f := newAWSHost(t)
	f.launched, f.users, f.page = f.clock, nil, noAnswer
	f.check(5 * time.Minute)
	f.check(5*time.Minute - time.Second)
	if got := f.failedChecks(); got != 0 {
		t.Errorf("%d failed checks while booting", got)
	}
	f.check(time.Second)
	if got := f.failedChecks(); got != 1 {
		t.Errorf("%d failed checks ten minutes after the start, want 1", got)
	}
	f.wantStops(0)
}

func TestANewLaunchDiscardsTheIdleTimer(t *testing.T) {
	f := newAWSHost(t)
	f.check(0)
	f.checkFor(55 * time.Minute)
	f.state, f.users = "stopped", nil
	f.check(5 * time.Minute)
	f.state, f.users = "running", aws.Uint64(0)
	f.launched = f.clock.Add(time.Minute)
	f.check(5 * time.Minute)
	f.wantTimer(f.clock)
	f.checkFor(55 * time.Minute)
	f.wantStops(0)
	f.check(5 * time.Minute)
	f.wantStops(1)
}

// A stop that fails leaves Foundry down and the host running.
func TestAFailedStopWaitsAnotherHour(t *testing.T) {
	f := newAWSHost(t)
	f.check(0)
	f.checkFor(60 * time.Minute)
	f.wantStops(1)
	f.stop, f.users, f.page = ssmtypes.CommandInvocationStatusFailed, nil, foundryDown
	f.checkFor(55 * time.Minute)
	f.wantStops(1)
	f.check(5 * time.Minute)
	f.wantStops(2)
}

func TestIdleStopFailuresAreCounted(t *testing.T) {
	for _, test := range []struct {
		name, outcome   string
		sendErr, tagErr error
		stops           int
	}{
		{"agent offline", "failed", &smithy.GenericAPIError{Code: "InvalidInstanceId"}, nil, 0},
		{"refused", "failed", &smithy.GenericAPIError{Code: "AccessDeniedException"}, nil, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newAWSHost(t)
			f.check(0)
			f.checkFor(55 * time.Minute)
			f.sendErr, f.tagErr = test.sendErr, test.tagErr
			f.check(5 * time.Minute)
			f.wantStops(test.stops)
			lines := f.lines("stop")
			if len(lines) != 1 || lines[0]["outcome"] != test.outcome || lines[0]["caller"] != "idle-stop" || lines[0]["ChangeFailed"] != float64(1) {
				t.Errorf("change log %v", lines)
			}
		})
	}
}

// A stop whose answer is lost may still have run, so no failed send is tried
// again at the next check.
func TestAStopThatCouldNotBeSentWaitsAnotherHour(t *testing.T) {
	f := newAWSHost(t)
	f.check(0)
	f.checkFor(55 * time.Minute)
	f.sendErr = &smithy.GenericAPIError{Code: "ThrottlingException"}
	f.check(5 * time.Minute)
	f.checkFor(55 * time.Minute)
	if lines := f.lines("stop"); len(lines) != 1 {
		t.Fatalf("%d stops tried within the hour, want 1", len(lines))
	}
	f.sendErr = nil
	f.check(5 * time.Minute)
	f.wantStops(1)
}

// The restarted timer is what keeps a failed stop from being sent again, so
// without it no stop is sent.
func TestNoStopIsSentWhenTheTimerCannotRestart(t *testing.T) {
	f := newAWSHost(t)
	f.check(0)
	f.checkFor(55 * time.Minute)
	f.tagErr = errors.New("no tags")
	f.check(5 * time.Minute)
	f.wantStops(0)
	if f.failedChecks() != 1 {
		t.Errorf("logs %s", &f.logs)
	}
}

// Without its timer the idle stop can never fire, so a failed write counts too.
func TestATimerThatCannotBeWrittenIsAFailedCheck(t *testing.T) {
	f := newAWSHost(t)
	f.tagErr = errors.New("no tags")
	f.check(0)
	if f.failedChecks() != 1 || !strings.Contains(f.logs.String(), `"err":"no tags"`) {
		t.Errorf("logs %s", &f.logs)
	}
	f.wantStops(0)
}

func TestTheIdleCheckIsBounded(t *testing.T) {
	idle := report("running", "online", "", hourAgo.Add(-time.Hour))
	idle.HTTPS, idle.Host.IdleSince = licenseScreen, hourAgo
	change := &changer{}
	h := &Handler{
		Status: observeFunc(func(ctx context.Context) status.Report {
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 4*time.Second {
				t.Errorf("observation deadline %v", deadline)
			}
			return idle
		}),
		Change: timerKeeper{change}, Log: slog.New(slog.DiscardHandler),
	}
	h.CheckIdle(t.Context())
	if len(change.deadlines) != 1 || change.deadlines[0] > 6*time.Second {
		t.Errorf("stop deadlines %v", change.deadlines)
	}
}

// timerKeeper is a changer whose idle timer can be written.
type timerKeeper struct{ *changer }

func (timerKeeper) RecordIdleSince(context.Context, time.Time) error { return nil }

// ask reads a status route as the site does and returns the answer's fields.
func (f *awsHost) ask(path string) map[string]json.RawMessage {
	f.t.Helper()
	response, err := lambdaurl.Wrap(f.handler.Router())(f.t.Context(), statusRequest(path, siteSession+"site"))
	if err != nil {
		f.t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(response.Body), &fields); err != nil || response.StatusCode != http.StatusOK {
		f.t.Fatalf("%d %s: %v", response.StatusCode, response.Body, err)
	}
	return fields
}

func TestIdleStopAt(t *testing.T) {
	const started = "2026-12-24T02:20:00Z"
	for _, test := range []struct {
		name   string
		change func(*awsHost)
		want   string
	}{
		{"idle", func(*awsHost) {}, "2026-12-24T03:20:00Z"},
		{"no world open", func(f *awsHost) { f.users, f.noWorld = nil, true }, "2026-12-24T03:20:00Z"},
		{"license screen", func(f *awsHost) { f.users, f.page = nil, licenseScreen }, "2026-12-24T03:20:00Z"},
		{"count missing since the check", func(f *awsHost) { f.users = nil }, ""},
		{"someone joined since the check", func(f *awsHost) { f.users = aws.Uint64(1) }, ""},
		{"a visit since the timer started", func(f *awsHost) { f.lastBusy = f.clock.Add(-3 * time.Minute) }, "2026-12-24T03:27:00Z"},
		{"a visit that ended with the world closed", func(f *awsHost) {
			f.users, f.noWorld, f.lastBusy = nil, true, f.clock.Add(-3*time.Minute)
		}, "2026-12-24T03:27:00Z"},
		{"a visit before the timer started", func(f *awsHost) { f.lastBusy = f.clock.Add(-15 * time.Minute) }, "2026-12-24T03:20:00Z"},
		{"a visit after a failed stop", func(f *awsHost) {
			f.recordStop(ssmtypes.CommandInvocationStatusFailed)
			f.lastBusy = f.clock.Add(-3 * time.Minute)
		}, "2026-12-24T03:27:00Z"},
		{"no timer", func(f *awsHost) { f.tags["foundry:idle-since"] = "" }, ""},
		{"no timer after a visit", func(f *awsHost) { f.tags["foundry:idle-since"], f.lastBusy = "", f.clock.Add(-3*time.Minute) }, ""},
		{"timer from an earlier launch", func(f *awsHost) { f.launched = f.clock.Add(-time.Second) }, ""},
		{"host stopped", func(f *awsHost) { f.state = "stopped" }, ""},
		{"stop under way", func(f *awsHost) { f.recordStop(ssmtypes.CommandInvocationStatusInProgress) }, ""},
		{"stop unreadable", func(f *awsHost) { f.recordStop("Unheard-of") }, ""},
		{"stop failed", func(f *awsHost) { f.recordStop(ssmtypes.CommandInvocationStatusFailed) }, "2026-12-24T03:25:00Z"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newAWSHost(t)
			f.tags["foundry:idle-since"] = started
			f.clock = f.clock.Add(10 * time.Minute)
			test.change(f)
			want := ""
			if test.want != "" {
				want = strconv.Quote(test.want)
			}
			if got := string(f.ask("/admin/server")["idle_stop_at"]); got != want {
				t.Errorf("idle_stop_at %s, want %s", got, want)
			}
			if got, ok := f.ask("/server")["idle_stop_at"]; ok {
				t.Errorf("the player route answered idle_stop_at %s", got)
			}
		})
	}
}

// Only a fresh sample with no world open gives a verdict. An idle check does,
// logs and answers the same whatever else the world tag holds.
func TestOtherWorldTagsChangeNoIdleCheck(t *testing.T) {
	timer := func(f *awsHost, age time.Duration) {
		f.clock = f.clock.Add(2 * time.Hour)
		f.tags["foundry:idle-since"] = f.clock.Add(-age).Format(time.RFC3339)
	}
	for _, test := range []struct {
		name    string
		change  func(*awsHost)
		verdict idleVerdict
		stops   int
	}{
		{"idle", func(f *awsHost) { timer(f, 20*time.Minute) }, verdictIdle, 0},
		{"idle for an hour", func(f *awsHost) { timer(f, time.Hour) }, verdictIdle, 1},
		{"connected", func(f *awsHost) { timer(f, time.Hour); f.users = aws.Uint64(1) }, verdictBusy, 0},
		{"count unreadable", func(f *awsHost) { timer(f, time.Hour); f.users = nil }, verdictUnreadable, 0},
		{"license screen", func(f *awsHost) { timer(f, time.Hour); f.users, f.page = nil, licenseScreen }, verdictIdle, 1},
	} {
		type outcome struct {
			stopAt string
			lines  []map[string]any
			stops  int
			tags   map[string]string
		}
		run := func(world func(sampled string) string) outcome {
			f := newAWSHost(t)
			test.change(f)
			if world != nil {
				f.tags["foundry:world"] = world(strconv.FormatInt(f.clock.Unix(), 10))
			}
			stopAt := string(f.ask("/admin/server")["idle_stop_at"])
			f.check(0)
			lines := append(f.lines("idle_check"), f.lines("stop")...)
			for _, line := range lines {
				delete(line, "time")
			}
			delete(f.tags, "foundry:world")
			delete(f.tags, "foundry:stop-requested")
			return outcome{stopAt, lines, len(f.stops), f.tags}
		}
		want := run(nil)
		if want.lines[0]["verdict"] != string(test.verdict) || want.stops != test.stops {
			t.Fatalf("%s: without the tag: %+v", test.name, want)
		}
		for name, world := range map[string]func(string) string{
			"world open":      func(sampled string) string { return sampled + ":test-world" },
			"failed reading":  func(string) string { return "unknown" },
			"stale":           func(string) string { return "1:test-world" },
			"stale, no world": func(string) string { return "1:" },
			"malformed":       func(sampled string) string { return sampled + ":0:A Test Campaign" },
		} {
			t.Run(test.name+", "+name, func(t *testing.T) {
				if got := run(world); !reflect.DeepEqual(got, want) {
					t.Errorf("got %+v, want %+v", got, want)
				}
			})
		}
	}
}

// Both status routes answer the same fields with a last-busy time as without
// one, and nothing repeats that time.
func TestLastBusyIsNeverAnsweredOrLogged(t *testing.T) {
	fieldNames := func(f *awsHost, path string) []string {
		answer := f.ask(path)
		var checks map[string]json.RawMessage
		if err := json.Unmarshal(answer["checks"], &checks); err != nil {
			t.Fatal(err)
		}
		return append(slices.Sorted(maps.Keys(answer)), slices.Sorted(maps.Keys(checks))...)
	}
	without, with := newAWSHost(t), newAWSHost(t)
	for _, f := range []*awsHost{without, with} {
		f.check(0)
		f.clock = f.clock.Add(10 * time.Minute)
	}
	with.lastBusy = with.clock.Add(-7 * time.Second)
	for _, path := range []string{"/server", "/admin/server"} {
		if got, want := fieldNames(with, path), fieldNames(without, path); !slices.Equal(got, want) {
			t.Errorf("%s answers %v, want %v", path, got, want)
		}
		for name, value := range with.ask(path) {
			for _, private := range []string{strconv.FormatInt(with.lastBusy.Unix(), 10), with.lastBusy.Format(time.RFC3339)} {
				if strings.Contains(string(value), private) {
					t.Errorf("%s answers the last-busy time in %s: %s", path, name, value)
				}
			}
		}
	}
	with.check(5 * time.Minute)
	for _, private := range []string{strconv.FormatInt(with.lastBusy.Unix(), 10), with.lastBusy.Format("15:04:05"), "busy"} {
		if strings.Contains(with.logs.String(), private) {
			t.Errorf("%q logged: %s", private, &with.logs)
		}
	}
}

// recordStop puts a stop sent at 02:25 on the host.
func (f *awsHost) recordStop(state ssmtypes.CommandInvocationStatus) {
	f.tags["foundry:stop-command"], f.tags["foundry:stop-requested"] = f.stopID(), "2026-12-24T02:25:00Z"
	f.stop = state
}

// The answers to a start and a stop never carry the time either.
func TestStartAndStopNeverAnswerIdleStopAt(t *testing.T) {
	f := newAWSHost(t)
	f.check(0)
	for _, change := range []struct{ path, body string }{{"/server/start", ""}, {"/server/stop", confirmation}} {
		path := change.path
		recorder := post(f.handler.Router(), path, change.body)
		if recorder.Code >= 300 || strings.Contains(recorder.Body.String(), "idle_stop_at") {
			t.Errorf("%s: %d %s", path, recorder.Code, recorder.Body)
		}
	}
}
