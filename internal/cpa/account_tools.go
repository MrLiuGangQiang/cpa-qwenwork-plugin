package cpa

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

func (p *Plugin) editableAccount(index string) (hostAuthRecord, error) {
	record, err := p.hostAuthGet(index)
	if err != nil || !credentialIsQwenWork(record.Doc) || record.AuthIndex != strings.TrimSpace(index) {
		return hostAuthRecord{}, errors.New("未找到对应的千问办公账号")
	}
	if _, err := validateCredentialFileName(record.Name); err != nil {
		return hostAuthRecord{}, err
	}
	return record, nil
}

// Preserve all provider/host extension fields, even unknown JSON numbers.
func patchCredential(raw []byte, patch map[string]any) ([]byte, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, errors.New("凭证无效")
	}
	for key, v := range patch {
		encoded, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		fields[key] = encoded
	}
	return json.Marshal(fields)
}

func (p *Plugin) saveAccountPatch(record hostAuthRecord, patch map[string]any) error {
	raw, err := patchCredential(record.RawJSON, patch)
	if err != nil {
		return err
	}
	return p.hostAuthSave(record.Name, raw)
}

func (p *Plugin) updateModelRule(body []byte) pluginapi.ManagementResponse {
	var req struct {
		Index    string `json:"auth_index"`
		Model    string `json:"model"`
		Excluded *bool  `json:"excluded"`
	}
	if decodeManagementBody(body, &req) != nil || req.Excluded == nil || strings.TrimSpace(req.Index) == "" || req.Model == "" || len(req.Model) > 160 || strings.ContainsAny(req.Model, "*\r\n\t ") {
		return managementErrorResponse(400, "请指定账号和单个模型 ID")
	}
	p.accountOpMu.Lock()
	defer p.accountOpMu.Unlock()
	record, err := p.editableAccount(req.Index)
	if err != nil {
		return managementErrorResponse(400, err.Error())
	}
	cfg := p.Config()
	if excludedID(req.Model, cfg.ModelPrefix, cfg.modelRules()) {
		return managementErrorResponse(409, "模型被插件全局规则排除，请先修改全局规则")
	}
	// Never remove wildcard rules or rules for models absent from today's catalog.
	rules := []string{}
	for _, rule := range record.Doc.ExcludedModels {
		if excludedID(req.Model, cfg.ModelPrefix, []string{rule}) {
			if strings.Contains(rule, "*") {
				return managementErrorResponse(409, "模型被账号通配规则排除，不能用单个开关覆盖")
			}
			continue
		}
		rules = append(rules, rule)
	}
	if *req.Excluded {
		rules = append(rules, req.Model)
	}
	if err := p.saveAccountPatch(record, map[string]any{"excluded_models": rules}); err != nil {
		return managementErrorResponse(502, "保存模型规则失败")
	}
	return managementJSONResponse(200, map[string]any{"excluded": *req.Excluded})
}

func (p *Plugin) replaceOAuth(record hostAuthRecord, next credentialFile) error {
	if next.Token == "" || next.UID == "" || record.Doc.UID != next.UID || !officialAccount(record.Doc) {
		return errors.New("登录账号与原账号不一致或无法确认身份，原凭证未修改")
	}
	next.LastRefresh = time.Now().Format(time.RFC3339)
	patch := oauthPatch(next)
	patch["machine_id"] = next.MachineID
	if err := p.saveAccountPatch(record, patch); err != nil {
		return errors.New("写入 CPA 失败，请重新授权")
	}
	p.invalidateOAuth(record.Doc)
	return nil
}

