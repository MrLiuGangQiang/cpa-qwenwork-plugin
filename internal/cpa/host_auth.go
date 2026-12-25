package cpa

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginabi"
	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

type hostAuthRecord struct {
	AuthIndex string
	Name      string
	Path      string
	RawJSON   []byte
	Doc       credentialFile
}

func (p *Plugin) callHostResult(method string, request any) (json.RawMessage, error) {
	raw, err := p.callHost(method, request)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		OK     *bool            `json:"ok"`
		Result json.RawMessage  `json:"result"`
		Error  *pluginabi.Error `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("invalid %s response", method)
	}
	if envelope.OK != nil && !*envelope.OK {
		message := "host callback failed"
		if envelope.Error != nil && strings.TrimSpace(envelope.Error.Message) != "" {
			message = envelope.Error.Message
		}
		return nil, errors.New(message)
	}
	if len(envelope.Result) == 0 {
		if envelope.OK == nil {
			return raw, nil
		}
		return json.RawMessage(`{}`), nil
	}
	return envelope.Result, nil
}

func (p *Plugin) hostAuthList() ([]pluginapi.HostAuthFileEntry, error) {
	result, err := p.callHostResult(pluginabi.MethodHostAuthList, struct{}{})
	if err != nil {
		return nil, err
	}
	var payload struct {
		Files []pluginapi.HostAuthFileEntry `json:"files"`
	}
	if err := json.Unmarshal(result, &payload); err != nil {
		return nil, errors.New("无法解析宿主的账号列表")
	}
	return payload.Files, nil
}

func isQwenWorkHostEntry(entry pluginapi.HostAuthFileEntry) bool {
	provider := strings.ToLower(strings.TrimSpace(entry.Provider))
	typ := strings.ToLower(strings.TrimSpace(entry.Type))
	id := strings.ToLower(strings.TrimSpace(entry.ID))
	name := strings.ToLower(strings.TrimSpace(entry.Name))
	return provider == ProviderID || typ == ProviderID ||
		strings.HasPrefix(id, ProviderID+"-") || strings.HasPrefix(name, ProviderID+"-")
}

func (p *Plugin) hostQwenWorkEntries() ([]pluginapi.HostAuthFileEntry, error) {
	entries, err := p.hostAuthList()
	if err != nil {
		return nil, err
	}
	out := make([]pluginapi.HostAuthFileEntry, 0, len(entries))
	for _, entry := range entries {
		if isQwenWorkHostEntry(entry) {
			out = append(out, entry)
		}
	}
	return out, nil
}

func (p *Plugin) hostAuthGet(authIndex string) (hostAuthRecord, error) {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return hostAuthRecord{}, errors.New("缺少 auth_index")
	}
	result, err := p.callHostResult(pluginabi.MethodHostAuthGet, struct {
		AuthIndex string `json:"auth_index"`
	}{AuthIndex: authIndex})
	if err != nil {
		return hostAuthRecord{}, err
	}
	var payload struct {
		AuthIndex string          `json:"auth_index"`
		Name      string          `json:"name"`
		Path      string          `json:"path"`
		JSON      json.RawMessage `json:"json"`
	}
	if err := json.Unmarshal(result, &payload); err != nil {
		return hostAuthRecord{}, errors.New("无法解析宿主返回的凭证")
	}
	raw := bytes.TrimSpace(payload.JSON)
	if len(raw) > 0 && raw[0] == '"' {
		var encoded string
		if err := json.Unmarshal(raw, &encoded); err == nil {
			raw = bytes.TrimSpace([]byte(encoded))
		}
	}
	if len(raw) == 0 {
		return hostAuthRecord{}, errors.New("宿主返回了空凭证")
	}
	var doc credentialFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		return hostAuthRecord{}, errors.New("凭证 JSON 格式无效")
	}
	recordIndex := strings.TrimSpace(payload.AuthIndex)
	if recordIndex == "" {
		recordIndex = authIndex
	}
	name := credentialBaseName(payload.Name)
	if name == "" {
		name = credentialBaseName(payload.Path)
	}
	if name == "" {
		if entries, listErr := p.hostQwenWorkEntries(); listErr == nil {
			for _, entry := range entries {
				if entry.AuthIndex == authIndex || entry.ID == authIndex || entry.AuthIndex == recordIndex || entry.ID == recordIndex {
					name = firstNonEmpty(credentialBaseName(entry.Name), credentialBaseName(entry.Path))
					break
				}
			}
		}
	}
	return hostAuthRecord{
		AuthIndex: recordIndex,
		Name:      name,
		Path:      strings.TrimSpace(payload.Path),
		RawJSON:   append([]byte(nil), raw...),
		Doc:       doc,
	}, nil
}

func credentialBaseName(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" {
		return ""
	}
	value = strings.ReplaceAll(value, "\\", "/")
	if index := strings.LastIndexByte(value, '/'); index >= 0 {
		value = value[index+1:]
	}
	return strings.TrimSpace(value)
}

func validateCredentialFileName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || name == "." || name == ".." {
		return "", errors.New("凭证文件名无效")
	}
	if strings.ContainsAny(name, `/\\<>:"|?*`) {
		return "", errors.New("凭证文件名不能包含路径或非法字符")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("凭证文件名包含控制字符")
		}
	}
	lower := strings.ToLower(name)
	if !strings.HasSuffix(lower, ".json") {
		return "", errors.New("凭证文件名必须以 .json 结尾")
	}
	if lower != ProviderID+".json" && !strings.HasPrefix(lower, ProviderID+"-") {
		return "", errors.New("只能保存千问办公凭证文件")
	}
	return name, nil
}

