package cpa

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginabi"
	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

type fakeAccountHost struct {
	mu        sync.Mutex
	entries   []pluginapi.HostAuthFileEntry
	docs      map[string]json.RawMessage
	names     map[string]string
	paths     map[string]string
	saves     map[string]json.RawMessage
	saveCount int
	saveErr   error
}

func newFakeAccountHost(entries []pluginapi.HostAuthFileEntry, docs map[string]string, names map[string]string) *fakeAccountHost {
	host := &fakeAccountHost{
		entries: entries,
		docs:    make(map[string]json.RawMessage, len(docs)),
		names:   make(map[string]string, len(names)),
		paths:   make(map[string]string),
		saves:   make(map[string]json.RawMessage),
	}
	for index, raw := range docs {
		host.docs[index] = json.RawMessage(raw)
	}
	for index, name := range names {
		host.names[index] = name
	}
	return host
}

func fakeHostSuccess(result any) []byte {
	raw, _ := json.Marshal(map[string]any{"ok": true, "result": result})
	return raw
}

func fakeHostFailure(code, message string) []byte {
	raw, _ := json.Marshal(map[string]any{
		"ok":    false,
		"error": map[string]any{"code": code, "message": message},
	})
	return raw
}

func (h *fakeAccountHost) call(method string, payload []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodHostAuthList:
		h.mu.Lock()
		files := append([]pluginapi.HostAuthFileEntry(nil), h.entries...)
		h.mu.Unlock()
		return fakeHostSuccess(map[string]any{"files": files}), nil

	case pluginabi.MethodHostAuthGet:
		var req struct {
			AuthIndex string `json:"auth_index"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		doc, ok := h.docs[req.AuthIndex]
		if !ok {
			return fakeHostFailure("auth_not_found", "credential not found"), nil
		}
		return fakeHostSuccess(map[string]any{
			"auth_index": req.AuthIndex,
			"name":       h.names[req.AuthIndex],
			"path":       h.paths[req.AuthIndex],
			"json":       json.RawMessage(append([]byte(nil), doc...)),
		}), nil

	case pluginabi.MethodHostAuthSave:
		var req struct {
			Name string          `json:"name"`
			JSON json.RawMessage `json:"json"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		h.saveCount++
		if h.saveErr != nil {
			return fakeHostFailure("host_save_failed", h.saveErr.Error()), nil
		}
		doc := append(json.RawMessage(nil), req.JSON...)
		h.saves[req.Name] = doc
		var parsed credentialFile
		_ = json.Unmarshal(doc, &parsed)
		matched := false
		for index, entry := range h.entries {
			entryName := firstNonEmpty(credentialBaseName(entry.Name), credentialBaseName(entry.Path))
			if strings.EqualFold(entryName, req.Name) {
				h.docs[entry.AuthIndex] = doc
				h.names[entry.AuthIndex] = req.Name
				h.entries[index].Name = req.Name
				matched = true
				break
			}
		}
		if !matched {
			authIndex := fmt.Sprintf("saved-%d", h.saveCount)
			h.entries = append(h.entries, pluginapi.HostAuthFileEntry{
				AuthIndex: authIndex,
				ID:        firstNonEmpty(parsed.AccountID, strings.TrimSuffix(req.Name, ".json")),
				Name:      req.Name,
				Type:      ProviderID,
				Provider:  ProviderID,
			})
			h.docs[authIndex] = doc
			h.names[authIndex] = req.Name
		}
		return fakeHostSuccess(map[string]any{"name": req.Name, "path": "/oauth/" + req.Name}), nil

	default:
		return nil, fmt.Errorf("unexpected host method %s", method)
	}
}

