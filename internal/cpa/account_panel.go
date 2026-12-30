package cpa

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginabi"
	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

type accountQuotaSummary struct {
	Remaining       *float64 `json:"remaining,omitempty"`
	Total           *float64 `json:"total,omitempty"`
	Used            *float64 `json:"used,omitempty"`
	Exceeded        bool     `json:"exceeded,omitempty"`
	Shared          bool     `json:"shared,omitempty"`
	Daily           *float64 `json:"daily,omitempty"`
	Monthly         *float64 `json:"monthly,omitempty"`
	Longterm        *float64 `json:"longterm,omitempty"`
	CreditRemaining *float64 `json:"credit_remaining,omitempty"`
	CreditTotal     *float64 `json:"credit_total,omitempty"`
	ExpiringCredits *float64 `json:"expiring_credits,omitempty"`
	ExpiringAt      string   `json:"expiring_at,omitempty"`

	DailyExpiresAt    string `json:"daily_expires_at,omitempty"`
	MonthlyResetAt    string `json:"monthly_reset_at,omitempty"`
	LongtermExpiresAt string `json:"longterm_expires_at,omitempty"`
	NextResetAt       string `json:"next_reset_at,omitempty"`
}

type dashboardAccount struct {
	StatsKey         string               `json:"stats_key"`
	LastRefresh      string               `json:"last_refresh,omitempty"`
	RenewalAt        string               `json:"renewal_at,omitempty"`
	RenewalError     string               `json:"renewal_error,omitempty"`
	NeedsReauth      bool                 `json:"needs_reauth,omitempty"`
	CanRefresh       bool                 `json:"can_refresh"`
	CanReauthorize   bool                 `json:"can_reauthorize"`
	CooldownUntil    string               `json:"cooldown_until,omitempty"`
	Failures         int                  `json:"failures,omitempty"`
	AuthIndex        string               `json:"auth_index"`
	ID               string               `json:"id,omitempty"`
	Name             string               `json:"name"`
	Label            string               `json:"label"`
	AccountID        string               `json:"account_id,omitempty"`
	UID              string               `json:"uid,omitempty"`
	Kind             string               `json:"kind"`
	Origin           string               `json:"origin,omitempty"`
	Disabled         bool                 `json:"disabled"`
	Unavailable      bool                 `json:"unavailable,omitempty"`
	Status           string               `json:"status,omitempty"`
	StatusMessage    string               `json:"status_message,omitempty"`
	UpdatedAt        string               `json:"updated_at,omitempty"`
	ExpiresAt        string               `json:"expires_at,omitempty"`
	RefreshExpiresAt string               `json:"refresh_expires_at,omitempty"`
	TokenExpired     bool                 `json:"token_expired"`
	Plan             string               `json:"plan,omitempty"`
	Quota            *accountQuotaSummary `json:"quota,omitempty"`
	Models           int                  `json:"models"`
	ModelsSource     string               `json:"models_source"`
	Error            string               `json:"error,omitempty"`
}

type dashboardResponse struct {
	Settings    map[string]any     `json:"settings"`
	Version     string             `json:"version"`
	ModelPrefix string             `json:"model_prefix"`
	AuthDir     string             `json:"auth_dir"`
	ServerTime  string             `json:"server_time"`
	Accounts    []dashboardAccount `json:"accounts"`
}

type managementModel struct {
	ID            string `json:"id"`
	RawID         string `json:"raw_id"`
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	ContextLength int64  `json:"context_length"`
	MaxOutput     int64  `json:"max_output_tokens"`
	Vision        bool   `json:"vision"`
	Reasoning     bool   `json:"reasoning"`
	Excluded      bool   `json:"excluded"`
	Locked        bool   `json:"locked,omitempty"`
}

type accountModelsResponse struct {
	Version   string            `json:"version"`
	AuthIndex string            `json:"auth_index"`
	Label     string            `json:"label"`
	Prefix    string            `json:"prefix"`
	Source    string            `json:"source"`
	Models    []managementModel `json:"models"`
}