func (p *Plugin) hostAuthSave(name string, raw []byte) error {
	name, err := validateCredentialFileName(name)
	if err != nil {
		return err
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || !json.Valid(raw) {
		return errors.New("凭证 JSON 格式无效")
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return errors.New("凭证必须是 JSON 对象")
	}
	_, err = p.callHostResult(pluginabi.MethodHostAuthSave, struct {
		Name string          `json:"name"`
		JSON json.RawMessage `json:"json"`
	}{
		Name: name,
		JSON: json.RawMessage(raw),
	})
	return err
}

func credentialIsQwenWork(doc credentialFile) bool {
	found := false
	for _, raw := range []string{doc.Type, doc.Provider, doc.OAuthProvider} {
		value := strings.ToLower(strings.TrimSpace(raw))
		if value == "" {
			continue
		}
		if value != ProviderID {
			return false
		}
		found = true
	}
	if found {
		return true
	}
	accountID := strings.ToLower(strings.TrimSpace(doc.AccountID))
	if accountID == ProviderID || strings.HasPrefix(accountID, ProviderID+"-") {
		return true
	}
	return strings.TrimSpace(doc.Token) != "" || strings.TrimSpace(doc.AuthDir) != ""
}

func safeCredentialAccountID(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" || len(value) > 120 || value == "." || value == ".." || strings.Contains(value, "..") {
		return ""
	}
	for _, ch := range value {
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-' || ch == '.' {
			continue
		}
		return ""
	}
	return value
}

func importCredentialFileName(doc credentialFile) string {
	base := safeCredentialAccountID(doc.AccountID)
	if base == "" {
		switch {
		case strings.EqualFold(strings.TrimSpace(doc.AuthKind), "local") || strings.TrimSpace(doc.Token) == "" && strings.TrimSpace(doc.AuthDir) != "":
			base = ProviderID + "-local"
		case strings.TrimSpace(doc.UID) != "":
			base = ProviderID + "-" + shortHash(strings.TrimSpace(doc.UID))
		case strings.TrimSpace(doc.Token) != "":
			base = ProviderID + "-" + tokenSuffix(strings.TrimSpace(doc.Token))
		default:
			base = ProviderID + "-account"
		}
	}
	if !strings.HasPrefix(strings.ToLower(base), ProviderID) {
		base = ProviderID + "-" + base
	}
	if len(base) > 120 {
		base = base[:120]
	}
	return base + ".json"
}

func normalizeImportedCredential(raw []byte, fileName string) ([]byte, error) {
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, errors.New("凭证必须是 JSON 对象")
	}
	var doc credentialFile
	_ = json.Unmarshal(raw, &doc)
	setIfBlank := func(key, value string) {
		if existing, ok := object[key].(string); !ok || strings.TrimSpace(existing) == "" {
			object[key] = value
		}
	}
	setIfBlank("type", ProviderID)
	setIfBlank("provider", ProviderID)
	setIfBlank("oauth_provider", ProviderID)
	if existing, ok := object["account_id"].(string); !ok || strings.TrimSpace(existing) == "" {
		object["account_id"] = strings.TrimSuffix(credentialBaseName(fileName), filepath.Ext(fileName))
	}
	if strings.TrimSpace(doc.AuthKind) == "" {
		switch {
		case strings.TrimSpace(doc.Token) != "":
			object["auth_kind"] = "oauth"
			doc.AuthKind = "oauth"
		case strings.TrimSpace(doc.AuthDir) != "":
			object["auth_kind"] = "local"
			doc.AuthKind = "local"
		}
	}
	if strings.EqualFold(strings.TrimSpace(doc.AuthKind), "local") {
		setIfBlank("key_source", "local")
	} else if strings.EqualFold(strings.TrimSpace(doc.AuthKind), "oauth") {
		setIfBlank("key_source", "oauth")
	}
	return json.Marshal(object)
}