func managementCall(t *testing.T, plugin *Plugin, method, path string, query url.Values, body []byte) pluginapi.ManagementResponse {
	t.Helper()
	raw, err := json.Marshal(pluginapi.ManagementRequest{
		Method: method,
		Path:   path,
		Query:  query,
		Body:   body,
	})
	if err != nil {
		t.Fatalf("marshal management request: %v", err)
	}
	result, err := plugin.HandleMethod(pluginabi.MethodManagementHandle, raw)
	if err != nil {
		t.Fatalf("handle management request %s %s: %v", method, path, err)
	}
	response, ok := result.(pluginapi.ManagementResponse)
	if !ok {
		t.Fatalf("expected ManagementResponse, got %T", result)
	}
	return response
}

func TestDashboardUsesHostCallbacksAndQuota(t *testing.T) {
	resetAt := time.Now().Add(12 * 24 * time.Hour).In(time.FixedZone("CST", 8*3600)).Truncate(time.Second).Format(time.RFC3339)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/adapter/user/account-context":
			fmt.Fprint(w, `{"data":{"plan":{"name":"专业版"},"quota":{"remaining":80,"total":100,"used":20,"exceeded":false}}}`)
		case "/api/v1/adapter/user/wallets":
			fmt.Fprint(w, `{"data":{"daily_credits":{"total_balance":0},"monthly_credits":{"total_balance":0},"longterm_credits":{"total_balance":0}}}`)
		case "/api/v1/adapter/biz/settings/enterprise/quota":
			fmt.Fprintf(w, `{"code":"ok","data":{"next_used_reset_at":%q}}`, resetAt)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	entry := pluginapi.HostAuthFileEntry{
		AuthIndex: "idx-1", ID: "qwenwork-a", Name: "qwenwork-a.json", Type: ProviderID, Provider: ProviderID, Label: "列表标签",
	}
	doc := fmt.Sprintf(`{"type":"qwenwork","provider":"qwenwork","oauth_provider":"qwenwork","auth_kind":"oauth","account_id":"qwenwork-a","token":"tok-a","refresh_token":"ref-a","uid":"uid-a","display_name":"测试账号","origin":%q}`, server.URL)
	host := newFakeAccountHost([]pluginapi.HostAuthFileEntry{
		entry,
		{AuthIndex: "idx-other", ID: "other", Name: "other.json", Provider: "other"},
	}, map[string]string{"idx-1": doc}, map[string]string{"idx-1": "qwenwork-a.json"})
	plugin := NewPlugin(host.call)
	defer plugin.cancel()

	response := managementCall(t, plugin, http.MethodGet, managementBasePath+"/dashboard", nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("dashboard status = %d body=%s", response.StatusCode, response.Body)
	}
	var dashboard dashboardResponse
	if err := json.Unmarshal(response.Body, &dashboard); err != nil {
		t.Fatalf("decode dashboard: %v", err)
	}
	if dashboard.ModelPrefix != "qwenwork" || len(dashboard.Accounts) != 1 {
		t.Fatalf("dashboard = %#v", dashboard)
	}
	account := dashboard.Accounts[0]
	if account.AuthIndex != "idx-1" || account.Label != "测试账号" || account.AccountID != "qwenwork-a" || account.Kind != "oauth" {
		t.Fatalf("dashboard account = %#v", account)
	}
	if account.Plan != "专业版" || account.Quota == nil || !account.Quota.Shared || account.Quota.Remaining == nil || *account.Quota.Remaining != 80 || account.Quota.Total == nil || *account.Quota.Total != 100 {
		t.Fatalf("dashboard quota = %#v", account.Quota)
	}
	if account.Quota.NextResetAt != resetAt {
		t.Fatalf("dashboard enterprise reset = %q, want %q", account.Quota.NextResetAt, resetAt)
	}
	if account.Quota.CreditRemaining == nil || *account.Quota.CreditRemaining != 80 || account.Quota.CreditTotal == nil || *account.Quota.CreditTotal != 100 || account.Quota.ExpiringCredits != nil {
		t.Fatalf("dashboard credit summary = %#v", account.Quota)
	}
	if account.Models != len(modelDefs) || account.ModelsSource != "fallback" || account.Error != "" {
		t.Fatalf("dashboard model state = %#v", account)
	}

	filtered := managementCall(t, plugin, http.MethodGet, managementBasePath+"/dashboard", url.Values{"auth_index": {"idx-1"}}, nil)
	if filtered.StatusCode != http.StatusOK {
		t.Fatalf("filtered dashboard status = %d body=%s", filtered.StatusCode, filtered.Body)
	}
	missing := managementCall(t, plugin, http.MethodGet, managementBasePath+"/dashboard", url.Values{"auth_index": {"missing"}}, nil)
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("missing account status = %d body=%s", missing.StatusCode, missing.Body)
	}
}