func (p *Plugin) buildDashboard(query url.Values) (dashboardResponse, error) {
	authIndex := strings.TrimSpace(query.Get("auth_index"))
	entries, err := p.hostQwenWorkEntries()
	if err != nil {
		return dashboardResponse{}, errors.New("无法读取 CPA 账号列表: " + err.Error())
	}
	if authIndex != "" {
		filtered := make([]pluginapi.HostAuthFileEntry, 0, 1)
		for _, entry := range entries {
			if entry.AuthIndex == authIndex || entry.ID == authIndex {
				filtered = append(filtered, entry)
			}
		}
		entries = filtered
		if len(entries) == 0 {
			return dashboardResponse{}, errors.New("未找到指定账号")
		}
	}

	// The panel syncs the renewal countdown from local CPA state only. It
	// must not turn a countdown tick into a quota request or a token exchange.
	renewalOnly := queryBool(query, "renewal_only")
	accounts := make([]dashboardAccount, len(entries))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for index, entry := range entries {
		wg.Add(1)
		sem <- struct{}{}
		go func(index int, entry pluginapi.HostAuthFileEntry) {
			defer wg.Done()
			defer func() { <-sem }()
			accounts[index] = p.buildDashboardAccount(entry, renewalOnly)
		}(index, entry)
	}
	wg.Wait()

	cfg := p.Config()
	return dashboardResponse{
		Settings:    cfg.panelSettings(),
		Version:     Version,
		ModelPrefix: strings.Trim(strings.TrimSpace(cfg.ModelPrefix), "/"),
		AuthDir:     cfg.AuthDir,
		ServerTime:  time.Now().Format(time.RFC3339),
		Accounts:    accounts,
	}, nil
}

func (p *Plugin) handleDashboard(query url.Values) pluginapi.ManagementResponse {
	response, err := p.buildDashboard(query)
	if err != nil {
		status := http.StatusServiceUnavailable
		if strings.Contains(err.Error(), "未找到指定账号") {
			status = http.StatusNotFound
		}
		return managementErrorResponse(status, err.Error())
	}
	return managementJSONResponse(http.StatusOK, response)
}

func (p *Plugin) buildDashboardAccount(entry pluginapi.HostAuthFileEntry, renewalOnly bool) dashboardAccount {
	authIndex := firstNonEmpty(entry.AuthIndex, entry.ID)
	id := firstNonEmpty(entry.ID, authIndex)
	account := dashboardAccount{
		StatsKey:      statsKey(id),
		AuthIndex:     authIndex,
		ID:            entry.ID,
		Name:          entry.Name,
		Label:         firstNonEmpty(entry.Label, entry.Name, authIndex),
		Disabled:      entry.Disabled,
		Unavailable:   entry.Unavailable,
		Status:        entry.Status,
		StatusMessage: entry.StatusMessage,
		Models:        len(modelDefs),
		ModelsSource:  "fallback",
	}
	account.CooldownUntil, account.Failures = p.routing.health(id)
	if !entry.LastRefresh.IsZero() {
		account.LastRefresh = entry.LastRefresh.Format(time.RFC3339)
	}
	if authIndex == "" {
		account.Error = "宿主未返回 auth_index"
		return account
	}

	record, err := p.hostAuthGet(authIndex)
	if err != nil {
		account.Error = "读取凭证失败: " + err.Error()
		return account
	}
	doc := record.Doc
	account.Name = firstNonEmpty(record.Name, account.Name)
	account.Label = firstNonEmpty(doc.DisplayName, doc.Label, doc.Name, entry.Label, account.Name, authIndex)
	account.AccountID = doc.AccountID
	account.UID = doc.UID
	account.Kind = strings.ToLower(strings.TrimSpace(doc.AuthKind))
	if localAccount(doc) {
		account.Kind = "local"
	} else if account.Kind == "" {
		account.Kind = "oauth"
	}
	account.Origin = firstNonEmpty(doc.Origin, defaultOrigin)
	account.Disabled = entry.Disabled || doc.Disabled
	use := credentialUse{id: id, record: record}
	var cred *credential
	var acct accountContext
	var wallets walletsResponse
	if !account.Disabled && !renewalOnly {
		cred, acct, wallets, err = use.quota(p)
		doc = use.record.Doc
	}
	account.UpdatedAt = doc.UpdatedAt
	account.ExpiresAt = doc.ExpiresAt
	account.RefreshExpiresAt = doc.RefreshExpiresAt
	account.TokenExpired = credentialTokenExpired(doc.ExpiresAt)
	account.CanReauthorize = officialAccount(doc) && doc.UID != ""
	if refreshed, parseErr := time.Parse(time.RFC3339, doc.LastRefresh); parseErr == nil && refreshed.After(entry.LastRefresh) {
		account.LastRefresh = doc.LastRefresh
	}
	if account.Disabled {
		return account
	}
	checkedAt := time.Now()
	account.CanRefresh = canRenew(doc, checkedAt) // Manual refresh does not require auto-renewal.
	if account.CanRefresh {
		if p.Config().AutoRenew {
			account.RenewalAt = renewalAt(doc, checkedAt).Format(time.RFC3339)
		}
		if use.warning == nil {
			use.warning = p.renewals.recentFailure(doc, checkedAt)
		}
	}
	account.NeedsReauth = officialAccount(doc) && !account.CanRefresh
	if use.warning != nil {
		account.RenewalError = use.warning.Error()
		var cause *pluginabi.Error
		if errors.As(use.warning, &cause) && cause.Code == "reauth_required" {
			account.NeedsReauth = true
			account.CanRefresh = false
			account.RenewalAt = ""
		}
	}
	if err != nil {
		account.Error = err.Error()
		return account
	}
	if renewalOnly {
		return account
	}
	if defs, ok := p.cachedModelDefs(cred); ok {
		account.Models = len(defs)
		account.ModelsSource = "cache"
	}
	account.Plan = strings.TrimSpace(acct.Data.Plan.Name)
	now := time.Now()
	account.Quota = p.accountCredits(id, acct, wallets)
	if account.Quota.Shared {
		account.Quota.NextResetAt = p.fetchEnterpriseResetAt(cred)
		if account.Quota.NextResetAt == "" {
			account.Quota.NextResetAt = resolveMonthlyResetTime(acct, wallets, now)
		}
	} else {
		account.Quota.DailyExpiresAt, account.Quota.LongtermExpiresAt = personalBucketResetTimes(wallets, now)
		account.Quota.MonthlyResetAt = resolveMonthlyResetTime(acct, wallets, now)
		if account.Quota.Longterm != nil && *account.Quota.Longterm > 0 && account.Quota.LongtermExpiresAt != "" {
			account.Quota.ExpiringCredits = account.Quota.Longterm
			account.Quota.ExpiringAt = account.Quota.LongtermExpiresAt
		}
	}
	return account
}

