package cpa

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginabi"
	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

func useMockClient(t *testing.T, fn func(*http.Request) (int, string)) {
	t.Helper()
	old := httpClient
	t.Cleanup(func() { httpClient = old })
	httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		status, body := fn(req)
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Request: req, Header: http.Header{}}, nil
	})}
}

func TestPanelReleaseCheck(t *testing.T) {
	p := NewPlugin(nil)
	defer p.cancel()
	hits := 0
	tag := "v999.10.1"
	useMockClient(t, func(req *http.Request) (int, string) {
		hits++
		if req.Method != "GET" || req.URL.String() != releaseEndpoint || req.Header.Get("Authorization") != "" || req.Header.Get("X-Management-Key") != "" {
			t.Fatal("unexpected release request")
		}
		return 200, fmt.Sprintf(`{"tag_name":%q,"body":"Release notes"}`, tag)
	})
	check := func(force bool) releaseInfo {
		var q url.Values
		if force {
			q = url.Values{"refresh": {"1"}}
		}
		r := managementCall(t, p, "GET", managementBasePath+"/updates", q, nil)
		var data releaseInfo
		if r.StatusCode != 200 || json.Unmarshal(r.Body, &data) != nil {
			t.Fatalf("check failed: %s", r.Body)
		}
		return data
	}
	if data := check(false); !data.Available || data.Current != Version || data.Notes != "Release notes" || data.Latest != tag {
		t.Fatal(data)
	}
	check(false)
	check(true)
	if hits != 1 {
		t.Fatalf("cache missed: %d hits", hits)
	}
	p.updates.lastAttempt = time.Now().Add(-time.Minute)
	tag = "v" + Version
	if check(true).Available || hits != 2 {
		t.Fatal("forced refresh failed")
	}
	p.updates.lastAttempt = time.Now().Add(-7 * time.Hour)
	p.updates.last.Checked = p.updates.lastAttempt
	tag = "v0.0.1"
	if check(false).Available || hits != 3 {
		t.Fatal("expired cache or downgrade")
	}
	p.updates.lastAttempt = time.Time{}
	tag = "v0.0.1-beta"
	if p.checkUpdate(true).StatusCode != 502 {
		t.Fatal("invalid stable version accepted")
	}
}

func TestSchedulerScopePolicyAndCooldown(t *testing.T) {
	t.Setenv("CPA_QWENWORK_DATA_DIR", t.TempDir())
	p := NewPlugin(nil)
	defer p.cancel()
	defer p.history.close()
	pick := func(candidates ...pluginapi.SchedulerAuthCandidate) pluginapi.SchedulerPickResponse {
		result, err := p.HandleMethod(pluginabi.MethodSchedulerPick, marshalQwenWorkTest(t, pluginapi.SchedulerPickRequest{Provider: ProviderID, Candidates: candidates}))
		if err != nil {
			t.Fatal(err)
		}
		return result.(pluginapi.SchedulerPickResponse)
	}
	a, b := pluginapi.SchedulerAuthCandidate{ID: "a", Provider: ProviderID}, pluginapi.SchedulerAuthCandidate{ID: "b", Provider: ProviderID}
	if pick(a, b).Handled {
		t.Fatal("must be opt-in")
	}
	register := func(mode string) {
		rpc, err := p.HandleMethod(pluginabi.MethodPluginRegister, marshalQwenWorkTest(t, map[string][]byte{"config_yaml": []byte("account_scheduler: " + mode + "\ncooldown_seconds: 75")}))
		if err != nil || !rpc.(rpcRegistration).Capabilities.Scheduler {
			t.Fatal("scheduler not advertised")
		}
	}
	register("round_robin")
	if pick(a, pluginapi.SchedulerAuthCandidate{ID: "c", Provider: "another"}).Handled {
		t.Fatal("intercepted mixed providers")
	}
	if pick(a, b).AuthID != "a" || pick(a, b).AuthID != "b" || pick(b, a).AuthID != "a" {
		t.Fatal("not round robin")
	}
	balance := func(id string, n float64, at time.Time) {
		p.routing.observe(id, &accountQuotaSummary{CreditRemaining: &n}, at)
	}
	register("credits")
	balance("a", 10, time.Now())
	balance("b", 90, time.Now())
	if pick(a, b).AuthID != "b" {
		t.Fatal("did not rank by remaining")
	}
	a.Priority = 1
	if pick(a, b).AuthID != "a" {
		t.Fatal("ignored CPA priority")
	}
	a.Priority = 0
	p.routing.result("b", 502, 0, 75)
	p.routing.result("b", 503, 0, 75)
	if pick(a, b).AuthID != "a" {
		t.Fatal("repeated errors should reduce rank")
	}
	p.routing.result("b", 200, 0, 75)
	if pick(a, b).AuthID != "b" {
		t.Fatal("failure penalty not cleared")
	}
	p.routing.result("b", 429, 120, 75)
	p.routing.result("b", 429, 0, 75)
	if pick(a, b).AuthID != "a" {
		t.Fatal("picked a cooling candidate")
	}
	balance("a", 0, time.Now())
	blocked := pick(a, b)
	if !blocked.Reject || !blocked.Handled || blocked.RejectHTTPStatus != 429 || blocked.RejectRetryAfterSeconds < 115 {
		t.Fatalf("bad cooldown: %+v", blocked)
	}
	balance("a", 0, time.Now().Add(-2*time.Hour))
	if pick(a, b).AuthID != "a" {
		t.Fatal("stale balance blocked account")
	}
	a.Status = "disabled"
	if !pick(a).Reject {
		t.Fatal("disabled candidate")
	}
}