func mergeImportedCredential(existingRaw, importedRaw []byte) ([]byte, error) {
	var base map[string]any
	if err := json.Unmarshal(existingRaw, &base); err != nil || base == nil {
		return nil, errors.New("现有凭证 JSON 格式无效")
	}
	var incoming map[string]any
	if err := json.Unmarshal(importedRaw, &incoming); err != nil || incoming == nil {
		return nil, errors.New("导入凭证必须是 JSON 对象")
	}
	preserveNonEmpty := map[string]bool{
		"account_id":               true,
		"refresh_token":            true,
		"expires_at":               true,
		"refresh_token_expires_at": true,
		"machine_id":               true,
		"uid":                      true,
		"origin":                   true,
		"display_name":             true,
		"label":                    true,
		"name":                     true,
		"excluded_models":          true,
		"file_name":                true,
	}
	for key, value := range incoming {
		if preserveNonEmpty[key] {
			if value == nil {
				continue
			}
			if text, ok := value.(string); ok && strings.TrimSpace(text) == "" {
				if previous, hasPrevious := base[key].(string); hasPrevious && strings.TrimSpace(previous) != "" {
					continue
				}
			}
		}
		base[key] = value
	}
	base["updated_at"] = time.Now().Format(time.RFC3339)
	return json.Marshal(base)
}

type transferRecord struct {
	Index           int             `json:"index"`
	FileName        string          `json:"file_name"`
	Label           string          `json:"label"`
	AccountID       string          `json:"account_id,omitempty"`
	UID             string          `json:"uid,omitempty"`
	Kind            string          `json:"kind,omitempty"`
	Origin          string          `json:"origin,omitempty"`
	Disabled        bool            `json:"disabled"`
	HasToken        bool            `json:"has_token"`
	HasRefreshToken bool            `json:"has_refresh_token"`
	Valid           bool            `json:"valid"`
	Exists          bool            `json:"exists"`
	Reason          string          `json:"reason,omitempty"`
	Raw             json.RawMessage `json:"-"`
	Doc             credentialFile  `json:"-"`
}

func parseTransferPayload(text string) ([]json.RawMessage, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, errors.New("请粘贴或选择账号 JSON 文件")
	}
	var list []json.RawMessage
	if json.Unmarshal([]byte(trimmed), &list) == nil {
		return list, nil
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &envelope); err != nil {
		return nil, errors.New("JSON 格式无效")
	}
	for _, key := range []string{"accounts", "data", "records"} {
		if raw, ok := envelope[key]; ok {
			var nested []json.RawMessage
			if json.Unmarshal(raw, &nested) == nil {
				return nested, nil
			}
		}
	}
	return []json.RawMessage{json.RawMessage(trimmed)}, nil
}

func prepareTransferRecords(text string, existingNames map[string]bool) ([]transferRecord, error) {
	items, err := parseTransferPayload(text)
	if err != nil {
		return nil, err
	}
	out := make([]transferRecord, 0, len(items))
	for index, raw := range items {
		rec := transferRecord{Index: index, Raw: append(json.RawMessage(nil), raw...)}
		var doc credentialFile
		if err := json.Unmarshal(raw, &doc); err != nil {
			rec.Reason = "JSON 字段无效"
			out = append(out, rec)
			continue
		}
		rec.Doc = doc
		if !credentialIsQwenWork(doc) {
			rec.Reason = "不是千问办公凭证"
			out = append(out, rec)
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(doc.AuthKind))
		switch {
		case kind == "local" || (kind == "" && strings.TrimSpace(doc.Token) == "" && strings.TrimSpace(doc.AuthDir) != ""):
			if strings.TrimSpace(doc.AuthDir) == "" {
				rec.Reason = "本机凭证缺少 auth_dir"
				out = append(out, rec)
				continue
			}
			rec.Kind = "local"
		default:
			if strings.TrimSpace(doc.Token) == "" {
				rec.Reason = "OAuth 凭证缺少 token"
				out = append(out, rec)
				continue
			}
			rec.Kind = "oauth"
		}
		rec.FileName = importCredentialFileName(doc)
		rec.Label = firstNonEmpty(doc.DisplayName, doc.Label, doc.Name, doc.UID, rec.FileName)
		rec.AccountID = doc.AccountID
		rec.UID = doc.UID
		rec.Origin = firstNonEmpty(doc.Origin, defaultOrigin)
		rec.Disabled = doc.Disabled
		rec.HasToken = strings.TrimSpace(doc.Token) != ""
		rec.HasRefreshToken = strings.TrimSpace(doc.RefreshToken) != ""
		rec.Exists = existingNames[strings.ToLower(rec.FileName)]
		rec.Valid = true
		out = append(out, rec)
	}
	return out, nil
}
