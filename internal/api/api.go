// Package api is the controller's HTTP interface. Only The Lobby's site calls
// it, with requests signed for the function's AWS_IAM Function URL (the-lobby
// ADR 0006, ADR 0005 here). It reports the host's status, starts and stops the
// host on request (ADR 0006 here), puts off its idle stop (ADR 0012 here), and
// serves the last party the host exported.
// docs/status-api.md is the contract.
// It also holds the idle check (idle.go), which EventBridge runs and no route
// reaches (ADR 0009 here).
package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/CraigDevJohnson/foundry/internal/control"
	"github.com/CraigDevJohnson/foundry/internal/lambdaurl"
	"github.com/CraigDevJohnson/foundry/internal/party"
	"github.com/CraigDevJohnson/foundry/internal/status"
)

const (
	// ObserveTimeout bounds one status observation. The site's client
	// gives up at 7 seconds and its router at 8.
	ObserveTimeout = 6 * time.Second
	// ChangeTimeout bounds a whole change: the observation, then the
	// one EC2 or Systems Manager call, and for a start EC2 refused a second
	// look at the host, inside the site's 7 seconds. A sent stop's record has
	// control.RecordTimeout beyond it.
	ChangeTimeout = 6 * time.Second
	// changeObserveTimeout is the observation's share of ChangeTimeout, which
	// leaves the change itself at least 2 seconds.
	changeObserveTimeout = 4 * time.Second
	// bootGrace is how long after EC2 started the host a join page that does
	// not answer still means starting rather than unresponsive.
	bootGrace = 10 * time.Minute
	// stopGrace is how long after a stop was sent a host whose stop succeeded
	// but which is still running counts as stopping: the stop powers the host
	// off a minute after Foundry is down. After that the state follows the
	// host again.
	stopGrace = 15 * time.Minute
	// maxConfirmation bounds the stop's request body.
	maxConfirmation = 1 << 10
)

// The states GET /server reports.
const (
	Stopped      = "stopped"
	Starting     = "starting"
	Ready        = "ready"
	Stopping     = "stopping"
	Unresponsive = "unresponsive"
	Unknown      = "unknown"
)

// Observer takes one observation of the host, as status.Service does.
type Observer interface {
	Observe(context.Context) status.Report
	ObserveWithoutRetry(context.Context) status.Report
}

// Changer controls the host. KeepOn makes a single attempt to restart the
// timer. The scheduled check uses RecordIdleSince with the usual retry policy.
type Changer interface {
	Start(context.Context) (string, error)
	Stop(ctx context.Context, comment string, by status.StopOrigin) (string, error)
	RecordIdleSince(context.Context, time.Time) error
	KeepOn(context.Context, time.Time) error
}

// Handler serves status, start, stop, keep-on, parties and health checks.
// Status, Change and Log are required.
type Handler struct {
	Status Observer
	Change Changer
	// Party reads the party exports. Nil serves no party routes.
	Party *party.Store
	// JoinURL is the join page players open, the configured FOUNDRY_HTTPS_URL.
	JoinURL string
	// SiteSession is the start of the site role's session ARN, from
	// SiteSession. Only this site may read admin status and parties, keep the
	// host on, or name the Member who asked for a change. Empty trusts no site.
	SiteSession string
	// FunctionName identifies the Lambda that handled a change. Empty for local HTTP.
	FunctionName string
	Log          *slog.Logger
	// Timeout bounds one observation; zero means ObserveTimeout.
	Timeout time.Duration
	// Now timestamps change responses and metrics. Nil means time.Now.
	Now func() time.Time
}