func TestHistorySnapshotsPersistencePrivacyAndConcurrency(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CPA_QWENWORK_DATA_DIR", dir)
	p := NewPlugin(nil)
	if _, err := p.HandleMethod(pluginabi.MethodPluginRegister, nil); err != nil {
		t.Fatal(err)
	}
	id := "private-account@example.org"
	then := time.Now().Add(-time.Hour)
	p.history.snapshot(id, 110, false, then)
	p.history.snapshot(id, 90, false, then.Add(time.Minute))
	p.history.snapshot(id, 100, false, then.Add(2*time.Minute))
	p.history.snapshot(id, 89.5, false, then.Add(3*time.Minute))
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n := int64(7)
			p.history.record(id, "flash", 200, &n)
			p.history.record(id, "flash", 429, nil)
		}()
	}
	wg.Wait()
	for range auditLimit + 3 {
		p.history.audit("刷新额度", id, 200)
	}
	if _, err := p.HandleMethod(pluginabi.MethodPluginShutdown, nil); err != nil {
		t.Fatal(err)
	}
	buf, err := os.ReadFile(filepath.Join(dir, "history.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(buf, []byte(id)) {
		t.Fatal("raw account ID on disk")
	}
	var reopened historyStore
	reopened.open(historyPath())
	defer reopened.close()
	if len(reopened.data.Events) != auditLimit {
		t.Fatal("audit retention")
	}
	total := 0.0
	var all counters
	for _, day := range reopened.data.Days {
		total += day.Credits[statsKey(id)].Decrease
		a := day.Accounts[statsKey(id)]
		if a != day.Models["flash"] {
			t.Fatal("counters differ")
		}
		all.Requests += a.Requests
		all.Tokens += a.Tokens
		all.Failed += a.Failed
		all.Limited += a.Limited
		all.Reported += a.Reported
	}
	if total != 30.5 || all != (counters{Requests: 64, Failed: 32, Limited: 32, Tokens: 224, Reported: 32}) {
		t.Fatalf("invalid totals: %v %+v", total, all)
	}
	reopened.pruneLocked(time.Now().AddDate(0, 0, 31))
	if len(reopened.data.Days) != 0 {
		t.Fatal("old days retained")
	}
}