func (p *Plugin) accountCredits(id string, acct accountContext, wallets walletsResponse) *accountQuotaSummary {
	shared := hasSharedAccountQuota(acct, wallets)
	summary := &accountQuotaSummary{
		Remaining: acct.Data.Quota.Remaining,
		Total:     acct.Data.Quota.Total,
		Used:      acct.Data.Quota.Used,
		Exceeded:  acct.Data.Quota.Exceeded,
		Shared:    shared,
		Daily:     wallets.Data.DailyCredits.TotalBalance,
		Monthly:   wallets.Data.MonthlyCredits.TotalBalance,
		Longterm:  wallets.Data.LongtermCredits.TotalBalance,
	}
	if shared {
		remaining := nonNegativeFloat(summary.Remaining)
		if summary.Exceeded {
			remaining = 0
		}
		total := nonNegativeFloat(summary.Total)
		summary.CreditRemaining = &remaining
		summary.CreditTotal = &total
	} else {
		if remaining, total, ok := personalCreditTotals(id, wallets); ok {
			if summary.Remaining != nil && (summary.Monthly == nil || summary.Longterm == nil || summary.Daily == nil) {
				remaining = nonNegativeFloat(summary.Remaining)
				total = max(total, remaining)
			}
			if nonNegativeFloat(summary.Total) > 0 {
				total = nonNegativeFloat(summary.Total)
			}
			summary.CreditRemaining = &remaining
			summary.CreditTotal = &total
		} else if summary.Remaining != nil {
			remaining := nonNegativeFloat(summary.Remaining)
			total := nonNegativeFloat(summary.Total)
			summary.CreditRemaining = &remaining
			summary.CreditTotal = &total
		}
	}
	now := time.Now()
	p.routing.observe(id, summary, now)
	if summary.CreditRemaining != nil {
		peak := p.history.snapshot(id, *summary.CreditRemaining, shared, now)
		if !shared && nonNegativeFloat(summary.Total) == 0 && peak > nonNegativeFloat(summary.CreditTotal) {
			summary.CreditTotal = &peak
		}
	}
	return summary
}