func (p *Plugin) refreshAccount(body []byte) pluginapi.ManagementResponse {
	var req struct {
		Index string `json:"auth_index"`
	}
	if decodeManagementBody(body, &req) != nil || strings.TrimSpace(req.Index) == "" {
		return managementErrorResponse(400, "缺少账号")
	}
	record, err := p.editableAccount(req.Index)
	if err != nil {
		return managementErrorResponse(400, err.Error())
	}
	if !canRenew(record.Doc, time.Now()) {
		return managementErrorResponse(409, "当前账号不能手动刷新，请重新授权或在本机客户端登录")
	}
	updated, err := p.renewStored(record)
	if err != nil {
		return managementErrorResponse(502, err.Error())
	}
	return managementJSONResponse(200, map[string]any{"ok": true, "expires_at": updated.Doc.ExpiresAt})
}

type diagnosticCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Latency int64  `json:"latency_ms"`
}

// Explicitly read-only. Refreshing a rotating OAuth token is a separate action.
// The exported report intentionally has no IDs, upstream bodies, URLs or errors.
func (p *Plugin) diagnoseAccount(body []byte) pluginapi.ManagementResponse {
	var req struct {
		Index string `json:"auth_index"`
	}
	if decodeManagementBody(body, &req) != nil || strings.TrimSpace(req.Index) == "" {
		return managementErrorResponse(400, "缺少账号")
	}
	start := time.Now()
	var checks []diagnosticCheck
	check := func(name string, test func() string) {
		t := time.Now()
		status := test()
		checks = append(checks, diagnosticCheck{name, status, time.Since(t).Milliseconds()})
	}
	var doc credentialFile
	var cred *credential
	check("凭证读取", func() string {
		record, err := p.editableAccount(req.Index)
		if err != nil {
			return "不可用"
		}
		doc = record.Doc
		if doc.Disabled {
			return "已禁用"
		}
		cred, err = credentialFromStorage(record.RawJSON, p.Config())
		if err != nil || cred == nil || cred.token == "" {
			cred = nil
			return "不可用"
		}
		return "正常"
	})
	if cred != nil {
		check("访问令牌", func() string {
			if credentialTokenExpired(doc.ExpiresAt) {
				return "已过期"
			}
			if _, err := time.Parse(time.RFC3339, doc.ExpiresAt); err != nil {
				return "无有效到期时间"
			}
			return "正常"
		})
		check("刷新条件", func() string {
			if localAccount(doc) {
				return "本机客户端管理"
			}
			if !canRenew(doc, time.Now()) {
				return "需重新授权"
			}
			return "具备刷新令牌（未轮换）"
		})
		var acct accountContext
		var wallets walletsResponse
		check("账户信息", func() string {
			ctx, cancel := context.WithTimeout(p.ctx, 8*time.Second)
			defer cancel()
			if fetchJSONWithContext(ctx, cred, cred.origin+"/api/v1/adapter/user/account-context?include=user,plan,quota", &acct) != nil {
				return "查询失败"
			}
			if acct.Data.Plan.Name == "" && acct.Data.Quota.Remaining == nil {
				return "缺少套餐与额度"
			}
			return "正常"
		})
		check("积分钱包", func() string {
			ctx, cancel := context.WithTimeout(p.ctx, 8*time.Second)
			defer cancel()
			if fetchJSONWithContext(ctx, cred, cred.origin+"/api/v1/adapter/user/wallets", &wallets) != nil {
				return "查询失败"
			}
			if wallets.Data.MonthlyCredits.TotalBalance == nil && wallets.Data.DailyCredits.TotalBalance == nil && wallets.Data.LongtermCredits.TotalBalance == nil {
				return "无钱包数据"
			}
			return "正常"
		})
		if hasSharedAccountQuota(acct, wallets) {
			check("企业共享额度", func() string {
				if p.fetchEnterpriseResetAt(cred) == "" {
					return "未取得重置时间"
				}
				return "正常"
			})
		}
		check("动态模型目录", func() string {
			p.ensureModelDiscoveryIdentity(cred)
			_, degraded, ok := p.fetchRemoteModelCatalog(cred)
			if !ok {
				return "不可用（使用内置兜底）"
			}
			if degraded {
				return "部分接口不可用"
			}
			return "正常"
		})
	}
	return managementJSONResponse(http.StatusOK, map[string]any{"version": Version, "at": start, "checks": checks})
}