func TestDashboardPersonalQuotaExpiries(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("LOCALAPPDATA", cacheDir)
	t.Setenv("XDG_CACHE_HOME", cacheDir)
	t.Setenv("HOME", cacheDir)
	if err := os.WriteFile(baselinePath(), []byte(`{"peaks":{"qwenwork-personal:月度":1000,"qwenwork-personal:长期":500,"qwenwork-personal:每日":50}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cstZone := time.FixedZone("CST", 8*3600)
	now := time.Now().In(cstZone).Truncate(time.Second)
	dailyExpiresAt := now.Add(20 * time.Hour).Format(time.RFC3339)
	monthlyFirstExpiresAt := now.Add(15 * 24 * time.Hour).Format(time.RFC3339)
	monthlySecondExpiresAt := now.Add(28 * 24 * time.Hour).Format(time.RFC3339)
	longtermExpiresAt := now.Add(90 * 24 * time.Hour).Format(time.RFC3339)
	planRefreshAt := now.Add(35 * 24 * time.Hour).Format(time.RFC3339)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/adapter/user/account-context":
			fmt.Fprintf(w, `{"data":{"plan":{"name":"个人专业版","next_refresh_date":%q},"quota":{"remaining":919.9989,"total":null,"used":null}}}`, planRefreshAt)
		case "/api/v1/adapter/user/wallets":
			fmt.Fprintf(w, `{"data":{"active_wallets":{"wallets":[{"balance":20,"valid_to":%q},{"balance":99.9989,"valid_to":%q},{"balance":500,"valid_to":%q},{"balance":300,"valid_to":%q}],"total":4},"daily_credits":{"total_balance":20},"monthly_credits":{"total_balance":599.9989},"longterm_credits":{"total_balance":300}}}`,
				dailyExpiresAt, monthlyFirstExpiresAt, monthlySecondExpiresAt, longtermExpiresAt)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	entry := pluginapi.HostAuthFileEntry{AuthIndex: "idx-personal", ID: "qwenwork-personal", Name: "qwenwork-personal.json", Type: ProviderID, Provider: ProviderID}
	doc := fmt.Sprintf(`{"type":"qwenwork","provider":"qwenwork","oauth_provider":"qwenwork","auth_kind":"oauth","account_id":"qwenwork-personal","token":"tok-personal","uid":"uid-personal","display_name":"个人账号","origin":%q}`, server.URL)
	host := newFakeAccountHost([]pluginapi.HostAuthFileEntry{entry}, map[string]string{"idx-personal": doc}, map[string]string{"idx-personal": "qwenwork-personal.json"})
	plugin := NewPlugin(host.call)
	defer plugin.cancel()

	response := managementCall(t, plugin, http.MethodGet, managementBasePath+"/dashboard", nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("dashboard status = %d body=%s", response.StatusCode, response.Body)
	}
	var dashboard dashboardResponse
	if err := json.Unmarshal(response.Body, &dashboard); err != nil {
		t.Fatalf("decode dashboard: %v", err)
	}
	if len(dashboard.Accounts) != 1 {
		t.Fatalf("dashboard accounts = %#v", dashboard.Accounts)
	}
	quota := dashboard.Accounts[0].Quota
	if quota == nil || quota.Shared {
		t.Fatalf("personal quota = %#v", quota)
	}
	if quota.Daily == nil || *quota.Daily != 20 || quota.Monthly == nil || *quota.Monthly != 599.9989 || quota.Longterm == nil || *quota.Longterm != 300 {
		t.Fatalf("personal quota balances = %#v", quota)
	}
	if quota.DailyExpiresAt != dailyExpiresAt || quota.MonthlyResetAt != monthlyFirstExpiresAt || quota.LongtermExpiresAt != longtermExpiresAt || quota.NextResetAt != "" {
		t.Fatalf("personal quota expiries = %#v", quota)
	}
	if quota.CreditRemaining == nil || math.Abs(*quota.CreditRemaining-919.9989) > 1e-6 || quota.CreditTotal == nil || *quota.CreditTotal != 1550 {
		t.Fatalf("personal credit summary = %#v", quota)
	}
	if quota.ExpiringCredits == nil || *quota.ExpiringCredits != 300 || quota.ExpiringAt != longtermExpiresAt {
		t.Fatalf("personal expiring credits = %#v", quota)
	}
}

func TestAccountDisabledUsesHostFileNameAndPreservesFields(t *testing.T) {
	entry := pluginapi.HostAuthFileEntry{
		AuthIndex: "idx-1", ID: "qwenwork-a", Name: "qwenwork-saved.json", Type: ProviderID, Provider: ProviderID,
	}
	doc := `{"type":"qwenwork","provider":"qwenwork","auth_kind":"oauth","account_id":"qwenwork-a","token":"tok","disabled":false,"excluded_models":["flash"],"custom_field":"keep"}`
	host := newFakeAccountHost([]pluginapi.HostAuthFileEntry{entry}, map[string]string{"idx-1": doc}, nil)
	plugin := NewPlugin(host.call)
	defer plugin.cancel()

	response := managementCall(t, plugin, http.MethodPost, managementBasePath+"/account/disabled", nil, []byte(`{"auth_index":"idx-1","disabled":true}`))
	if response.StatusCode != http.StatusOK {
		t.Fatalf("disable status = %d body=%s", response.StatusCode, response.Body)
	}
	saved, ok := host.saves["qwenwork-saved.json"]
	if !ok {
		t.Fatalf("saved files = %#v", host.saves)
	}
	var savedDoc map[string]any
	if err := json.Unmarshal(saved, &savedDoc); err != nil {
		t.Fatalf("decode saved document: %v", err)
	}
	if savedDoc["disabled"] != true || savedDoc["custom_field"] != "keep" {
		t.Fatalf("saved document = %#v", savedDoc)
	}
	if fmt.Sprint(savedDoc["excluded_models"]) != "[flash]" {
		t.Fatalf("excluded models lost: %#v", savedDoc["excluded_models"])
	}

	noNameHost := newFakeAccountHost([]pluginapi.HostAuthFileEntry{{
		AuthIndex: "idx-1", Type: ProviderID, Provider: ProviderID,
	}}, map[string]string{"idx-1": doc}, nil)
	noNamePlugin := NewPlugin(noNameHost.call)
	defer noNamePlugin.cancel()
	noName := managementCall(t, noNamePlugin, http.MethodPost, managementBasePath+"/account/disabled", nil, []byte(`{"auth_index":"idx-1","disabled":true}`))
	if noName.StatusCode != http.StatusBadGateway || noNameHost.saveCount != 0 {
		t.Fatalf("missing filename response = %d saves=%d body=%s", noName.StatusCode, noNameHost.saveCount, noName.Body)
	}

	foreignHost := newFakeAccountHost(nil, map[string]string{"idx-other": `{"type":"other","token":"tok"}`}, map[string]string{"idx-other": "other.json"})
	foreignPlugin := NewPlugin(foreignHost.call)
	defer foreignPlugin.cancel()
	foreign := managementCall(t, foreignPlugin, http.MethodPost, managementBasePath+"/account/disabled", nil, []byte(`{"auth_index":"idx-other","disabled":true}`))
	if foreign.StatusCode != http.StatusBadRequest || foreignHost.saveCount != 0 {
		t.Fatalf("foreign response = %d saves=%d body=%s", foreign.StatusCode, foreignHost.saveCount, foreign.Body)
	}
}

func TestAccountModelsDiscoversDynamicallyAndCaches(t *testing.T) {
	var modelListCalls atomic.Int32
	var chatModesCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/algo/api/v2/model/list":
			modelListCalls.Add(1)
			fmt.Fprint(w, `{"qwork":[
				{"key":"flash","display_name":"标准","is_vl":true,"max_input_tokens":200000,"enable":true},
				{"key":"dynamic-model","display_name":"旧动态模型","is_reasoning":true,"max_input_tokens":128000,"max_output_tokens":8192,"enable":true}
			]}`)
		case "/api/desktop/chat-modes":
			chatModesCalls.Add(1)
			fmt.Fprint(w, `{"schema_version":2,"catalog":[
				{"key":"dynamic-model","frontier":true,"i18n":{"display_name":{"zh":"动态模型"}},"is_vl":true,"is_reasoning":true,"max_input_tokens":256000,"max_output_tokens":16384,"enable":true}
			]}`)
		case "/api/v1/adapter/user/account-context":
			fmt.Fprint(w, `{"data":{"plan":{"name":"个人版"},"quota":{"remaining":10,"total":10}}}`)
		case "/api/v1/adapter/user/wallets":
			fmt.Fprint(w, `{"data":{"daily_credits":{"total_balance":1},"monthly_credits":{"total_balance":8},"longterm_credits":{"total_balance":1}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	entry := pluginapi.HostAuthFileEntry{AuthIndex: "idx-1", ID: "qwenwork-a", Name: "qwenwork-a.json", Provider: ProviderID, Type: ProviderID}
	doc := fmt.Sprintf(`{"type":"qwenwork","provider":"qwenwork","oauth_provider":"qwenwork","auth_kind":"oauth","account_id":"qwenwork-a","token":"dynamic-token","uid":"uid-dynamic","origin":%q,"excluded_models":["flash"]}`, server.URL)
	host := newFakeAccountHost([]pluginapi.HostAuthFileEntry{entry}, map[string]string{"idx-1": doc}, map[string]string{"idx-1": "qwenwork-a.json"})
	plugin := NewPlugin(host.call)
	defer plugin.cancel()

	query := url.Values{"auth_index": {"idx-1"}}
	response := managementCall(t, plugin, http.MethodGet, managementBasePath+"/models", query, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("models status = %d body=%s", response.StatusCode, response.Body)
	}
	var models accountModelsResponse
	if err := json.Unmarshal(response.Body, &models); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	if models.Source != "discovered" || models.Prefix != "qwenwork" || len(models.Models) != 2 {
		t.Fatalf("models response = %#v", models)
	}
	byID := make(map[string]managementModel, len(models.Models))
	for _, model := range models.Models {
		byID[model.ID] = model
	}
	if flash := byID["qwenwork/flash"]; !flash.Vision || !flash.Excluded {
		t.Fatalf("flash model = %#v", flash)
	}
	dynamic := byID["qwenwork/dynamic-model"]
	if dynamic.Name != "动态模型" || dynamic.ContextLength != 256000 || dynamic.MaxOutput != 16384 || !dynamic.Vision || !dynamic.Reasoning || dynamic.Excluded {
		t.Fatalf("dynamic model = %#v", dynamic)
	}
	if modelListCalls.Load() != 1 || chatModesCalls.Load() != 1 {
		t.Fatalf("upstream calls = model/list:%d chat-modes:%d", modelListCalls.Load(), chatModesCalls.Load())
	}

	refreshQuery := url.Values{"auth_index": {"idx-1"}, "refresh": {"1"}}
	refreshed := managementCall(t, plugin, http.MethodGet, managementBasePath+"/models", refreshQuery, nil)
	if refreshed.StatusCode != http.StatusOK {
		t.Fatalf("refreshed models status = %d body=%s", refreshed.StatusCode, refreshed.Body)
	}
	if modelListCalls.Load() != 2 || chatModesCalls.Load() != 2 {
		t.Fatalf("refresh calls = model/list:%d chat-modes:%d", modelListCalls.Load(), chatModesCalls.Load())
	}

	dashResp := managementCall(t, plugin, http.MethodGet, managementBasePath+"/dashboard", nil, nil)
	if dashResp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard status = %d body=%s", dashResp.StatusCode, dashResp.Body)
	}
	var dashboard dashboardResponse
	if err := json.Unmarshal(dashResp.Body, &dashboard); err != nil {
		t.Fatalf("decode dashboard: %v", err)
	}
	if len(dashboard.Accounts) != 1 || dashboard.Accounts[0].Models != 2 || dashboard.Accounts[0].ModelsSource != "cache" {
		t.Fatalf("dashboard model cache = %#v", dashboard.Accounts)
	}
}

func TestTransferPreviewImportPreservesStateAndExports(t *testing.T) {
	entry := pluginapi.HostAuthFileEntry{AuthIndex: "idx-a", ID: "qwenwork-a", Name: "qwenwork-a.json", Provider: ProviderID, Type: ProviderID}
	existing := `{"type":"qwenwork","provider":"qwenwork","oauth_provider":"qwenwork","auth_kind":"oauth","account_id":"qwenwork-a","token":"old-token","refresh_token":"old-refresh","uid":"uid-a","disabled":true,"excluded_models":["flash"],"custom_field":"keep"}`
	host := newFakeAccountHost([]pluginapi.HostAuthFileEntry{entry}, map[string]string{"idx-a": existing}, map[string]string{"idx-a": "qwenwork-a.json"})
	plugin := NewPlugin(host.call)
	defer plugin.cancel()

	importText := `[
		{"type":"qwenwork","provider":"qwenwork","account_id":"qwenwork-a","token":"new-token-a","display_name":"新账号 A"},
		{"type":"qwenwork","provider":"qwenwork","account_id":"qwenwork-b","token":"secret-token-b","uid":"uid-b"},
		{"type":"other","token":"secret-other"}
	]`
	body, _ := json.Marshal(map[string]any{"text": importText})
	preview := managementCall(t, plugin, http.MethodPost, managementBasePath+"/transfer/preview", nil, body)
	if preview.StatusCode != http.StatusOK {
		t.Fatalf("preview status = %d body=%s", preview.StatusCode, preview.Body)
	}
	for _, secret := range []string{"new-token-a", "secret-token-b", "secret-other"} {
		if strings.Contains(string(preview.Body), secret) {
			t.Fatalf("preview leaked secret %q: %s", secret, preview.Body)
		}
	}
	var previewPayload struct {
		Records []transferRecord `json:"records"`
	}
	if err := json.Unmarshal(preview.Body, &previewPayload); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if len(previewPayload.Records) != 3 || !previewPayload.Records[0].Exists || previewPayload.Records[0].Valid != true || previewPayload.Records[1].Exists || previewPayload.Records[2].Valid {
		t.Fatalf("preview records = %#v", previewPayload.Records)
	}

	emptySelection := managementCall(t, plugin, http.MethodPost, managementBasePath+"/transfer/import", nil, []byte(`{"text":"[]","indexes":[]}`))
	if emptySelection.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty index selection status = %d body=%s", emptySelection.StatusCode, emptySelection.Body)
	}

	importBody, _ := json.Marshal(map[string]any{"text": importText, "indexes": []int{0, 1, 2}})
	imported := managementCall(t, plugin, http.MethodPost, managementBasePath+"/transfer/import", nil, importBody)
	if imported.StatusCode != http.StatusOK {
		t.Fatalf("import status = %d body=%s", imported.StatusCode, imported.Body)
	}
	var importResult struct {
		Imported    int `json:"imported"`
		Overwritten int `json:"overwritten"`
		Skipped     int `json:"skipped"`
		Errors      []struct {
			Index  int    `json:"index"`
			Reason string `json:"reason"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(imported.Body, &importResult); err != nil {
		t.Fatalf("decode import result: %v", err)
	}
	if importResult.Imported != 2 || importResult.Overwritten != 1 || importResult.Skipped != 1 || len(importResult.Errors) != 1 || importResult.Errors[0].Index != 2 {
		t.Fatalf("import result = %#v", importResult)
	}
	if host.saveCount != 2 {
		t.Fatalf("host save count = %d, want 2", host.saveCount)
	}

	var mergedA map[string]any
	if err := json.Unmarshal(host.saves["qwenwork-a.json"], &mergedA); err != nil {
		t.Fatalf("decode overwritten account: %v", err)
	}
	if mergedA["token"] != "new-token-a" || mergedA["refresh_token"] != "old-refresh" || mergedA["uid"] != "uid-a" || mergedA["disabled"] != true || mergedA["custom_field"] != "keep" || mergedA["display_name"] != "新账号 A" {
		t.Fatalf("overwritten account = %#v", mergedA)
	}
	if fmt.Sprint(mergedA["excluded_models"]) != "[flash]" {
		t.Fatalf("excluded models not preserved: %#v", mergedA["excluded_models"])
	}
	if updated, _ := mergedA["updated_at"].(string); updated == "" {
		t.Fatalf("overwritten account missing updated_at: %#v", mergedA)
	}

	var newB map[string]any
	if err := json.Unmarshal(host.saves["qwenwork-b.json"], &newB); err != nil {
		t.Fatalf("decode new account: %v", err)
	}
	if newB["type"] != ProviderID || newB["provider"] != ProviderID || newB["oauth_provider"] != ProviderID || newB["auth_kind"] != "oauth" || newB["account_id"] != "qwenwork-b" || newB["key_source"] != "oauth" {
		t.Fatalf("normalized new account = %#v", newB)
	}

	exportBody, _ := json.Marshal(map[string]any{"auth_indexes": []string{"idx-a"}})
	exported := managementCall(t, plugin, http.MethodPost, managementBasePath+"/transfer/export", nil, exportBody)
	if exported.StatusCode != http.StatusOK {
		t.Fatalf("export status = %d body=%s", exported.StatusCode, exported.Body)
	}
	var exportPayload struct {
		Files    []string          `json:"files"`
		Accounts []json.RawMessage `json:"accounts"`
	}
	if err := json.Unmarshal(exported.Body, &exportPayload); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if len(exportPayload.Accounts) != 1 || len(exportPayload.Files) != 1 || exportPayload.Files[0] != "qwenwork-a.json" {
		t.Fatalf("export payload = %#v", exportPayload)
	}
	if !strings.Contains(string(exportPayload.Accounts[0]), "new-token-a") {
		t.Fatalf("export missing updated token: %s", exportPayload.Accounts[0])
	}

	unknownBody, _ := json.Marshal(map[string]any{"auth_indexes": []string{"missing"}})
	unknown := managementCall(t, plugin, http.MethodPost, managementBasePath+"/transfer/export", nil, unknownBody)
	if unknown.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown export status = %d body=%s", unknown.StatusCode, unknown.Body)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestLoginPollSavesCredentialToHost(t *testing.T) {
	originalClient := httpClient
	defer func() { httpClient = originalClient }()
	httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/v1/deviceToken/poll":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"token":"login-token","refresh_token":"login-refresh","expires_at":"2026-12-25T12:00:00Z","refresh_token_expires_at":"2027-01-24T12:00:00Z"}`)),
				Request:    req,
			}, nil
		case "/api/v1/adapter/user/account-context":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"data":{"user":{"id":"uid-login","name":"登录账号"}}}`)),
				Request:    req,
			}, nil
		default:
			return nil, fmt.Errorf("unexpected upstream request %s", req.URL.String())
		}
	})}

	host := newFakeAccountHost(nil, nil, nil)
	plugin := NewPlugin(host.call)
	defer plugin.cancel()

	start := managementCall(t, plugin, http.MethodPost, managementBasePath+"/login/start", nil, []byte(`{}`))
	if start.StatusCode != http.StatusOK {
		t.Fatalf("login start status = %d body=%s", start.StatusCode, start.Body)
	}
	var started struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(start.Body, &started); err != nil || started.State == "" {
		t.Fatalf("decode login start: %v body=%s", err, start.Body)
	}

	poll := managementCall(t, plugin, http.MethodGet, managementBasePath+"/login/poll", url.Values{"state": {started.State}}, nil)
	if poll.StatusCode != http.StatusOK {
		t.Fatalf("login poll status = %d body=%s", poll.StatusCode, poll.Body)
	}
	var result struct {
		Status string `json:"status"`
		Auth   struct {
			ID       string `json:"id"`
			Label    string `json:"label"`
			FileName string `json:"file_name"`
		} `json:"auth"`
	}
	if err := json.Unmarshal(poll.Body, &result); err != nil {
		t.Fatalf("decode login poll: %v", err)
	}
	if result.Status != "success" || result.Auth.ID == "" || result.Auth.Label != "登录账号" || result.Auth.FileName == "" {
		t.Fatalf("login poll result = %#v body=%s", result, poll.Body)
	}
	saved, ok := host.saves[result.Auth.FileName]
	if !ok || len(host.saves) != 1 || host.saveCount != 1 {
		t.Fatalf("saved files = %#v saveCount=%d", host.saves, host.saveCount)
	}
	var doc credentialFile
	if err := json.Unmarshal(saved, &doc); err != nil {
		t.Fatalf("decode saved login credential: %v", err)
	}
	if doc.Type != ProviderID || doc.Provider != ProviderID || doc.OAuthProvider != ProviderID || doc.AuthKind != "oauth" || doc.KeySource != "oauth" {
		t.Fatalf("saved login markers = %#v", doc)
	}
	if doc.Token != "login-token" || doc.RefreshToken != "login-refresh" || doc.UID != "uid-login" || !strings.HasPrefix(result.Auth.FileName, "qwenwork-") {
		t.Fatalf("saved login credential = %#v file=%q", doc, result.Auth.FileName)
	}
}

func TestLoginStartAndUnknownPoll(t *testing.T) {
	plugin := NewPlugin(nil)
	defer plugin.cancel()
	start := managementCall(t, plugin, http.MethodPost, managementBasePath+"/login/start", nil, []byte(`{}`))
	if start.StatusCode != http.StatusOK {
		t.Fatalf("login start status = %d body=%s", start.StatusCode, start.Body)
	}
	var started struct {
		Provider string    `json:"provider"`
		URL      string    `json:"url"`
		State    string    `json:"state"`
		Expires  time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(start.Body, &started); err != nil {
		t.Fatalf("decode login start: %v", err)
	}
	if started.Provider != ProviderID || started.State == "" || !strings.HasPrefix(started.URL, defaultOrigin+"/device/selectAccounts?") || started.Expires.IsZero() {
		t.Fatalf("login start = %#v", started)
	}
	poll := managementCall(t, plugin, http.MethodGet, managementBasePath+"/login/poll", url.Values{"state": {"missing-state"}}, nil)
	if poll.StatusCode != http.StatusOK || !strings.Contains(string(poll.Body), `"status":"error"`) {
		t.Fatalf("unknown login poll = %d %s", poll.StatusCode, poll.Body)
	}
}
