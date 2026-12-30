package cpa

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginabi"
	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

const (
	renewalLead          = 10 * time.Minute
	unknownLifetimeCheck = 50 * time.Minute
)

func localAccount(doc credentialFile) bool {
	kind := strings.TrimSpace(doc.AuthKind)
	return strings.EqualFold(kind, "local") || strings.EqualFold(strings.TrimSpace(doc.KeySource), "local") ||
		(kind == "" && strings.TrimSpace(doc.AuthDir) != "")
}

func officialAccount(doc credentialFile) bool {
	// Older OAuth files may lack auth_kind. Never rotate a desktop client's grant.
	kind := strings.TrimSpace(doc.AuthKind)
	oauth := strings.EqualFold(kind, "oauth") || (kind == "" && doc.RefreshToken != "")
	return oauth && !localAccount(doc) && credentialIsQwenWork(doc) &&
		strings.TrimRight(strings.TrimSpace(firstNonEmpty(doc.Origin, defaultOrigin)), "/") == defaultOrigin
}

func canRenew(doc credentialFile, now time.Time) bool {
	if doc.Disabled || !officialAccount(doc) || strings.TrimSpace(doc.RefreshToken) == "" {
		return false
	}
	expires, err := time.Parse(time.RFC3339, strings.TrimSpace(doc.RefreshExpiresAt))
	return err != nil || expires.After(now)
}

// The unknown-lifetime fallback must never postpone an already due credential.
func renewalAt(doc credentialFile, now time.Time) time.Time {
	if !canRenew(doc, now) {
		return time.Time{}
	}
	if strings.TrimSpace(doc.Token) == "" {
		return now
	}
	last, _ := time.Parse(time.RFC3339, doc.LastRefresh)
	expiry, err := time.Parse(time.RFC3339, strings.TrimSpace(doc.ExpiresAt))
	due := expiry.Add(-renewalLead)
	if err != nil {
		base := last
		if base.IsZero() {
			base, _ = time.Parse(time.RFC3339, doc.UpdatedAt)
		}
		if base.IsZero() || base.After(now) {
			base = now
		}
		due = base.Add(unknownLifetimeCheck)
	} else if !last.IsZero() && !last.After(now) && !due.After(last) && expiry.After(last) {
		// A freshly rotated short-lived token must not cause a refresh loop.
		due = last.Add(expiry.Sub(last) / 2)
	}
	if end, err := time.Parse(time.RFC3339, strings.TrimSpace(doc.RefreshExpiresAt)); err == nil {
		// Only one early attempt if the provider keeps a fixed grant expiry.
		if grantDue := end.Add(-renewalLead); grantDue.Before(due) && grantDue.After(last) {
			due = grantDue
		}
	}
	if due.Before(now) {
		return now
	}
	return due
}

// CPA's scheduler treats NextRefreshAfter as a not-before gate, not a periodic
// refresh policy. Supply an interval as well, including after every rotation.
func (p *Plugin) scheduleRenewal(auth *pluginapi.AuthData, doc credentialFile, now time.Time) {
	if !p.Config().AutoRenew {
		return
	}
	due := renewalAt(doc, now)
	if due.IsZero() {
		return
	}
	auth.NextRefreshAfter = due
	if auth.Metadata == nil {
		auth.Metadata = make(map[string]any)
	}
	if auth.Attributes == nil {
		auth.Attributes = make(map[string]string)
	}
	auth.Metadata["auth_kind"] = "oauth"
	auth.Metadata["oauth_provider"] = ProviderID
	auth.Attributes["oauth_provider"] = ProviderID
	// After a successful refresh CPA clears the gate and uses last + interval.
	// Keep expires_at in StorageJSON only: setting it in Metadata too makes CPA
	// subtract the entire interval from expiry and renew long-lived tokens early.
	auth.Attributes["refresh_interval_seconds"] = strconv.FormatInt(max(1, int64(due.Sub(now)/time.Second)), 10)
}

func oauthPatch(doc credentialFile) map[string]any {
	return map[string]any{
		"auth_kind": "oauth", "token": doc.Token, "expires_at": doc.ExpiresAt,
		"refresh_token": doc.RefreshToken, "refresh_token_expires_at": doc.RefreshExpiresAt,
		"updated_at": doc.UpdatedAt, "qwenwork_last_refresh_at": doc.LastRefresh,
	}
}

func (p *Plugin) invalidateOAuth(doc credentialFile) {
	if doc.Token == "" {
		return
	}
	old := &credential{token: doc.Token, origin: defaultOrigin}
	invalidateSession(old)
	p.invalidateModelCatalog(old)
}

