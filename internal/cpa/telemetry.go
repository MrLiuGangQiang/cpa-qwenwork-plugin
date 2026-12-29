package cpa

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginabi"
	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

const historyDays = 30
const auditLimit = 200

var statsZone = time.FixedZone("CST", 8*3600)

// Never persist the host ID (which can itself be an email or a file path).
func statsKey(id string) string {
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:10])
}

type counters struct {
	Requests int64 `json:"requests"`
	Failed   int64 `json:"failed"`
	Limited  int64 `json:"limited"`
	Reported int64 `json:"reported"`
	Tokens   int64 `json:"tokens"`
}

func (c *counters) add(status int, tokens *int64) {
	c.Requests++
	if status < 200 || status >= 300 {
		c.Failed++
	}
	if status == 429 {
		c.Limited++
	}
	if tokens != nil {
		c.Reported++
		c.Tokens += *tokens
	}
}

type balanceSample struct {
	At          time.Time `json:"at"`
	Balance     float64   `json:"balance"`
	Peak        float64   `json:"peak"`
	Decrease    float64   `json:"decrease"`
	Shared      bool      `json:"shared"`
	Comparisons int       `json:"comparisons"`
}

type usageDay struct {
	Accounts map[string]counters      `json:"accounts"`
	Models   map[string]counters      `json:"models"`
	Credits  map[string]balanceSample `json:"credits"`
}

type auditEvent struct {
	At      time.Time `json:"at"`
	Action  string    `json:"action"`
	Subject string    `json:"subject,omitempty"`
	Status  int       `json:"status"`
}

type historyData struct {
	Days   map[string]*usageDay `json:"days"`
	Events []auditEvent         `json:"events"`
}

// Only aggregate numbers, model IDs and fixed action names reach disk. Never
// store requests, raw errors, headers, login state, credentials or user labels.
type historyStore struct {
	mu           sync.Mutex
	writeMu      sync.Mutex
	data         historyData
	path         string
	timer        *time.Timer
	dirty        bool
	closed       bool
	storageError bool
	day          string
}

func historyPath() string {
	dir := os.Getenv("CPA_QWENWORK_DATA_DIR")
	if dir == "" {
		root, err := os.UserConfigDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(root, "cpa-qwenwork")
	}
	return filepath.Join(dir, "history.json")
}

func (s *historyStore) open(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path != "" || s.storageError {
		return
	}
	if path == "" {
		s.storageError = true
		return
	}
	var saved historyData
	raw, err := os.ReadFile(path)
	if !errors.Is(err, os.ErrNotExist) && (err != nil || json.Unmarshal(raw, &saved) != nil || saved.Days == nil) {
		// Don't clobber an unreadable history file.
		s.storageError = true
		return
	}
	if len(saved.Events) > auditLimit {
		saved.Events = saved.Events[len(saved.Events)-auditLimit:]
	}
	s.path = path
	s.data = saved
	s.pruneLocked(time.Now())
}

func (s *historyStore) pruneLocked(now time.Time) {
	if s.data.Days == nil {
		s.data.Days = make(map[string]*usageDay)
	}
	today := now.In(statsZone).Format(time.DateOnly)
	if today <= s.day {
		return
	}
	s.day = today
	oldest := now.In(statsZone).AddDate(0, 0, 1-historyDays).Format(time.DateOnly)
	for k, d := range s.data.Days {
		if k < oldest || k > today || d == nil || d.Accounts == nil || d.Models == nil || d.Credits == nil {
			delete(s.data.Days, k)
		}
	}
}

func (s *historyStore) todayLocked(now time.Time) *usageDay {
	s.pruneLocked(now)
	if s.data.Days[s.day] == nil {
		s.data.Days[s.day] = &usageDay{Accounts: map[string]counters{}, Models: map[string]counters{}, Credits: map[string]balanceSample{}}
	}
	return s.data.Days[s.day]
}

func (s *historyStore) changeLocked() {
	s.dirty = true
	if s.path != "" && !s.closed && s.timer == nil {
		s.timer = time.AfterFunc(2*time.Second, s.flush)
	}
}

func (s *historyStore) close() {
	s.mu.Lock()
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
	}
	s.mu.Unlock()
	s.flush()
}

func (s *historyStore) flush() {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	s.timer = nil
	if !s.dirty || s.path == "" {
		s.mu.Unlock()
		return
	}
	path := s.path
	data, err := json.Marshal(s.data)
	s.dirty = false
	s.mu.Unlock()
	if err == nil {
		err = writeHistory(path, data)
	}
	s.mu.Lock()
	s.storageError = err != nil
	s.dirty = s.dirty || err != nil
	s.mu.Unlock()
}