// Router returns the routes. A known path asked with another method answers
// 405 with an Allow header, any other path 404, including one not in clean
// form such as //server, and every answer carries Cache-Control: no-store.
// Request bodies and headers are ignored, except the stop's confirmation and,
// for a change, the Member the site names.
func (h *Handler) Router() http.Handler {
	routes := []struct {
		method, path string
		handle       http.HandlerFunc
	}{
		{http.MethodGet, "/server", h.server},
		{http.MethodGet, "/admin/server", h.adminServer},
		{http.MethodGet, "/parties", h.partyRead(h.worlds)},
		{http.MethodGet, "/parties/{world}", h.partyRead(h.party)},
		{http.MethodGet, "/parties/{world}/{export}/portraits/{id}", h.partyRead(h.portrait)},
		{http.MethodPost, "/server/start", h.start},
		{http.MethodPost, "/server/stop", h.stop},
		{http.MethodPost, "/server/keep-on", h.keepOn},
		{http.MethodGet, "/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }},
	}
	mux := http.NewServeMux()
	allowed := map[string][]string{}
	for _, route := range routes {
		mux.HandleFunc(route.method+" "+route.path, route.handle)
		allowed[route.path] = append(allowed[route.path], route.method)
		if route.method == http.MethodGet {
			// A GET pattern also answers HEAD.
			allowed[route.path] = append(allowed[route.path], http.MethodHead)
		}
	}
	for p, methods := range allowed {
		allow := strings.Join(methods, ", ")
		mux.HandleFunc(p, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Allow", allow)
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed"})
		})
	}
	mux.HandleFunc("/", notFound)
	return h.logRequests(noStore(h.cleanOnly(mux)))
}

func notFound(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
}