// Persist only through CPA. A host-triggered auth.refresh returns the updated
// storage to the host; it must not call host.auth.save recursively.
func (p *Plugin) handleAuthRefresh(raw []byte) (any, error) {
	var req pluginapi.AuthRefreshRequest
	var doc credentialFile
	if json.Unmarshal(raw, &req) != nil || json.Unmarshal(req.StorageJSON, &doc) != nil {
		return nil, pluginabi.NewError("invalid_request", "无法解析千问办公凭证", 400)
	}
	disabled, _ := req.Metadata["disabled"].(bool)
	auth := pluginapi.AuthData{
		Provider: ProviderID, ID: req.AuthID, Label: firstNonEmpty(doc.DisplayName, doc.Label, "千问办公"),
		Disabled: doc.Disabled || disabled, StorageJSON: req.StorageJSON,
		Metadata:   map[string]any{"note": doc.Note, "uid": doc.UID, "auth_kind": doc.AuthKind, "machine_id": doc.MachineID},
		Attributes: map[string]string{"auth_provider": ProviderID},
	}
	// The host merges previous attributes back into refresh responses.
	if req.Attributes["refresh_interval_seconds"] != "" {
		auth.Attributes["refresh_interval_seconds"] = "0"
	}
	// A runtime config change can leave an old host callback queued. Suppress
	// that callback as well as new schedules, without disabling manual refresh.
	if auth.Disabled || localAccount(doc) || !p.Config().AutoRenew {
		return pluginapi.AuthRefreshResponse{Auth: auth}, nil
	}
	next, err := p.rotateGrant(doc)
	if err != nil {
		p.history.audit("认证续期", req.AuthID, err.HTTPStatus)
		return nil, err
	}
	storage, patchErr := patchCredential(req.StorageJSON, oauthPatch(next))
	if patchErr != nil {
		return nil, pluginabi.NewError("refresh_failed", "无法更新千问办公凭证", 500)
	}
	auth.StorageJSON = storage
	p.scheduleRenewal(&auth, next, time.Now())
	p.history.audit("认证续期", req.AuthID, 200)
	return pluginapi.AuthRefreshResponse{Auth: auth, NextRefreshAfter: auth.NextRefreshAfter}, nil
}

// Coalesce host, manual and request-driven refreshes of the same old grant.
// Retain only the token patch briefly for requests queued with stale storage
// and for a retry of a failed host save. Never cache other credential fields.
type renewalGroup struct {
	mu    sync.Mutex
	calls map[[32]byte]*renewalCall
}

type renewalCall struct {
	done      chan struct{}
	until     time.Time
	tokens    deviceTokens
	refreshed string
	err       *pluginabi.Error
}

type deviceTokens struct {
	Token            string `json:"token"`
	DeviceToken      string `json:"device_token"`
	RefreshToken     string `json:"refresh_token"`
	ExpiresAt        string `json:"expires_at"`
	RefreshExpiresAt string `json:"refresh_token_expires_at"`
}

func signInRequired() *pluginabi.Error {
	return pluginabi.NewError("reauth_required", "千问办公刷新令牌不可用或已失效，请重新授权", http.StatusUnauthorized)
}

func renewalKey(doc credentialFile) [32]byte {
	return sha256.Sum256([]byte(doc.Token + "\x00" + doc.RefreshToken))
}

// Inspect only completed exchanges, without consuming a grant or waiting for
// an in-flight request. Changing the token pair naturally clears old failures.
func (g *renewalGroup) recentFailure(doc credentialFile, now time.Time) error {
	key := renewalKey(doc)
	g.mu.Lock()
	defer g.mu.Unlock()
	if c := g.calls[key]; c != nil && now.Before(c.until) && c.err != nil {
		return c.err
	}
	return nil
}