func nonNegativeFloat(value *float64) float64 {
	if value == nil || *value < 0 {
		return 0
	}
	return *value
}

func personalCreditTotals(authID string, wallets walletsResponse) (remaining float64, total float64, ok bool) {
	balances := wallets.Data
	monthly := balances.MonthlyCredits.TotalBalance
	longterm := balances.LongtermCredits.TotalBalance
	daily := balances.DailyCredits.TotalBalance
	if monthly == nil && longterm == nil && daily == nil {
		return 0, 0, false
	}
	baselineMu.Lock()
	baseline := loadBaseline()
	baselineMu.Unlock()
	accumulate := func(key string, value *float64) {
		if value == nil || *value < 0 {
			return
		}
		remaining += *value
		peak := baseline.Peaks[key]
		if peak < *value {
			peak = *value
		}
		total += peak
		ok = true
	}
	accumulate(authID+":月度", monthly)
	accumulate(authID+":长期", longterm)
	accumulate(authID+":每日", daily)
	return remaining, total, ok
}

func credentialTokenExpired(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	expiresAt, err := time.Parse(time.RFC3339, raw)
	return err == nil && time.Now().After(expiresAt)
}

func (p *Plugin) handleAccountModels(query url.Values) pluginapi.ManagementResponse {
	authIndex := strings.TrimSpace(query.Get("auth_index"))
	if authIndex == "" {
		return managementErrorResponse(http.StatusBadRequest, "缺少 auth_index")
	}
	record, err := p.hostAuthGet(authIndex)
	if err != nil {
		return managementErrorResponse(http.StatusNotFound, "读取账号失败: "+err.Error())
	}
	if !credentialIsQwenWork(record.Doc) {
		return managementErrorResponse(http.StatusBadRequest, "该凭证不属于千问办公")
	}
	use := credentialUse{record: record}
	cred, err := use.prepare(p, false)
	record = use.record
	if err != nil {
		return managementErrorResponse(http.StatusBadGateway, "账号凭证不可用，请检查登录状态")
	}
	if queryBool(query, "refresh") {
		p.invalidateModelCatalog(cred)
	}
	defs := p.discoverModelDefs(cred)
	source := "fallback"
	if _, ok := p.cachedModelDefs(cred); ok {
		source = "discovered"
	} else if p.hasModelCatalogCache(cred) {
		source = "cached"
	}

	cfg := p.Config()
	prefix := cfg.ModelPrefix
	globalRules := cfg.modelRules()
	models := make([]managementModel, 0, len(defs))
	for _, def := range defs {
		ctxLen := def.ContextLength
		if ctxLen <= 0 {
			ctxLen = defaultModelContextLimit
		}
		outputLen := def.MaxOutput
		if outputLen <= 0 {
			outputLen = defaultModelOutputLimit
		}
		id := def.ID
		if prefix != "" {
			id = prefix + "/" + def.ID
		}
		locked := excludedID(def.ID, prefix, globalRules)
		for _, rule := range record.Doc.ExcludedModels {
			if strings.Contains(rule, "*") && excludedID(def.ID, prefix, []string{rule}) {
				locked = true
				break
			}
		}
		excluded := locked || excludedID(def.ID, prefix, record.Doc.ExcludedModels)
		models = append(models, managementModel{
			ID:            id,
			RawID:         def.ID,
			Name:          firstNonEmpty(def.Name, def.ID),
			Description:   def.Desc,
			ContextLength: ctxLen,
			MaxOutput:     outputLen,
			Vision:        def.Vision,
			Reasoning:     def.Reasoning,
			Excluded:      excluded,
			Locked:        locked,
		})
	}
	return managementJSONResponse(http.StatusOK, accountModelsResponse{
		Version:   Version,
		AuthIndex: authIndex,
		Label:     firstNonEmpty(record.Doc.DisplayName, record.Doc.Label, record.Name, authIndex),
		Prefix:    prefix,
		Source:    source,
		Models:    models,
	})
}