// cleanOnly answers 404 for a path not in clean form, such as //server or
// /server/../server, which ServeMux would otherwise redirect to the clean path
// with an HTML body. Like ServeMux, it reads the path as it was escaped. No
// route ends in a slash.
func (h *Handler) cleanOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := r.URL.EscapedPath(); !strings.HasPrefix(p, "/") || path.Clean(p) != p {
			h.rejectUncleanPath(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type serverStatus struct {
	State      string   `json:"state"`
	JoinURL    string   `json:"join_url"`
	StartedAt  string   `json:"started_at,omitempty"`
	IdleStopAt string   `json:"idle_stop_at,omitempty"`
	LastRun    *lastRun `json:"last_run,omitempty"`
	CheckedAt  string   `json:"checked_at"`
	Checks     checks   `json:"checks"`
}

type lastRun struct {
	StartedAt       string            `json:"started_at"`
	StopRequestedAt string            `json:"stop_requested_at,omitempty"`
	StoppedBy       status.StopOrigin `json:"stopped_by,omitempty"`
}

type checks struct {
	Host    string  `json:"host"`
	Agent   string  `json:"agent"`
	Foundry string  `json:"foundry"`
	Stop    string  `json:"stop"`
	World   string  `json:"world,omitempty"`
	NoWorld bool    `json:"no_world,omitempty"`
	Users   *uint64 `json:"users,omitempty"`
}

func (h *Handler) server(w http.ResponseWriter, r *http.Request) {
	h.readStatus(w, r, false)
}

var roleSessionName = regexp.MustCompile(`^[\w+=,.@-]{2,64}$`)

func (h *Handler) signedBySite(r *http.Request) bool {
	name, ok := strings.CutPrefix(lambdaurl.CallerARN(r.Context()), h.SiteSession)
	return h.SiteSession != "" && ok && roleSessionName.MatchString(name)
}

func (h *Handler) adminServer(w http.ResponseWriter, r *http.Request) {
	if !h.signedBySite(r) {
		notFound(w, r)
		return
	}
	h.readStatus(w, r, true)
}

func (h *Handler) readStatus(w http.ResponseWriter, r *http.Request, admin bool) {
	timeout := h.Timeout
	if timeout <= 0 {
		timeout = ObserveTimeout
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	report := h.Status.Observe(ctx)
	if noServer(report) {
		h.logReport(r.Context(), report, "no_server")
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "no_server"})
		return
	}
	state := State(report)
	h.logReport(r.Context(), report, state)
	answer := h.statusAnswer(report, state, admin)
	if admin {
		if at, ok := idleStopAt(report); ok {
			answer.IdleStopAt = at.Format(time.RFC3339)
		}
		answer.LastRun = lastRunOf(report.Host)
	}
	writeJSON(w, http.StatusOK, answer)
}

func (h *Handler) statusAnswer(report status.Report, state string, admin bool) serverStatus {
	answer := h.answer(report, state)
	if state == Ready {
		answer.Checks.World = report.Host.World
		// A fresh positive count wins over a conflicting sample, as in classifyIdle.
		answer.Checks.NoWorld = report.Host.NoWorld && (report.Host.Users == nil || *report.Host.Users == 0)
		if admin {
			answer.Checks.Users = report.Host.Users
		}
	}
	return answer
}

func lastRunOf(host status.HostObservation) *lastRun {
	if host.State != "stopped" || host.LaunchTime.IsZero() {
		return nil
	}
	run := &lastRun{StartedAt: host.LaunchTime.UTC().Format(time.RFC3339)}
	requested, err := time.Parse(time.RFC3339, host.StopRequested)
	if err != nil || requested.Before(host.LaunchTime) {
		return run
	}
	run.StopRequestedAt = requested.UTC().Format(time.RFC3339)
	switch by := status.StopOrigin(host.StopBy); by {
	case status.StopByIdle, status.StopByLobby:
		run.StoppedBy = by
	}
	return run
}

func noServer(report status.Report) bool {
	return report.Host.State == "terminated" || report.Host.State == "not_found"
}

func (h *Handler) answer(report status.Report, state string) serverStatus {
	answer := serverStatus{
		State:     state,
		JoinURL:   h.JoinURL,
		CheckedAt: report.ObservedAt.UTC().Format(time.RFC3339),
		Checks:    checks{Host: report.Host.State, Agent: report.SSM.State, Foundry: report.HTTPS.State, Stop: report.Stop.State},
	}
	if (report.Host.State == "pending" || report.Host.State == "running") && !report.Host.LaunchTime.IsZero() {
		answer.StartedAt = report.Host.LaunchTime.UTC().Format(time.RFC3339)
	}
	return answer
}

// State derives the reported state from one observation. A running host is
// unknown when the stop recorded on it could not be read or checked, because
// one may be under way; it is stopping while a stop is under way, and otherwise ready
// only when its join page answered 200. A running host whose page does not answer is starting
// for bootGrace after EC2 started it, and unresponsive after that or when EC2
// gave no start time. A host EC2 could not describe is unknown, never
// guessed. GET /server answers a missing or terminated host with no_server
// before asking for a state.
func State(report status.Report) string {
	switch report.Host.State {
	case "stopped":
		return Stopped
	case "pending":
		return Starting
	case "stopping", "shutting-down":
		return Stopping
	case "running":
		if !stopsKnown(report) {
			return Unknown
		}
		if stopUnderWay(report) {
			return Stopping
		}
		if report.HTTPS.State == "responding" {
			return Ready
		}
		if booting(report) {
			return Starting
		}
		return Unresponsive
	}
	return Unknown
}

// booting says whether EC2 started the host so recently that a join page that
// does not answer is expected.
func booting(report status.Report) bool {
	launched := report.Host.LaunchTime
	return !launched.IsZero() && report.ObservedAt.Sub(launched) < bootGrace
}

// stopUnderWay says whether a stop sent since EC2 last started the host is
// still running, or succeeded less than stopGrace ago, so the host is about to
// power off.
func stopUnderWay(report status.Report) bool {
	switch report.Stop.State {
	case "in_progress":
		return true
	case "succeeded":
		return !report.Stop.RequestedAt.IsZero() && report.ObservedAt.Sub(report.Stop.RequestedAt) < stopGrace
	}
	return false
}

// observeForChange observes the host with the observation's share of a
// change's time.
func observeForChange(ctx context.Context, observe func(context.Context) status.Report) status.Report {
	ctx, cancel := context.WithTimeout(ctx, changeObserveTimeout)
	defer cancel()
	return observe(ctx)
}

// POST /server/start: starts a stopped host. A host already starting or
// running is left as it is; one that is stopping, or has a stop under way,
// can't be started until it has stopped.
func (h *Handler) start(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), ChangeTimeout)
	defer cancel()
	who := h.whoAsked(r)
	report := observeForChange(ctx, h.Status.Observe)
	state := State(report)
	switch {
	case noServer(report):
		h.logChange(ctx, slog.LevelInfo, "start", "no_server", who, report)
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "no_server"})
		return
	case state == Unknown:
		h.logChange(ctx, slog.LevelWarn, "start", "status_unknown", who, report)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "status_unknown"})
		return
	case state == Stopping:
		h.logChange(ctx, slog.LevelInfo, "start", "refused_stopping", who, report)
		writeJSON(w, http.StatusConflict, map[string]string{"code": "stopping"})
		return
	case report.Host.State != "stopped":
		h.logChange(ctx, slog.LevelInfo, "start", "unchanged", who, report)
		writeJSON(w, http.StatusOK, h.answer(report, state))
		return
	}
	current, err := h.Change.Start(ctx)
	httpStatus := http.StatusAccepted
	switch {
	case errors.Is(err, control.ErrStartedElsewhere):
		// Another start, such as the other site environment's, got there
		// first: there is nothing left to start, and the host is starting.
		h.logChange(ctx, slog.LevelInfo, "start", "started_elsewhere", who, report, "now", current)
		httpStatus = http.StatusOK
	case errors.Is(err, control.ErrNotStopped):
		// EC2 refused the start for the host's state, and a second look found
		// it neither starting nor running, or couldn't read it.
		level := slog.LevelInfo
		if err != control.ErrNotStopped {
			level = slog.LevelWarn
		}
		h.logChange(ctx, level, "start", "refused_stopping", who, report, "now", current, "err", err.Error())
		writeJSON(w, http.StatusConflict, map[string]string{"code": "stopping"})
		return
	case err != nil:
		h.logChange(ctx, slog.LevelError, "start", "failed", who, report, "err", err.Error())
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "start_failed"})
		return
	default:
		h.logChange(ctx, slog.LevelInfo, "start", "started", who, report, "now", current)
	}
	// The answer is the status from here: EC2's state after the start, with
	// the checks that only a running host gets not taken. EC2 gives the new
	// start time only when the host is next described, so a host it already
	// reports running (started by someone else meanwhile) is still starting
	// until the next status says otherwise.
	started := status.Report{ObservedAt: h.now().UTC()}
	started.Host.State, started.Host.Reason = current, "observed"
	started.SSM.State, started.HTTPS.State, started.Stop.State = "not_checked", "not_checked", "not_checked"
	state = State(started)
	if current == "running" {
		state = Starting
	}
	writeJSON(w, httpStatus, h.answer(started, state))
}