func TestExecutorStatisticsAndRateLimit(t *testing.T) {
	done := make(chan struct{}, 1)
	p := NewPlugin(func(method string, _ []byte) ([]byte, error) {
		if method == pluginabi.MethodHostStreamClose {
			done <- struct{}{}
		}
		return []byte(`{"ok":true}`), nil
	})
	defer p.cancel()
	p.config = ParsePluginConfig([]byte("default_model: flash\naccount_scheduler: round_robin"))
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/desktop-sessions" {
			fmt.Fprintf(w, `{"access_token":"mock","base_url":"http://%s","expires_at_ms":%d}`, r.Host, time.Now().Add(time.Hour).UnixMilli())
			return
		}
		var req struct{ Model string }
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "flash" {
			t.Errorf("wrong alias resolution: %s", req.Model)
		}
		switch count.Add(1) {
		case 1:
			fmt.Fprint(w, `{"model":"flash","choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":3}}`)
		case 2:
			fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"total_tokens\":8}}\n\ndata: {\"choices\":[],\"usage\":{\"total_tokens\":11}}\n\ndata: [DONE]\n\n")
		default:
			w.Header().Set("Retry-After", "125")
			w.WriteHeader(429)
			fmt.Fprint(w, "sensitive raw error")
		}
	}))
	defer srv.Close()
	storage := marshalQwenWorkTest(t, credentialFile{Token: newUUID(), Origin: srv.URL})
	raw := marshalQwenWorkTest(t, pluginapi.ExecutorRequest{AuthID: "private-id", Model: "qwenwork/default", Payload: []byte(`{"messages":[{"role":"user","content":"private prompt"}]}`), StorageJSON: storage})
	if _, err := p.handleExecute(raw); err != nil {
		t.Fatal(err)
	}
	if _, err := p.handleExecuteStream(raw); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("stream did not close")
	}
	_, err := p.handleExecuteStream(raw)
	if e, ok := err.(*pluginabi.Error); !ok || e.HTTPStatus != 429 || e.RetryAfterSeconds != 125 {
		t.Fatalf("rate limit not forwarded: %#v", err)
	}
	report := managementCall(t, p, http.MethodGet, managementBasePath+"/usage", nil, nil)
	var data historyData
	if json.Unmarshal(report.Body, &data) != nil || strings.Contains(string(report.Body), "private") || strings.Contains(string(report.Body), "sensitive") {
		t.Fatalf("invalid usage: %s", report.Body)
	}
	got := data.Days[time.Now().In(statsZone).Format(time.DateOnly)].Models["flash"]
	if got != (counters{Requests: 3, Reported: 2, Tokens: 16, Limited: 1, Failed: 1}) {
		t.Fatalf("incorrect execution accounting: %+v", got)
	}
	if until, _ := p.routing.health("private-id"); until == "" {
		t.Fatal("missing cooldown")
	}
}

func setupPanelAccount(t *testing.T) (*Plugin, *fakeAccountHost) {
	t.Helper()
	entry := pluginapi.HostAuthFileEntry{ID: "private-id", AuthIndex: "private-idx", Provider: ProviderID, Name: "qwenwork-test.json"}
	raw := `{"type":"qwenwork","account_id":"private-id","uid":"private-uid","auth_kind":"oauth","token":"private-token","refresh_token":"private-refresh","excluded_models":["glm-*","legacy"],"extension":1234567890123456789}`
	host := newFakeAccountHost([]pluginapi.HostAuthFileEntry{entry}, map[string]string{entry.AuthIndex: raw}, map[string]string{entry.AuthIndex: entry.Name})
	p := NewPlugin(host.call)
	t.Cleanup(p.cancel)
	return p, host
}

