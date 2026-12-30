package cpa

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/assets"
	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

const (
	managementBasePath = "/v0/management/plugins/cpa-qwenwork"
	legacyStatePath    = "/v0/management/cpa-qwenwork/api/state"
	panelResourcePath  = "/v0/resource/plugins/cpa-qwenwork/panel"
	iconResourcePath   = "/v0/resource/plugins/cpa-qwenwork/icon.png"
)

//go:embed assets/panel.html
var panelHTML []byte

func (p *Plugin) handleManagementRegister(raw []byte) (any, error) {
	routes := []pluginapi.ManagementRoute{
		{Method: http.MethodGet, Path: managementBasePath + "/usage", Description: "Monthly usage and credit history"},
		{Method: http.MethodGet, Path: managementBasePath + "/audit", Description: "Recent QwenWork administration events"},
		{Method: http.MethodGet, Path: managementBasePath + "/updates", Description: "Check the current public GitHub release"},
		{Method: http.MethodPost, Path: managementBasePath + "/diagnostics", Description: "Run read-only account diagnostics"},
		{Method: http.MethodPost, Path: managementBasePath + "/account/models", Description: "Update an account model exclusion"},
		{Method: http.MethodPost, Path: managementBasePath + "/account/refresh", Description: "Refresh an OAuth account through the provider"},
		{Method: http.MethodGet, Path: legacyStatePath, Description: "CPA QwenWork legacy account, quota and model state"},
		{Method: http.MethodGet, Path: managementBasePath + "/dashboard", Description: "CPA QwenWork account dashboard"},
		{Method: http.MethodGet, Path: managementBasePath + "/models", Description: "CPA QwenWork per-account models"},
		{Method: http.MethodPost, Path: managementBasePath + "/account/disabled", Description: "Enable or disable a CPA QwenWork account"},
		{Method: http.MethodPost, Path: managementBasePath + "/login/start", Description: "Start QwenWork OAuth device login"},
		{Method: http.MethodGet, Path: managementBasePath + "/login/poll", Description: "Poll QwenWork OAuth device login"},
		{Method: http.MethodPost, Path: managementBasePath + "/transfer/preview", Description: "Preview QwenWork credential import"},
		{Method: http.MethodPost, Path: managementBasePath + "/transfer/export", Description: "Export selected QwenWork credentials"},
		{Method: http.MethodPost, Path: managementBasePath + "/transfer/import", Description: "Import QwenWork credentials"},
	}
	return pluginapi.ManagementRegistrationResponse{
		Routes: routes,
		Resources: []pluginapi.ResourceRoute{
			{Path: "/panel", Menu: "QwenWork", Description: "千问办公账号、额度与模型控制面板"},
			{Path: "/icon.png", Description: "CPA QwenWork icon"},
		},
	}, nil
}

func (p *Plugin) handleManagementHandle(raw []byte) (result any, err error) {
	var req pluginapi.ManagementRequest
	_ = json.Unmarshal(raw, &req)
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	path, query := normalizeManagementPath(req.Path, req.Query)
	if strings.HasPrefix(path, managementBasePath+"/") {
		defer func() {
			if response, ok := result.(pluginapi.ManagementResponse); ok {
				p.auditManagement(strings.TrimPrefix(path, managementBasePath), query, req.Body, response)
			}
		}()
	}

	switch {
	case method == http.MethodGet && (path == panelResourcePath || path == "/panel"):
		response := pluginapi.ManagementResponse{
			StatusCode: http.StatusOK,
			Headers:    http.Header{},
			Body:       panelHTML,
		}
		response.Headers.Set("Content-Type", "text/html; charset=utf-8")
		response.Headers.Set("Cache-Control", "no-store")
		response.Headers.Set("X-Content-Type-Options", "nosniff")
		response.Headers.Set("Referrer-Policy", "no-referrer")
		response.Headers.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; font-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'self'")
		response.Headers.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
		return response, nil

	case method == http.MethodGet && (path == iconResourcePath || path == "/icon.png"):
		response := pluginapi.ManagementResponse{
			StatusCode: http.StatusOK,
			Headers:    http.Header{},
			Body:       assets.Icon,
		}
		response.Headers.Set("Content-Type", "image/png")
		response.Headers.Set("Cache-Control", "no-cache")
		response.Headers.Set("X-Content-Type-Options", "nosniff")
		return response, nil

	case method == http.MethodGet && (path == legacyStatePath || path == "/api/state"):
		return p.handlePanelStateResponse(), nil

	case method == http.MethodGet && path == managementBasePath+"/usage":
		return p.history.report(false), nil
	case method == http.MethodGet && path == managementBasePath+"/audit":
		return p.history.report(true), nil
	case method == http.MethodGet && path == managementBasePath+"/updates":
		return p.checkUpdate(queryBool(query, "refresh")), nil
	case method == http.MethodPost && path == managementBasePath+"/diagnostics":
		return p.diagnoseAccount(req.Body), nil
	case method == http.MethodPost && path == managementBasePath+"/account/models":
		return p.updateModelRule(req.Body), nil
	case method == http.MethodPost && path == managementBasePath+"/account/refresh":
		return p.refreshAccount(req.Body), nil
	case method == http.MethodGet && path == managementBasePath+"/dashboard":
		return p.handleDashboard(query), nil

	case method == http.MethodGet && path == managementBasePath+"/models":
		return p.handleAccountModels(query), nil

	case method == http.MethodPost && path == managementBasePath+"/account/disabled":
		return p.handleAccountDisabled(req.Body), nil

	case method == http.MethodPost && path == managementBasePath+"/login/start":
		return p.handleLoginStart(req.Body), nil

	case method == http.MethodGet && path == managementBasePath+"/login/poll":
		return p.handleLoginPoll(query), nil

	case method == http.MethodPost && path == managementBasePath+"/transfer/preview":
		return p.handleTransferPreview(req.Body), nil

	case method == http.MethodPost && path == managementBasePath+"/transfer/export":
		return p.handleTransferExport(req.Body), nil

	case method == http.MethodPost && path == managementBasePath+"/transfer/import":
		return p.handleTransferImport(req.Body), nil

	default:
		return managementErrorResponse(http.StatusNotFound, "not found"), nil
	}
}