func (p *Plugin) rotateGrant(doc credentialFile) (credentialFile, *pluginabi.Error) {
	now := time.Now()
	if !canRenew(doc, now) {
		return doc, signInRequired()
	}
	if p.ctx.Err() != nil {
		return doc, pluginabi.NewError("refresh_failed", "插件正在关闭", 503)
	}
	key := renewalKey(doc)
	g := &p.renewals
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[[32]byte]*renewalCall)
	}
	for k, c := range g.calls {
		if !c.until.IsZero() && !now.Before(c.until) {
			delete(g.calls, k)
		}
	}
	call := g.calls[key]
	if call == nil {
		call = &renewalCall{done: make(chan struct{})}
		g.calls[key] = call
		g.mu.Unlock()
		call.tokens, call.err = p.exchangeGrant(doc.RefreshToken)
		finished := time.Now()
		call.refreshed = finished.Format(time.RFC3339)
		if call.err == nil {
			p.invalidateOAuth(doc)
		}
		g.mu.Lock()
		call.until = finished.Add(time.Minute)
		if call.err == nil {
			if exp, parseErr := time.Parse(time.RFC3339, call.tokens.ExpiresAt); parseErr == nil && exp.Before(call.until) {
				call.until = exp
			}
		} else if call.err.Code == "reauth_required" {
			call.until = finished.Add(15 * time.Minute)
		}
		close(call.done)
		g.mu.Unlock()
	} else {
		g.mu.Unlock()
		select {
		case <-call.done:
		case <-p.ctx.Done():
			return doc, pluginabi.NewError("refresh_failed", "插件正在关闭", 503)
		}
	}
	if call.err != nil {
		return doc, call.err
	}
	doc.Token = call.tokens.Token
	doc.ExpiresAt = call.tokens.ExpiresAt
	if rotated := strings.TrimSpace(call.tokens.RefreshToken); rotated != "" && rotated != doc.RefreshToken {
		// A replacement grant does not inherit its predecessor's expiry.
		doc.RefreshToken, doc.RefreshExpiresAt = rotated, call.tokens.RefreshExpiresAt
	} else {
		doc.RefreshExpiresAt = firstNonEmpty(call.tokens.RefreshExpiresAt, doc.RefreshExpiresAt)
	}
	doc.LastRefresh, doc.UpdatedAt = call.refreshed, call.refreshed
	doc.AuthKind = "oauth"
	return doc, nil
}