func TestPanelRuleEditingPreservesCredentialAndWildcard(t *testing.T) {
	p, host := setupPanelAccount(t)
	p.config = ParsePluginConfig([]byte("model_prefix: desk\nmodel_exclusions: 'pro,deepseek-*'\ndefault_model: flash\nlow_credit_percent: 999\nquota_refresh_minutes: 15"))
	if p.config.LowCreditPercent != 20 || p.config.QuotaRefreshMinutes != 15 {
		t.Fatal("config range validation")
	}
	toggle := func(id string, excluded bool) int {
		r := managementCall(t, p, "POST", managementBasePath+"/account/models", nil, marshalQwenWorkTest(t, map[string]any{"auth_index": "private-idx", "model": id, "excluded": excluded}))
		return r.StatusCode
	}
	if toggle("glm-5.3", false) != 409 || toggle("pro", false) != 409 || toggle("*", true) != 400 || host.saveCount != 0 {
		t.Fatal("must preserve locked rules")
	}
	if toggle("flash", true) != 200 {
		t.Fatal("exclude failed")
	}
	if !bytes.Contains(host.docs["private-idx"], []byte(`"flash"`)) {
		t.Fatal("missing rule")
	}
	if toggle("flash", false) != 200 {
		t.Fatal("enable failed")
	}
	saved := string(host.docs["private-idx"])
	for _, part := range []string{`["glm-*","legacy"]`, "1234567890123456789", "private-token", "private-refresh"} {
		if !strings.Contains(saved, part) {
			t.Fatalf("lost field %s", part)
		}
	}
	for _, hidden := range []bool{true, false} {
		req := pluginapi.AuthModelRequest{}
		if hidden {
			req.StorageJSON = []byte(`{"excluded_models":["flash"]}`)
		}
		res, err := p.handleModelForAuth(marshalQwenWorkTest(t, req))
		if err != nil {
			t.Fatal(err)
		}
		alias := false
		for _, m := range res.(pluginapi.ModelResponse).Models {
			if m.ID == "desk/default" {
				alias = true
			}
			if m.ID == "desk/pro" || strings.Contains(m.ID, "deepseek-") {
				t.Fatal("global exclusion ignored")
			}
		}
		if alias == hidden {
			t.Fatal("alias exposed when target missing or missing when available")
		}
	}
	r := managementCall(t, p, "GET", managementBasePath+"/audit", nil, nil)
	if bytes.Contains(r.Body, []byte("private")) || !bytes.Contains(r.Body, []byte("修改模型规则")) {
		t.Fatalf("invalid audit: %s", r.Body)
	}
}

func TestPanelRefreshReauthAndRedactedDiagnostics(t *testing.T) {
	p, host := setupPanelAccount(t)
	body := []byte(`{"auth_index":"private-idx"}`)
	uid := "another-user"
	useMockClient(t, func(req *http.Request) (int, string) {
		switch req.URL.Path {
		case "/api/v1/deviceToken/refresh":
			return 200, `{"token":"private-renewed","refresh_token":"private-rotated"}`
		case "/api/v1/deviceToken/poll":
			return 200, `{"token":"private-reauthed","refresh_token":"private-second"}`
		case "/api/v1/adapter/user/account-context":
			return 200, fmt.Sprintf(`{"data":{"user":{"id":%q},"quota":{"total":500,"remaining":420}}}`, uid)
		case "/api/v1/adapter/user/wallets":
			return 503, "private-diagnostic-error"
		default:
			return 404, "private-error"
		}
	})
	post := func(path string) pluginapi.ManagementResponse {
		return managementCall(t, p, "POST", managementBasePath+path, nil, body)
	}
	refresh := post("/account/refresh")
	if refresh.StatusCode != 200 || strings.Contains(string(refresh.Body), "private") || !bytes.Contains(host.docs["private-idx"], []byte("private-renewed")) {
		t.Fatal("refresh failed or leaked sensitive data")
	}
	login := func() pluginapi.ManagementResponse {
		start := post("/login/start")
		var data struct {
			State string `json:"state"`
		}
		if json.Unmarshal(start.Body, &data) != nil || data.State == "" {
			t.Fatal("login start failed")
		}
		return managementCall(t, p, "GET", managementBasePath+"/login/poll", url.Values{"state": {data.State}}, nil)
	}
	if login().StatusCode == 200 || host.saveCount != 1 {
		t.Fatal("wrong account allowed")
	}
	uid = "private-uid"
	if login().StatusCode != 200 || host.saveCount != 2 {
		t.Fatal("reauth failed")
	}
	saved := string(host.docs["private-idx"])
	for _, part := range []string{"private-reauthed", "private-second", "private-id", "glm-*", "1234567890123456789"} {
		if !strings.Contains(saved, part) {
			t.Fatal("reauth lost fields")
		}
	}
	report := post("/diagnostics")
	if report.StatusCode != 200 || strings.Contains(string(report.Body), "private") || !strings.Contains(string(report.Body), "查询失败") || host.saveCount != 2 {
		t.Fatalf("diagnostic report: %s", report.Body)
	}
}