func (p *Plugin) handleAccountDisabled(body []byte) pluginapi.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
		Disabled  *bool  `json:"disabled"`
	}
	if err := decodeManagementBody(body, &req); err != nil {
		return managementErrorResponse(http.StatusBadRequest, err.Error())
	}
	if strings.TrimSpace(req.AuthIndex) == "" || req.Disabled == nil {
		return managementErrorResponse(http.StatusBadRequest, "auth_index 和 disabled 必填")
	}

	p.accountOpMu.Lock()
	defer p.accountOpMu.Unlock()
	record, err := p.hostAuthGet(req.AuthIndex)
	if err != nil {
		return managementErrorResponse(http.StatusNotFound, "读取账号失败: "+err.Error())
	}
	if !credentialIsQwenWork(record.Doc) {
		return managementErrorResponse(http.StatusBadRequest, "该凭证不属于千问办公")
	}
	if record.Name == "" {
		return managementErrorResponse(http.StatusBadGateway, "宿主未返回凭证文件名，无法保存账号状态")
	}
	if err := p.saveAccountPatch(record, map[string]any{"disabled": *req.Disabled}); err != nil {
		return managementErrorResponse(http.StatusBadGateway, "保存账号状态失败")
	}
	if *req.Disabled {
		if cred, err := credentialFromStorage(record.RawJSON, p.Config()); err == nil {
			invalidateSession(cred)
		}
	}
	return managementJSONResponse(http.StatusOK, map[string]any{
		"ok":         true,
		"auth_index": req.AuthIndex,
		"disabled":   *req.Disabled,
		"message":    "账号状态已保存，CPA 将重新加载账号",
	})
}

func (p *Plugin) handleLoginStart(body []byte) pluginapi.ManagementResponse {
	var req struct {
		Index string `json:"auth_index"`
	}
	if len(body) > 0 && decodeManagementBody(body, &req) != nil {
		return managementErrorResponse(400, "登录请求格式无效")
	}
	if req.Index != "" {
		record, err := p.editableAccount(req.Index)
		if err != nil || !officialAccount(record.Doc) || record.Doc.UID == "" {
			return managementErrorResponse(409, "该账号无法验证原身份，请使用添加账号")
		}
	}
	result, err := p.startDeviceLogin(req.Index)
	if err != nil {
		return managementErrorResponse(http.StatusBadGateway, "发起登录失败: "+err.Error())
	}
	start, ok := result.(pluginapi.AuthLoginStartResponse)
	if !ok {
		return managementErrorResponse(http.StatusInternalServerError, "登录响应格式无效")
	}
	return managementJSONResponse(http.StatusOK, map[string]any{
		"provider":   start.Provider,
		"url":        start.URL,
		"state":      start.State,
		"expires_at": start.ExpiresAt,
	})
}

func (p *Plugin) handleLoginPoll(query url.Values) pluginapi.ManagementResponse {
	state := strings.TrimSpace(query.Get("state"))
	if state == "" {
		return managementErrorResponse(http.StatusBadRequest, "缺少登录 state")
	}
	pollRequest, err := json.Marshal(pluginapi.AuthLoginPollRequest{State: state})
	if err != nil {
		return managementErrorResponse(http.StatusInternalServerError, "登录请求编码失败")
	}
	loginMu.Lock()
	target := ""
	if st := logins[state]; st != nil {
		target = st.reauthIndex
	}
	loginMu.Unlock()
	result, err := p.handleAuthLoginPoll(pollRequest)
	if err != nil {
		return managementErrorResponse(http.StatusBadGateway, "轮询登录失败: "+err.Error())
	}
	poll, ok := result.(pluginapi.AuthLoginPollResponse)
	if !ok {
		return managementErrorResponse(http.StatusInternalServerError, "登录响应格式无效")
	}
	if poll.Status != pluginapi.AuthLoginStatusSuccess {
		status := string(poll.Status)
		if status == "" {
			status = "pending"
		}
		return managementJSONResponse(http.StatusOK, map[string]any{
			"status":  status,
			"message": poll.Message,
		})
	}

	auth := poll.Auth
	var doc credentialFile
	_ = json.Unmarshal(auth.StorageJSON, &doc)
	fileName := strings.TrimSpace(auth.FileName)
	if fileName == "" {
		fileName = importCredentialFileName(doc)
	}
	normalized, err := normalizeImportedCredential(auth.StorageJSON, fileName)
	if err != nil {
		return managementErrorResponse(http.StatusBadGateway, "登录成功，但凭证格式无效: "+err.Error())
	}
	p.accountOpMu.Lock()
	var saveErr error
	if target != "" {
		var record hostAuthRecord
		record, saveErr = p.editableAccount(target)
		if saveErr == nil {
			fileName = record.Name
			saveErr = p.replaceOAuth(record, doc)
		}
	} else {
		saveErr = p.hostAuthSave(fileName, normalized)
	}
	p.accountOpMu.Unlock()
	if saveErr != nil {
		if target != "" {
			return managementErrorResponse(http.StatusConflict, saveErr.Error())
		}
		return managementErrorResponse(http.StatusBadGateway, "登录成功，但保存到 CPA 失败: "+saveErr.Error())
	}
	return managementJSONResponse(http.StatusOK, map[string]any{
		"status":  "success",
		"message": "登录成功，账号已保存",
		"auth": map[string]any{
			"id":        auth.ID,
			"label":     firstNonEmpty(auth.Label, doc.DisplayName, doc.Label),
			"file_name": credentialBaseName(fileName),
		},
	})
}