func (p *Plugin) exchangeGrant(refreshToken string) (deviceTokens, *pluginabi.Error) {
	var out deviceTokens
	body, _ := json.Marshal(map[string]string{"refresh_token": refreshToken, "client_id": oauthClientID, "redirect_uri": oauthRedirect})
	ctx, cancel := context.WithTimeout(p.ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, defaultOrigin+"/api/v1/deviceToken/refresh", bytes.NewReader(body))
	if err != nil {
		return out, pluginabi.NewError("refresh_failed", "无法创建续期请求", 500)
	}
	req.Header.Set("Content-Type", "application/json")
	// Do not forward the grant in a redirected POST or include server bodies in errors.
	client := *httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return out, pluginabi.NewError("refresh_failed", "认证续期暂时失败，请检查网络后重试", 502)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 400 || resp.StatusCode == 401 || resp.StatusCode == 403 {
		return out, signInRequired()
	}
	if resp.StatusCode != 200 {
		return out, pluginabi.NewError("refresh_failed", "认证续期失败，HTTP "+strconv.Itoa(resp.StatusCode), 502)
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil || json.Unmarshal(raw, &out) != nil || firstNonEmpty(out.Token, out.DeviceToken) == "" || credentialTokenExpired(out.ExpiresAt) {
		return deviceTokens{}, pluginabi.NewError("refresh_failed", "续期接口未返回有效的访问令牌", 502)
	}
	out.Token = strings.TrimSpace(firstNonEmpty(out.Token, out.DeviceToken))
	out.DeviceToken = ""
	return out, nil
}

// Authenticated gateway endpoints use the OAuth device token. A rejection here
// is distinct from rejection of a short-lived MaaS ticket by chat/completions.
var errDeviceUnauthorized = errors.New("千问办公访问令牌已失效")

// renewStored is for paths on which CPA is not itself persisting auth.refresh.
// Check the account both before sending its grant and just before patching it.
// Network I/O must not hold the account write lock.
func (p *Plugin) renewStored(record hostAuthRecord) (hostAuthRecord, error) {
	current := func() (hostAuthRecord, error) {
		latest, err := p.editableAccount(record.AuthIndex)
		if err != nil || latest.Doc.Disabled || !officialAccount(latest.Doc) ||
			(record.Name != "" && latest.Name != record.Name) ||
			(record.Doc.AccountID != "" && latest.Doc.AccountID != record.Doc.AccountID) ||
			(record.Doc.UID != "" && latest.Doc.UID != record.Doc.UID) {
			return record, errors.New("账号已变更或不可用，已停止续期")
		}
		return latest, nil
	}
	latest, err := current()
	if err != nil {
		return record, err
	}
	if latest.Doc.Token != record.Doc.Token || latest.Doc.RefreshToken != record.Doc.RefreshToken {
		// A prior request has already committed a replacement. Never overwrite it.
		if (record.Doc.UID != "" || record.Doc.AccountID != "") && latest.Doc.Token != "" && !credentialTokenExpired(latest.Doc.ExpiresAt) {
			return latest, nil
		}
		return record, errors.New("账号凭证已变更，请重试")
	}
	next, refreshErr := p.rotateGrant(latest.Doc)
	if refreshErr != nil {
		return record, refreshErr
	}
	p.accountOpMu.Lock()
	defer p.accountOpMu.Unlock()
	latest, err = current()
	if err != nil {
		return record, err
	}
	if latest.Doc.Token == next.Token && latest.Doc.RefreshToken == next.RefreshToken &&
		latest.Doc.ExpiresAt == next.ExpiresAt && latest.Doc.RefreshExpiresAt == next.RefreshExpiresAt && latest.Doc.LastRefresh == next.LastRefresh {
		return latest, nil
	}
	if latest.Doc.Token != record.Doc.Token || latest.Doc.RefreshToken != record.Doc.RefreshToken {
		return record, errors.New("续期时凭证已变更，未覆盖新凭证")
	}
	updated, err := patchCredential(latest.RawJSON, oauthPatch(next))
	if err != nil || json.Unmarshal(updated, &latest.Doc) != nil {
		return record, errors.New("无法生成续期凭证")
	}
	if p.hostAuthSave(latest.Name, updated) != nil {
		return record, errors.New("续期结果未能保存到 CPA，请检查凭证目录后重试")
	}
	latest.RawJSON = updated
	return latest, nil
}

// One proactive or reactive renewal per operation, before starting any stream.
type credentialUse struct {
	record    hostAuthRecord
	id        string
	invalid   bool
	attempted bool
	warning   error
}

func storedUse(id, index string, raw []byte, metadata map[string]any) credentialUse {
	u := credentialUse{id: id, record: hostAuthRecord{AuthIndex: index, RawJSON: raw}}
	u.invalid = len(raw) > 0 && json.Unmarshal(raw, &u.record.Doc) != nil
	if disabled, _ := metadata["disabled"].(bool); disabled {
		u.record.Doc.Disabled = true
	}
	return u
}

func (u *credentialUse) renew(p *Plugin) error {
	u.attempted = true
	id := firstNonEmpty(u.id, u.record.Doc.AccountID)
	// Executor RPCs identify their account by ID, not its runtime index. Never
	// guess a filename or rotate a grant we cannot first locate in CPA.
	if u.record.AuthIndex == "" && id != "" {
		entries, err := p.hostQwenWorkEntries()
		if err != nil {
			return errors.New("无法读取 CPA 账号，未执行续期")
		}
		for _, entry := range entries {
			if entry.ID == id && !entry.Disabled && !entry.RuntimeOnly {
				u.record.AuthIndex = entry.AuthIndex
				break
			}
		}
	}
	if u.record.AuthIndex == "" {
		return errors.New("未找到可保存的 CPA 账号，未执行续期")
	}
	next, err := p.renewStored(u.record)
	if err != nil {
		status := http.StatusBadGateway
		var cause *pluginabi.Error
		if errors.As(err, &cause) {
			status = cause.HTTPStatus
		}
		p.history.audit("自动续期", u.record.AuthIndex, status)
		return err
	}
	p.history.audit("自动续期", u.record.AuthIndex, 200)
	u.record = next
	return nil
}

func (u *credentialUse) prepare(p *Plugin, rejected bool) (*credential, error) {
	if u.invalid {
		return nil, pluginabi.NewError("invalid_request", "无法解析千问办公凭证", 400)
	}
	doc := u.record.Doc
	now := time.Now()
	if doc.Disabled {
		return nil, pluginabi.NewError("auth_disabled", "账号已禁用", 403)
	}
	due := renewalAt(doc, now)
	if due.IsZero() && officialAccount(doc) && (rejected || strings.TrimSpace(doc.Token) == "" || credentialTokenExpired(doc.ExpiresAt)) {
		return nil, signInRequired()
	}
	cfg := p.Config()
	if !cfg.AutoRenew {
		if !due.IsZero() && (rejected || strings.TrimSpace(doc.Token) == "" || credentialTokenExpired(doc.ExpiresAt)) {
			return nil, pluginabi.NewError("manual_refresh_required", "自动续期已关闭，请在账号详情中手动刷新令牌", http.StatusUnauthorized)
		}
		if rejected {
			return nil, errDeviceUnauthorized
		}
		return credentialFromFile(doc, cfg)
	}
	if rejected && (u.attempted || due.IsZero()) {
		// If an early refresh failed and the gateway rejects the old token too,
		// keep the actual cause (e.g. an outage), not a misleading terminal 401.
		if u.warning != nil {
			return nil, u.warning
		}
		return nil, errDeviceUnauthorized
	}
	if rejected || (!due.IsZero() && !due.After(now)) {
		if err := u.renew(p); err != nil {
			// An early refresh can fail while the old token is still usable.
			u.warning = err
			var upstream *pluginabi.Error
			if !errors.As(err, &upstream) {
				return nil, pluginabi.NewError("refresh_failed", err.Error(), 502)
			}
			if rejected || strings.TrimSpace(doc.Token) == "" || credentialTokenExpired(doc.ExpiresAt) {
				return nil, upstream
			}
		}
	}
	return credentialFromFile(u.record.Doc, cfg)
}
