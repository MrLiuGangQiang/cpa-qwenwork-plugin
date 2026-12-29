package cpa

import (
	"cmp"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginabi"
	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

// No credential reads, network requests or retries inside scheduler.pick.
// CPA supplies eligible candidates and remains responsible for request dispatch.
type routeHealth struct {
	cooldown  time.Time
	failedAt  time.Time
	failures  int
	observed  time.Time
	remaining float64
	exhausted bool
	lastPick  uint64
}

type routingState struct {
	mu       sync.Mutex
	accounts map[string]routeHealth
	sequence uint64
}

func (r *routingState) result(id string, status, retry, cooldown int) {
	if id == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.accounts == nil {
		r.accounts = map[string]routeHealth{}
	}
	h := r.accounts[id]
	now := time.Now()
	switch {
	case status == 429:
		if retry <= 0 {
			retry = cooldown
		}
		until := now.Add(time.Duration(retry) * time.Second)
		if until.After(h.cooldown) {
			h.cooldown = until
		}
	case status >= 500 || status == 401 || status == 403:
		if now.Sub(h.failedAt) > 5*time.Minute {
			h.failures = 0
		}
		h.failures++
		h.failedAt = now
	case status >= 200 && status < 300:
		h.failures = 0
	}
	r.accounts[id] = h
}

func (r *routingState) observe(id string, q *accountQuotaSummary, now time.Time) {
	if id == "" || q == nil || q.CreditRemaining == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.accounts == nil {
		r.accounts = map[string]routeHealth{}
	}
	h := r.accounts[id]
	h.remaining = *q.CreditRemaining
	h.exhausted = q.Exceeded || h.remaining <= 0
	h.observed = now
	r.accounts[id] = h
}

func (r *routingState) health(id string) (string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.accounts[id]
	until := ""
	if time.Until(h.cooldown) > 0 {
		until = h.cooldown.Format(time.RFC3339)
	}
	if time.Since(h.failedAt) > 5*time.Minute {
		h.failures = 0
	}
	return until, h.failures
}

func (p *Plugin) handleSchedulerPick(raw []byte) (any, error) {
	cfg := p.Config()
	var req pluginapi.SchedulerPickRequest
	var pass pluginapi.SchedulerPickResponse
	if !cfg.useScheduler() {
		return pass, nil
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if len(req.Candidates) == 0 {
		return pass, nil
	}
	for _, c := range req.Candidates {
		if !strings.EqualFold(firstNonEmpty(c.Provider, req.Provider), ProviderID) {
			return pass, nil
		}
	}
	r := &p.routing
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.accounts == nil {
		r.accounts = map[string]routeHealth{}
	}
	now := time.Now()
	var selected string
	type rank struct {
		priority, penalty int
		balance           float64
		lastPick          uint64
	}
	var best rank
	var retryAt time.Time
	for _, c := range req.Candidates {
		if c.ID == "" || c.Metadata["disabled"] == true || c.Metadata["unavailable"] == true {
			continue
		}
		switch strings.ToLower(c.Status) {
		case "disabled", "unavailable", "revoked", "invalid":
			continue
		}
		h := r.accounts[c.ID]
		if until := h.cooldown; until.After(now) {
			if retryAt.IsZero() || until.Before(retryAt) {
				retryAt = until
			}
			continue
		}
		balance := 0.0
		if now.Sub(h.observed) < time.Hour {
			if h.exhausted {
				continue
			}
			if cfg.Scheduler == "credits" {
				balance = h.remaining
			}
		}
		penalty := 0
		if now.Sub(h.failedAt) < 5*time.Minute && h.failures >= 2 {
			penalty = h.failures
		}
		// Respect host priority first; ties favour the least recently picked candidate.
		candidate := rank{c.Priority, penalty, balance, h.lastPick}
		if selected == "" || cmp.Or(
			cmp.Compare(candidate.priority, best.priority),
			cmp.Compare(best.penalty, candidate.penalty),
			cmp.Compare(candidate.balance, best.balance),
			cmp.Compare(best.lastPick, candidate.lastPick),
		) > 0 {
			selected, best = c.ID, candidate
		}
	}
	if selected == "" {
		reject := pluginapi.SchedulerPickResponse{Handled: true, Reject: true, RejectCode: "auth_unavailable", RejectHTTPStatus: 503, RejectReason: "暂无可用的千问办公账号，请检查账号状态与额度"}
		if !retryAt.IsZero() {
			reject.RejectHTTPStatus = 429
			reject.RejectReason = "千问办公账号冷却中，请稍后再试"
			reject.RejectRetryAfterSeconds = int(math.Ceil(retryAt.Sub(now).Seconds()))
		}
		return reject, nil
	}
	h := r.accounts[selected]
	r.sequence++
	h.lastPick = r.sequence
	r.accounts[selected] = h
	return pluginapi.SchedulerPickResponse{Handled: true, AuthID: selected}, nil
}

func upstreamError(resp *http.Response, body []byte, cooldown int) *pluginabi.Error {
	err := pluginabi.NewError("upstream_error", truncate(string(body), 600), resp.StatusCode)
	err.Retryable = resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
	if resp.StatusCode == http.StatusTooManyRequests {
		retry := strings.TrimSpace(resp.Header.Get("Retry-After"))
		seconds, parseSeconds := strconv.Atoi(retry)
		if parseSeconds != nil {
			seconds = 0
		}
		if date, parseErr := http.ParseTime(retry); parseErr == nil {
			seconds = int(math.Ceil(time.Until(date).Seconds()))
		}
		if seconds <= 0 {
			seconds = cooldown
		}
		err.RetryAfterSeconds = min(seconds, 2147483647)
	}
	return err
}