// POST /server/stop shuts Foundry down and powers off a running host.
// The Member must confirm {"nobody_playing": true} even at zero users.
// A host already stopped or stopping, or with a stop under way, is left as
// it is. A host still starting is refused until it is running.
func (h *Handler) stop(w http.ResponseWriter, r *http.Request) {
	who := h.whoAsked(r)
	if !confirmed(w, r) {
		h.logAsked(r.Context(), slog.LevelInfo, "stop", "confirmation_required", who)
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "confirmation_required"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ChangeTimeout)
	defer cancel()
	report := observeForChange(ctx, h.Status.Observe)
	state := State(report)
	switch {
	case noServer(report):
		h.logChange(ctx, slog.LevelInfo, "stop", "no_server", who, report)
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "no_server"})
		return
	case state == Unknown || (report.Host.State == "running" && report.Host.LaunchTime.IsZero()):
		// Without the stop recorded on a running host, a second one could
		// overlap the first; and without a start time to place it against,
		// the status couldn't follow this one. Nothing is sent.
		h.logChange(ctx, slog.LevelWarn, "stop", "status_unknown", who, report)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "status_unknown"})
		return
	case state == Stopped || state == Stopping:
		h.logChange(ctx, slog.LevelInfo, "stop", "unchanged", who, report)
		writeJSON(w, http.StatusOK, h.answer(report, state))
		return
	case report.Host.State != "running":
		h.logChange(ctx, slog.LevelInfo, "stop", "refused_starting", who, report)
		writeJSON(w, http.StatusConflict, map[string]string{"code": "starting"})
		return
	}
	by := status.StopByOther
	if h.signedBySite(r) {
		by = status.StopByLobby
	}
	command, err := h.Change.Stop(ctx, "Stop requested through The Lobby", by)
	if errors.Is(err, control.ErrAgentOffline) {
		h.logChange(ctx, slog.LevelInfo, "stop", "refused_agent_offline", who, report)
		writeJSON(w, http.StatusConflict, map[string]string{"code": "agent_offline"})
		return
	}
	if !h.logStop(ctx, who, report, command, err) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "stop_failed"})
		return
	}
	sent := report
	sent.ObservedAt = h.now().UTC()
	sent.Stop = status.StopObservation{Observation: status.Observation{State: "in_progress", Reason: "sent"}, RequestedAt: sent.ObservedAt}
	writeJSON(w, http.StatusAccepted, h.answer(sent, State(sent)))
}

