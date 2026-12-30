package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/CraigDevJohnson/foundry/internal/status"
)

// idleStopAfter is how long a running host may have nobody connected, or no
// world open, before the idle check stops it (ADR 0009).
const idleStopAfter = 60 * time.Minute

// idleVerdict is what one observation says about whether anyone uses the host.
type idleVerdict string

const (
	// verdictOff: the host is not running, so there is nothing to stop.
	verdictOff idleVerdict = "off"
	// verdictStopping: a stop is under way.
	verdictStopping idleVerdict = "stopping"
	// verdictBusy: at least one user is connected.
	verdictBusy idleVerdict = "busy"
	// verdictIdle: nobody is connected, or no world is open to connect to.
	verdictIdle idleVerdict = "idle"
	// verdictUnreadable: the observation can't tell. It never counts as idle.
	verdictUnreadable idleVerdict = "unreadable"
)

// classifyIdle gives one observation its verdict. A stop that could not be read
// may be under way, and a host without a start time has no launch to tie a
// timer to, so neither is ever idle, as POST /server/stop refuses both.
func classifyIdle(report status.Report) idleVerdict {
	switch {
	case report.Host.State == "unknown":
		return verdictUnreadable
	case report.Host.State != "running":
		return verdictOff
	case stopUnderWay(report):
		return verdictStopping
	case report.Host.Users != nil && *report.Host.Users > 0:
		return verdictBusy
	case !stopsKnown(report) || report.Host.LaunchTime.IsZero():
		return verdictUnreadable
	case report.Host.Users != nil || report.Host.NoWorld || noJoinPage(report.HTTPS):
		return verdictIdle
	}
	return verdictUnreadable
}

// noJoinPage says whether the join page gave a definite answer other than 200,
// so nobody can join: nginx answers 502 while Foundry is down. Foundry answers
// 200 with no world open (#106), which only the host's sample can tell.
func noJoinPage(page status.HTTPSObservation) bool {
	return page.State == "unexpected_response" && page.Reason == "unexpected_status" && page.HTTPStatus != 0 && page.HTTPStatus != http.StatusOK
}

// idleTimer is the host's idle timer as one observation found it.
type idleTimer struct {
	// since is when this launch went idle. Zero means no timer runs.
	since time.Time
	// unread means EC2 did not show the host's tags, which may hold a timer.
	unread bool
}

// readIdleTimer counts from the latest stop asked for in this launch when that
// is later than the tag, so a stop that failed is tried again only after
// another full idleStopAfter. In the same way it counts from the last time the
// host saw somebody connected, who may have come and gone between two checks or
// while the schedule was off.
func readIdleTimer(report status.Report) idleTimer {
	timer := idleTimer{since: report.Host.IdleSince, unread: report.Host.State == "unknown"}
	if !timer.since.IsZero() && report.Stop.RequestedAt.After(timer.since) {
		timer.since = report.Stop.RequestedAt
	}
	if !timer.since.IsZero() && report.Host.LastBusy.After(timer.since) {
		timer.since = report.Host.LastBusy
	}
	return timer
}

// idleAction is the one thing an idle check does.
type idleAction string

const (
	idleNothing    idleAction = "none"
	idleStartTimer idleAction = "start_timer"
	idleClearTimer idleAction = "clear_timer"
	idleSendStop   idleAction = "send_stop"
)

// nextIdleAction decides what a check does with its verdict at now.
func nextIdleAction(verdict idleVerdict, timer idleTimer, now time.Time) idleAction {
	switch verdict {
	case verdictIdle:
		if timer.since.IsZero() {
			return idleStartTimer
		}
		if now.Sub(timer.since) >= idleStopAfter {
			return idleSendStop
		}
	case verdictBusy, verdictUnreadable:
		if timer.unread || !timer.since.IsZero() {
			return idleClearTimer
		}
	}
	return idleNothing
}