func normalizeManagementPath(rawPath string, query url.Values) (string, url.Values) {
	path := strings.TrimSpace(rawPath)
	if index := strings.IndexByte(path, '?'); index >= 0 {
		inline := path[index+1:]
		path = path[:index]
		if parsed, err := url.ParseQuery(inline); err == nil {
			if query == nil {
				query = parsed
			} else {
				merged := make(url.Values, len(query)+len(parsed))
				for key, values := range parsed {
					merged[key] = append([]string(nil), values...)
				}
				for key, values := range query {
					merged[key] = append([]string(nil), values...)
				}
				query = merged
			}
		}
	}
	if len(path) > 1 {
		path = strings.TrimRight(path, "/")
	}
	return path, query
}

func managementJSONResponse(status int, payload any) pluginapi.ManagementResponse {
	body, err := json.Marshal(payload)
	if err != nil {
		status = http.StatusInternalServerError
		body = []byte(`{"error":"response encoding failed"}`)
	}
	headers := http.Header{}
	headers.Set("Content-Type", "application/json; charset=utf-8")
	headers.Set("Cache-Control", "no-store")
	headers.Set("X-Content-Type-Options", "nosniff")
	return pluginapi.ManagementResponse{StatusCode: status, Headers: headers, Body: body}
}

func managementErrorResponse(status int, message string) pluginapi.ManagementResponse {
	return managementJSONResponse(status, map[string]any{"error": message})
}

type panelState struct {
	Account struct {
		Name string `json:"name"`
		ID   string `json:"id"`
		Kind string `json:"kind"`
	} `json:"account"`
	Plan    string   `json:"plan"`
	Quota   *float64 `json:"quota"`
	Monthly *float64 `json:"monthly"`
	Long    *float64 `json:"longterm"`
	Daily   *float64 `json:"daily"`
	Models  int      `json:"models"`
	Error   string   `json:"error,omitempty"`
}

func (p *Plugin) handlePanelStateResponse() pluginapi.ManagementResponse {
	response, err := p.buildDashboard(nil)
	if err != nil {
		return managementJSONResponse(http.StatusOK, panelState{
			Models: len(StaticModels(strings.Trim(strings.TrimSpace(p.Config().ModelPrefix), "/"))),
			Error:  err.Error(),
		})
	}
	var st panelState
	st.Models = len(StaticModels(strings.Trim(strings.TrimSpace(p.Config().ModelPrefix), "/")))
	if len(response.Accounts) > 0 {
		selected := &response.Accounts[0]
		for index := range response.Accounts {
			if !response.Accounts[index].Disabled {
				selected = &response.Accounts[index]
				break
			}
		}
		st.Account.Name = selected.Label
		st.Account.ID = selected.AccountID
		st.Account.Kind = selected.Kind
		st.Plan = selected.Plan
		st.Models = selected.Models
		st.Error = selected.Error
		if selected.Quota != nil {
			st.Quota = selected.Quota.Remaining
			st.Monthly = selected.Quota.Monthly
			st.Long = selected.Quota.Longterm
			st.Daily = selected.Quota.Daily
		}
	}
	return managementJSONResponse(http.StatusOK, st)
}

func (p *Plugin) auditManagement(path string, query url.Values, body []byte, response pluginapi.ManagementResponse) {
	id := query.Get("auth_index")
	status := response.StatusCode
	var action string
	switch path {
	case "/dashboard":
		if queryBool(query, "renewal_only") {
			return
		}
		action = "刷新额度"
		var summary struct {
			Accounts []struct {
				Error string `json:"error"`
			} `json:"accounts"`
		}
		if status == 200 && json.Unmarshal(response.Body, &summary) == nil {
			for _, item := range summary.Accounts {
				if item.Error != "" {
					status = 207
					break
				}
			}
		}
	case "/models":
		if !queryBool(query, "refresh") {
			return
		}
		action = "刷新模型"
	case "/login/start":
		action = "发起授权"
	case "/login/poll":
		action = "登录授权"
		var login struct {
			Status string `json:"status"`
		}
		if status == 200 && json.Unmarshal(response.Body, &login) == nil {
			if login.Status == "pending" {
				return
			}
			if login.Status != "success" {
				status = 409
			}
		}
	case "/transfer/export":
		action = "导出账号"
	case "/transfer/import":
		action = "导入账号"
		var result struct {
			Skipped int `json:"skipped"`
		}
		if status == 200 && json.Unmarshal(response.Body, &result) == nil && result.Skipped > 0 {
			status = 207
		}
	case "/updates":
		action = "检查更新"
	case "/account/disabled", "/account/models", "/account/refresh", "/diagnostics":
		var input struct {
			Index    string `json:"auth_index"`
			Disabled bool   `json:"disabled"`
		}
		_ = json.Unmarshal(body, &input)
		id = input.Index
		switch path {
		case "/account/disabled":
			action = "启用账号"
			if input.Disabled {
				action = "禁用账号"
			}
		case "/account/models":
			action = "修改模型规则"
		case "/account/refresh":
			action = "刷新令牌"
		case "/diagnostics":
			action = "账号诊断"
		}
	default:
		return
	}
	p.history.audit(action, id, status)
}