func writeHistory(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".history-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func (s *historyStore) audit(action, id string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.pruneLocked(now)
	events := append(s.data.Events, auditEvent{now, action, statsKey(id), status})
	if len(events) > auditLimit {
		events = events[len(events)-auditLimit:]
	}
	s.data.Events = events
	s.changeLocked()
}

// snapshot returns the largest observed daily peak in the retained window.
func (s *historyStore) snapshot(id string, remaining float64, shared bool, now time.Time) float64 {
	if id == "" || remaining < 0 || math.IsNaN(remaining) || math.IsInf(remaining, 0) {
		return 0
	}
	key := statsKey(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	day := s.todayLocked(now)
	sample := day.Credits[key]
	var prev balanceSample
	peak := remaining
	for _, d := range s.data.Days {
		last := d.Credits[key]
		if last.Shared == shared {
			peak = max(peak, last.Peak, last.Balance)
		}
		if last.At.After(prev.At) {
			prev = last
		}
	}
	// Several sequential observations can share the same clock tick on Windows.
	if now.Before(prev.At) {
		return peak
	}
	if prev.Shared != shared {
		sample = balanceSample{}
	}
	if !prev.At.IsZero() && prev.Shared == shared && now.Sub(prev.At) <= 24*time.Hour {
		sample.Decrease += math.Max(0, prev.Balance-remaining)
		sample.Comparisons++
	}
	sample.At, sample.Balance, sample.Shared = now, remaining, shared
	sample.Peak = max(sample.Peak, remaining)
	day.Credits[key] = sample
	s.changeLocked()
	return peak
}

func (s *historyStore) record(id, model string, status int, tokens *int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	day := s.todayLocked(time.Now())
	key := statsKey(id)
	if key == "" {
		key = "unknown"
	}
	// Keep the number of buckets bounded even with invalid client model IDs.
	if _, seen := day.Models[model]; !seen && (len(day.Models) >= 256 || len(model) > 160 || model == "") {
		model = "(other)"
	}
	accountStats, modelStats := day.Accounts[key], day.Models[model]
	accountStats.add(status, tokens)
	modelStats.add(status, tokens)
	day.Accounts[key], day.Models[model] = accountStats, modelStats
	s.changeLocked()
}

func (s *historyStore) report(audit bool) pluginapi.ManagementResponse {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(time.Now())
	result := map[string]any{"storage_error": s.storageError, "today": s.day}
	if audit {
		result["events"] = s.data.Events
	} else {
		result["days"] = s.data.Days
	}
	return managementJSONResponse(http.StatusOK, result)
}

// Streaming usage is cumulative. Keep the last reported value, never add chunks.
func reportedTokens(raw []byte) *int64 {
	if !bytes.Contains(raw, []byte(`"usage"`)) {
		return nil
	}
	raw = bytes.TrimSpace(raw)
	raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("data:")))
	var body struct {
		Usage *struct {
			Total      *int64 `json:"total_tokens"`
			Prompt     *int64 `json:"prompt_tokens"`
			Completion *int64 `json:"completion_tokens"`
			Input      *int64 `json:"input_tokens"`
			Output     *int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(raw, &body) != nil || body.Usage == nil {
		return nil
	}
	u := body.Usage
	if u.Total != nil && *u.Total >= 0 {
		return u.Total
	}
	if u.Prompt == nil && u.Completion == nil {
		u.Prompt, u.Completion = u.Input, u.Output
	}
	if u.Prompt == nil || u.Completion == nil || *u.Prompt < 0 || *u.Completion < 0 {
		return nil
	}
	total := *u.Prompt + *u.Completion
	if total < 0 {
		return nil
	}
	return &total
}

func (p *Plugin) finishExecution(id, model string, err error, tokens *int64) {
	status := http.StatusOK
	retry := 0
	if err != nil {
		status = http.StatusBadGateway
		var detail *pluginabi.Error
		if errors.As(err, &detail) {
			if detail.HTTPStatus != 0 {
				status = detail.HTTPStatus
			}
			retry = detail.RetryAfterSeconds
		}
	}
	if status == 400 || status == 404 || len(model) > 160 {
		model = "(other)"
	}
	p.history.record(id, model, status, tokens)
	p.routing.result(id, status, retry, p.Config().CooldownSeconds)
}