// idleStopAt is when the idle check will stop the host if nobody joins. There
// is one only while this observation itself finds the host idle.
func idleStopAt(report status.Report) (time.Time, bool) {
	timer := readIdleTimer(report)
	if timer.since.IsZero() || !stopsKnown(report) {
		return time.Time{}, false
	}
	if classifyIdle(report) != verdictIdle {
		return time.Time{}, false
	}
	return timer.since.Add(idleStopAfter), true
}

func (h *Handler) keepOn(w http.ResponseWriter, r *http.Request) {
	if !h.signedBySite(r) {
		notFound(w, r)
		return
	}
	requested := h.now().UTC()
	ctx, cancel := context.WithTimeout(r.Context(), ChangeTimeout)
	defer cancel()
	who := h.whoAsked(r)
	report := observeForChange(ctx, h.Status.ObserveWithoutRetry)
	state := State(report)
	_, hasIdleStop := idleStopAt(report)
	switch {
	case noServer(report):
		h.logChange(ctx, slog.LevelInfo, "keep_on", "no_server", who, report)
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "no_server"})
		return
	case state == Unknown:
		h.logChange(ctx, slog.LevelWarn, "keep_on", "status_unknown", who, report)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "status_unknown"})
		return
	case !hasIdleStop:
		h.logChange(ctx, slog.LevelInfo, "keep_on", "refused_not_idle", who, report)
		writeJSON(w, http.StatusConflict, map[string]string{"code": "not_idle"})
		return
	}
	if err := h.Change.KeepOn(ctx, requested); err != nil {
		h.logChange(ctx, slog.LevelError, "keep_on", "failed", who, report, "err", err.Error())
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "keep_on_failed"})
		return
	}
	h.logChange(ctx, slog.LevelInfo, "keep_on", "kept_on", who, report)
	answer := h.statusAnswer(report, state, true)
	answer.IdleStopAt = requested.Add(idleStopAfter).Format(time.RFC3339)
	writeJSON(w, http.StatusOK, answer)
}

// CheckIdle runs one scheduled idle check: it observes the host once and does
// at most one thing about it. It reports every failure through its log lines
// and their metrics, never as an error, because Lambda runs a failed scheduled
// event again and a second run could send a second stop.
func (h *Handler) CheckIdle(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, ChangeTimeout)
	defer cancel()
	report := observeForChange(ctx, h.Status.Observe)
	verdict := classifyIdle(report)
	action := nextIdleAction(verdict, readIdleTimer(report), report.ObservedAt)
	var err error
	switch action {
	case idleStartTimer:
		err = h.Change.RecordIdleSince(ctx, report.ObservedAt)
	case idleClearTimer:
		err = h.Change.RecordIdleSince(ctx, time.Time{})
	case idleSendStop:
		// The timer restarts before the stop is sent, so a stop that fails in
		// any way, even one sent but never recorded, is tried again only after
		// another idleStopAfter. Without the restart no stop is sent.
		if err = h.Change.RecordIdleSince(ctx, report.ObservedAt); err != nil {
			break
		}
		command, stopErr := h.Change.Stop(ctx, "Stop sent by the idle check: nobody connected", status.StopByIdle)
		// Nobody reads a refusal here, so an offline agent is a failure too.
		h.logStop(ctx, asker{caller: "idle-stop"}, report, command, stopErr)
	}
	h.logIdleCheck(ctx, report, verdict, action, err)
}

// logIdleCheck writes one line per idle check. A check that could not tell
// whether the host is idle, or could not write its timer, counts one
// IdleCheckFailed. An unanswering join page is expected while the host boots.
func (h *Handler) logIdleCheck(ctx context.Context, report status.Report, verdict idleVerdict, action idleAction, err error) {
	level := slog.LevelInfo
	attributes := append([]any{"verdict", string(verdict), "action", string(action)}, observed(report)...)
	if err != nil || (verdict == verdictUnreadable && !booting(report)) {
		level = slog.LevelWarn
		attributes = append(attributes, h.countOne("IdleCheckFailed", []string{"FunctionName"})...)
	}
	if err != nil {
		level = slog.LevelError
		attributes = append(attributes, "err", err.Error())
	}
	h.Log.Log(ctx, level, "idle_check", attributes...)
}