// logStop logs how sending a stop went, and says whether it was sent.
func (h *Handler) logStop(ctx context.Context, who asker, report status.Report, command string, err error) bool {
	switch {
	case errors.Is(err, control.ErrStopNotRecorded):
		// The stop is under way, but until the host powers off the status
		// can't show it, nor hold off a second stop.
		h.logChange(ctx, slog.LevelError, "stop", "sent_not_recorded", who, report, "command_id", command, "err", err.Error())
	case err != nil:
		h.logChange(ctx, slog.LevelError, "stop", "failed", who, report, "err", err.Error())
		return false
	default:
		h.logChange(ctx, slog.LevelInfo, "stop", "sent", who, report, "command_id", command)
	}
	return true
}

// stopsKnown says whether the stop recorded on the host since EC2 last
// started it was read.
func stopsKnown(report status.Report) bool {
	switch report.Stop.State {
	case "none", "in_progress", "succeeded", "failed":
		return true
	}
	return false
}

// confirmed reads the stop's body: a JSON object of at most 1 KiB whose
// nobody_playing is true. Any other field is ignored.
func confirmed(w http.ResponseWriter, r *http.Request) bool {
	var body struct {
		NobodyPlaying *bool `json:"nobody_playing"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxConfirmation))
	if err := decoder.Decode(&body); err != nil || body.NobodyPlaying == nil || !*body.NobodyPlaying {
		return false
	}
	// Nothing may follow the object.
	if _, err := decoder.Token(); err != io.EOF {
		return false
	}
	return true
}

func (h *Handler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

// asker is who asked for a change: the caller AWS verified, and the Member
// the site names when that caller is the site's own role.
type asker struct {
	caller, member string
}

// whoAsked reads the caller from the Function URL's request context, which
// AWS fills in after checking the request's signature. A request without one
// (on a developer's computer) has the caller "local". The Member header is
// believed only from the site's role, and only as a plain email address.
func (h *Handler) whoAsked(r *http.Request) asker {
	who := asker{caller: lambdaurl.CallerARN(r.Context())}
	if who.caller == "" {
		return asker{caller: "local"}
	}
	if h.SiteSession != "" && strings.HasPrefix(who.caller, h.SiteSession) {
		who.member = member(r.Header.Get("X-Lobby-Member"))
	}
	return who
}

// member is the Member the site names, or "unreadable" for anything that is
// not a plain email address.
func member(value string) string {
	if len(value) > 254 || strings.Count(value, "@") != 1 || strings.IndexFunc(value, func(c rune) bool { return c > unicode.MaxASCII || unicode.IsSpace(c) || unicode.IsControl(c) }) >= 0 {
		return "unreadable"
	}
	return value
}

// siteRolePattern is an IAM role ARN; the role's path, if any, is not part of
// its session ARNs.
var siteRolePattern = regexp.MustCompile(`^arn:aws:iam::([0-9]{12}):role/(?:[\w+=,.@-]+/)*([\w+=,.@-]{1,64})$`)

// SiteSession turns the site role's ARN, FOUNDRY_SITE_ROLE_ARN, into the start
// of the session ARNs AWS reports for requests that role signed:
// arn:aws:sts::<account>:assumed-role/<name>/. Empty stays empty.
func SiteSession(roleARN string) (string, error) {
	if roleARN == "" {
		return "", nil
	}
	match := siteRolePattern.FindStringSubmatch(roleARN)
	if match == nil {
		return "", errors.New("FOUNDRY_SITE_ROLE_ARN must be an IAM role ARN such as arn:aws:iam::123456789012:role/site-dev-server")
	}
	return "arn:aws:sts::" + match[1] + ":assumed-role/" + match[2] + "/", nil
}

func (h *Handler) logChange(ctx context.Context, level slog.Level, action, outcome string, who asker, report status.Report, extra ...any) {
	attributes := []any{
		"host", report.Host.State, "host_reason", report.Host.Reason,
		"stop", report.Stop.State, "stop_reason", report.Stop.Reason,
	}
	if outcome == "failed" || outcome == "sent_not_recorded" {
		// Separate dimension sets let one alarm per function count every action.
		attributes = append(attributes, "Action", action)
		attributes = append(attributes, h.countOne("ChangeFailed", []string{"Action"}, []string{"FunctionName"})...)
	}
	h.logAsked(ctx, level, action, outcome, who, append(attributes, extra...)...)
}

// countOne returns the log attributes that make CloudWatch count one of metric
// under each set of dimensions (embedded metric format). It names the function
// itself; the line must carry any other dimension.
func (h *Handler) countOne(metric string, dimensions ...[]string) []any {
	return []any{
		"FunctionName", cmp.Or(h.FunctionName, "local"), metric, 1,
		"_aws", map[string]any{
			"Timestamp": h.now().UnixMilli(),
			"CloudWatchMetrics": []map[string]any{{
				"Namespace":  "Foundry",
				"Dimensions": dimensions,
				"Metrics":    []map[string]string{{"Name": metric, "Unit": "Count"}},
			}},
		},
	}
}

// logAsked writes a change's log line with who asked, for a change refused
// before the host was observed too.
func (h *Handler) logAsked(ctx context.Context, level slog.Level, action, outcome string, who asker, extra ...any) {
	attributes := []any{"outcome", outcome, "caller", who.caller}
	if who.member != "" {
		attributes = append(attributes, "member", who.member)
	}
	h.Log.Log(ctx, level, action, append(attributes, extra...)...)
}

// logReport writes one line per observation, with the reasons the answer
// leaves out. An unreadable host or a certificate due for renewal warrants
// a warning. The Member is never logged for a read.
func (h *Handler) logReport(ctx context.Context, report status.Report, state string) {
	level := slog.LevelInfo
	if report.Host.State == "unknown" {
		level = slog.LevelWarn
	}
	attributes := append([]any{"state", state}, observed(report)...)
	if report.CertificateRenewalDue() {
		level = slog.LevelWarn
		attributes = append(attributes, "certificate", "renewal_due")
	}
	h.Log.Log(ctx, level, "status", attributes...)
}

// observed is what one observation saw, as log attributes. It leaves the
// connected count and the open world out.
func observed(report status.Report) []any {
	attributes := []any{
		"host", report.Host.State, "host_reason", report.Host.Reason,
		"agent", report.SSM.State, "agent_reason", report.SSM.Reason,
		"foundry", report.HTTPS.State, "foundry_reason", report.HTTPS.Reason,
		"stop", report.Stop.State, "stop_reason", report.Stop.Reason,
	}
	if report.SSM.LastPingAt != nil {
		attributes = append(attributes, "agent_last_ping", report.SSM.LastPingAt.Format(time.RFC3339))
	}
	if report.HTTPS.HTTPStatus != 0 {
		attributes = append(attributes, "foundry_http_status", report.HTTPS.HTTPStatus)
	}
	if expires := report.HTTPS.CertificateExpires; expires != nil {
		attributes = append(attributes, "certificate_expires", expires.UTC().Format(time.RFC3339))
	}
	return attributes
}

// logRequests writes one line per request. It logs the route pattern, not the
// path, and no headers, so nothing a caller sends reaches the logs.
func (h *Handler) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(recorder, r)
		h.Log.Info("request", "method", r.Method, "route", r.Pattern, "status", recorder.status, "ms", time.Since(start).Milliseconds())
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if !s.wroteHeader {
		s.status, s.wroteHeader = code, true
	}
	s.ResponseWriter.WriteHeader(code)
}

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}