func (p *Plugin) handleTransferPreview(body []byte) pluginapi.ManagementResponse {
	var req struct {
		Text string `json:"text"`
	}
	if err := decodeManagementBody(body, &req); err != nil {
		return managementErrorResponse(http.StatusBadRequest, err.Error())
	}
	entries, err := p.hostQwenWorkEntries()
	if err != nil {
		return managementErrorResponse(http.StatusServiceUnavailable, "无法读取 CPA 账号列表: "+err.Error())
	}
	records, err := prepareTransferRecords(req.Text, existingAuthNames(entries))
	if err != nil {
		return managementErrorResponse(http.StatusBadRequest, err.Error())
	}
	return managementJSONResponse(http.StatusOK, map[string]any{"records": records})
}

func (p *Plugin) handleTransferImport(body []byte) pluginapi.ManagementResponse {
	var req struct {
		Text    string `json:"text"`
		Indexes []int  `json:"indexes"`
	}
	if err := decodeManagementBody(body, &req); err != nil {
		return managementErrorResponse(http.StatusBadRequest, err.Error())
	}
	if len(req.Indexes) == 0 {
		return managementErrorResponse(http.StatusBadRequest, "请至少选择一个待导入账号")
	}
	entries, err := p.hostQwenWorkEntries()
	if err != nil {
		return managementErrorResponse(http.StatusServiceUnavailable, "无法读取 CPA 账号列表: "+err.Error())
	}
	records, err := prepareTransferRecords(req.Text, existingAuthNames(entries))
	if err != nil {
		return managementErrorResponse(http.StatusBadRequest, err.Error())
	}

	type importError struct {
		Index  int    `json:"index"`
		Reason string `json:"reason"`
	}
	imported := 0
	overwritten := 0
	skipped := 0
	failures := make([]importError, 0)

	selected := make(map[int]bool, len(req.Indexes))
	for _, index := range req.Indexes {
		if index < 0 || index >= len(records) {
			skipped++
			failures = append(failures, importError{Index: index, Reason: "索引超出范围"})
			continue
		}
		selected[index] = true
	}
	if len(selected) == 0 {
		return managementErrorResponse(http.StatusBadRequest, "未选择有效的待导入账号")
	}

	p.accountOpMu.Lock()
	defer p.accountOpMu.Unlock()
	entries, err = p.hostQwenWorkEntries()
	if err != nil {
		return managementErrorResponse(http.StatusServiceUnavailable, "无法读取 CPA 账号列表: "+err.Error())
	}
	existing := existingAuthEntries(entries)
	touched := make(map[string]bool)

	for _, record := range records {
		if !selected[record.Index] {
			continue
		}
		if !record.Valid {
			skipped++
			failures = append(failures, importError{Index: record.Index, Reason: firstNonEmpty(record.Reason, "凭证无效")})
			continue
		}

		entry, exists := existing[strings.ToLower(record.FileName)]
		saveName := record.FileName
		rawToSave := record.Raw
		if exists {
			existingRecord, getErr := p.hostAuthGet(firstNonEmpty(entry.AuthIndex, entry.ID))
			if getErr != nil {
				skipped++
				failures = append(failures, importError{Index: record.Index, Reason: "读取现有凭证失败: " + getErr.Error()})
				continue
			}
			mergedRaw, mergeErr := mergeImportedCredential(existingRecord.RawJSON, record.Raw)
			if mergeErr != nil {
				skipped++
				failures = append(failures, importError{Index: record.Index, Reason: mergeErr.Error()})
				continue
			}
			rawToSave = mergedRaw
			saveName = firstNonEmpty(credentialBaseName(existingRecord.Name), credentialBaseName(entry.Name), credentialBaseName(entry.Path), record.FileName)
		}
		if touched[strings.ToLower(saveName)] {
			skipped++
			failures = append(failures, importError{Index: record.Index, Reason: "同批次存在重复凭证文件"})
			continue
		}
		normalized, normalizeErr := normalizeImportedCredential(rawToSave, saveName)
		if normalizeErr != nil {
			skipped++
			failures = append(failures, importError{Index: record.Index, Reason: normalizeErr.Error()})
			continue
		}
		if saveErr := p.hostAuthSave(saveName, normalized); saveErr != nil {
			skipped++
			failures = append(failures, importError{Index: record.Index, Reason: saveErr.Error()})
			continue
		}
		touched[strings.ToLower(saveName)] = true
		imported++
		if exists {
			overwritten++
		}
	}
	return managementJSONResponse(http.StatusOK, map[string]any{
		"imported":    imported,
		"overwritten": overwritten,
		"skipped":     skipped,
		"errors":      failures,
	})
}