func TestUnreadableHistoryStaysIntact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.json")
	original := []byte(`{"incomplete":`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	var store historyStore
	store.open(path)
	store.record("user", "flash", 200, nil)
	store.close()
	if !store.storageError || !bytes.Contains(store.report(false).Body, []byte(`"storage_error":true`)) {
		t.Fatal("silent storage failure")
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatal("replaced unreadable history")
	}
}

func TestDashboardObservationAndQuotaRefreshShareHistory(t *testing.T) {
	cacheDir := t.TempDir()
	for _, key := range []string{"LOCALAPPDATA", "XDG_CACHE_HOME", "HOME"} {
		t.Setenv(key, cacheDir)
	}
	p, host := setupPanelAccount(t)
	n := 100
	useMockClient(t, func(r *http.Request) (int, string) {
		switch r.URL.Path {
		case "/api/v1/adapter/user/account-context":
			return 200, fmt.Sprintf(`{"data":{"quota":{"remaining":%d}}}`, n)
		case "/api/v1/adapter/user/wallets":
			return 200, fmt.Sprintf(`{"data":{"monthly_credits":{"total_balance":%d},"longterm_credits":{"total_balance":0},"daily_credits":{"total_balance":0}}}`, n)
		default:
			t.Errorf("unexpected quota call")
			return 404, ""
		}
	})
	entry := host.entries[0]
	initial := p.buildDashboardAccount(entry, false)
	if initial.Quota == nil || *initial.Quota.CreditRemaining != 100 || initial.StatsKey != statsKey(entry.ID) {
		t.Fatalf("invalid initial balance: %+v", initial.Quota)
	}
	n = 25
	if _, err := p.handleQuotaFetch(marshalQwenWorkTest(t, pluginapi.QuotaFetchRequest{AuthID: entry.ID, StorageJSON: host.docs[entry.AuthIndex]})); err != nil {
		t.Fatal(err)
	}
	n = 10
	last := p.buildDashboardAccount(entry, false)
	if *last.Quota.CreditTotal != 100 {
		t.Fatalf("lost observed peak: %+v", last.Quota)
	}
	snapshot := p.history.data.Days[p.history.day].Credits[initial.StatsKey]
	if snapshot.Balance != 10 || snapshot.Decrease != 90 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}

func TestRetryAfterFallbackAndConfigReload(t *testing.T) {
	p := NewPlugin(nil)
	defer p.cancel()
	r, err := p.HandleMethod(pluginabi.MethodPluginReconfigure, marshalQwenWorkTest(t, map[string][]byte{"config_yaml": []byte("account_scheduler: 'credits'\ncooldown_seconds: 45\nquota_refresh_minutes: 14\nexpiry_days: 3")}))
	if err != nil || !r.(rpcRegistration).Capabilities.Scheduler || p.Config().QuotaRefreshMinutes != 0 || p.Config().ExpiryDays != 3 {
		t.Fatalf("reconfigure: %+v", p.Config())
	}
	resp := &http.Response{StatusCode: 429, Header: http.Header{}}
	if detail := upstreamError(resp, nil, p.Config().CooldownSeconds); detail.RetryAfterSeconds != 45 || !detail.Retryable {
		t.Fatal("missing rate limit metadata")
	}
	resp.Header.Set("Retry-After", time.Now().Add(2*time.Minute).UTC().Format(http.TimeFormat))
	if value := upstreamError(resp, nil, 45).RetryAfterSeconds; value < 118 || value > 121 {
		t.Fatalf("HTTP date retry: %d", value)
	}
	_, err = p.HandleMethod(pluginabi.MethodPluginReconfigure, marshalQwenWorkTest(t, map[string][]byte{"config_yaml": []byte("account_scheduler: builtin")}))
	if err != nil || p.Config().useScheduler() {
		t.Fatal("failed to turn off scheduler")
	}
}