func (p *Plugin) handleTransferExport(body []byte) pluginapi.ManagementResponse {
	var req struct {
		AuthIndexes []string `json:"auth_indexes"`
	}
	if err := decodeManagementBody(body, &req); err != nil {
		return managementErrorResponse(http.StatusBadRequest, err.Error())
	}
	if len(req.AuthIndexes) == 0 {
		return managementErrorResponse(http.StatusBadRequest, "请至少选择一个账号")
	}
	entries, err := p.hostQwenWorkEntries()
	if err != nil {
		return managementErrorResponse(http.StatusServiceUnavailable, "无法读取 CPA 账号列表: "+err.Error())
	}
	allowed := make(map[string]string, len(entries)*2)
	for _, entry := range entries {
		if entry.AuthIndex != "" {
			allowed[entry.AuthIndex] = entry.AuthIndex
		}
		if entry.ID != "" {
			allowed[entry.ID] = firstNonEmpty(entry.AuthIndex, entry.ID)
		}
	}

	accounts := make([]json.RawMessage, 0, len(req.AuthIndexes))
	files := make([]string, 0, len(req.AuthIndexes))
	seen := make(map[string]bool)
	for _, requested := range req.AuthIndexes {
		key := strings.TrimSpace(requested)
		authIndex, ok := allowed[key]
		if !ok || seen[authIndex] {
			continue
		}
		record, err := p.hostAuthGet(authIndex)
		if err != nil || !credentialIsQwenWork(record.Doc) {
			continue
		}
		seen[authIndex] = true
		accounts = append(accounts, append(json.RawMessage(nil), record.RawJSON...))
		files = append(files, firstNonEmpty(credentialBaseName(record.Name), credentialBaseName(record.Path), importCredentialFileName(record.Doc)))
	}
	if len(accounts) == 0 {
		return managementErrorResponse(http.StatusNotFound, "没有可导出的选中账号")
	}
	return managementJSONResponse(http.StatusOK, map[string]any{
		"exported_at": time.Now().Format(time.RFC3339),
		"files":       files,
		"accounts":    accounts,
	})
}

func existingAuthEntries(entries []pluginapi.HostAuthFileEntry) map[string]pluginapi.HostAuthFileEntry {
	out := make(map[string]pluginapi.HostAuthFileEntry, len(entries))
	for _, entry := range entries {
		name := firstNonEmpty(credentialBaseName(entry.Name), credentialBaseName(entry.Path))
		if name != "" && name != "." {
			out[strings.ToLower(name)] = entry
		}
	}
	return out
}

func existingAuthNames(entries []pluginapi.HostAuthFileEntry) map[string]bool {
	out := make(map[string]bool, len(entries))
	for name := range existingAuthEntries(entries) {
		out[name] = true
	}
	return out
}

func decodeManagementBody(body []byte, out any) error {
	if len(bytes.TrimSpace(body)) == 0 {
		return errors.New("请求体不能为空")
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New("请求 JSON 格式无效")
	}
	return nil
}

func queryBool(query url.Values, key string) bool {
	value := strings.TrimSpace(query.Get(key))
	return value == "1" || strings.EqualFold(value, "true") || strings.EqualFold(value, "yes")
}
