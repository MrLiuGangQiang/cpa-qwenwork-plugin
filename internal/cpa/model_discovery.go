package cpa

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	qwenworkCosyVersion        = "1.1.59"
	qwenworkCosyClientType     = "6"
	qwenworkCosyProduct        = "qoder_work"
	qwenworkCosyScene          = "qwork"
	qwenworkModelListPath      = "/algo/api/v2/model/list?Encode=1"
	qwenworkChatModesPath      = "/api/desktop/chat-modes"
	modelCatalogTTL            = 15 * time.Minute
	degradedModelCatalogTTL    = 5 * time.Minute
	modelDiscoveryTimeout      = 15 * time.Second
	maxModelCatalogBody        = 4 << 20
	dynamicModelDefaultContext = 131072
	dynamicModelDefaultOutput  = 32768
	qwenworkCosyPublicKeyPEM   = `-----BEGIN PUBLIC KEY-----
MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDA8iMH5c02LilrsERw9t6Pv5Nc
4k6Pz1EaDicBMpdpxKduSZu5OANqUq8er4GM95omAGIOPOh+Nx0spthYA2BqGz+l
6HRkPJ7S236FZz73In/KVuLnwI8JJ2CbuJap8kvheCCZpmAWpb/cPx/3Vr/J6I17
XcW+ML9FoCI6AOvOzwIDAQAB
-----END PUBLIC KEY-----`
)

var (
	cosyPubKeyOnce sync.Once
	cosyPubKey     *rsa.PublicKey
	cosyPubKeyErr  error
)

type cachedModelCatalog struct {
	defs      []modelDef
	expiresAt time.Time
	degraded  bool
}

type rawModelEntry struct {
	Key                string `json:"key"`
	DisplayName        string `json:"display_name"`
	Name               string `json:"name"`
	Description        string `json:"description"`
	IsVL               *bool  `json:"is_vl"`
	IsReasoning        *bool  `json:"is_reasoning"`
	MaxInputTokens     *int64 `json:"max_input_tokens"`
	ContextWindow      *int64 `json:"context_window"`
	MaxOutputTokens    *int64 `json:"max_output_tokens"`
	MaxCompletionToken *int64 `json:"max_completion_tokens"`
	Enable             *bool  `json:"enable"`
	Frontier           *bool  `json:"frontier"`
	I18n               struct {
		DisplayName json.RawMessage `json:"display_name"`
		Description json.RawMessage `json:"description"`
	} `json:"i18n"`
}

type modelCatalogBuilder struct {
	order   []string
	entries map[string]rawModelEntry
}

func newModelCatalogBuilder() *modelCatalogBuilder {
	return &modelCatalogBuilder{entries: make(map[string]rawModelEntry)}
}

func (b *modelCatalogBuilder) addFirst(entry rawModelEntry) {
	entry = normalizeRawModelEntry(entry)
	if entry.Key == "" {
		return
	}
	if _, exists := b.entries[entry.Key]; exists {
		return
	}
	b.order = append(b.order, entry.Key)
	b.entries[entry.Key] = entry
}

func (b *modelCatalogBuilder) merge(entry rawModelEntry) {
	entry = normalizeRawModelEntry(entry)
	if entry.Key == "" {
		return
	}
	if prev, exists := b.entries[entry.Key]; exists {
		b.entries[entry.Key] = mergeRawModelEntry(prev, entry)
		return
	}
	b.order = append(b.order, entry.Key)
	b.entries[entry.Key] = entry
}

func (b *modelCatalogBuilder) defs() []modelDef {
	out := make([]modelDef, 0, len(b.order))
	for _, key := range b.order {
		if def, ok := rawModelEntryToDef(b.entries[key]); ok {
			out = append(out, def)
		}
	}
	return out
}

func normalizeRawModelEntry(entry rawModelEntry) rawModelEntry {
	entry.Key = strings.TrimSpace(entry.Key)
	if strings.TrimSpace(entry.DisplayName) == "" {
		entry.DisplayName = firstNonEmpty(localizedValue(entry.I18n.DisplayName), entry.Name)
	}
	if strings.TrimSpace(entry.Description) == "" {
		entry.Description = localizedValue(entry.I18n.Description)
	}
	entry.DisplayName = strings.TrimSpace(entry.DisplayName)
	entry.Name = strings.TrimSpace(entry.Name)
	entry.Description = strings.TrimSpace(entry.Description)
	return entry
}

func localizedValue(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.TrimSpace(text)
	}
	var values map[string]string
	if json.Unmarshal(raw, &values) != nil {
		return ""
	}
	normalized := make(map[string]string, len(values))
	for key, value := range values {
		normalized[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(value)
	}
	for _, key := range []string{"zh", "zh-cn", "zh_cn", "zh-hans", "zh-hant", "en", "en-us"} {
		if value := normalized[key]; value != "" {
			return value
		}
	}
	for _, value := range normalized {
		if value != "" {
			return value
		}
	}
	return ""
}

func mergeRawModelEntry(base, override rawModelEntry) rawModelEntry {
	out := base
	out.Key = override.Key
	if override.DisplayName != "" {
		out.DisplayName = override.DisplayName
	}
	if override.Name != "" {
		out.Name = override.Name
	}
	if override.Description != "" {
		out.Description = override.Description
	}
	if override.IsVL != nil {
		out.IsVL = override.IsVL
	}
	if override.IsReasoning != nil {
		out.IsReasoning = override.IsReasoning
	}
	if override.MaxInputTokens != nil {
		out.MaxInputTokens = override.MaxInputTokens
	}
	if override.ContextWindow != nil {
		out.ContextWindow = override.ContextWindow
	}
	if override.MaxOutputTokens != nil {
		out.MaxOutputTokens = override.MaxOutputTokens
	}
	if override.MaxCompletionToken != nil {
		out.MaxCompletionToken = override.MaxCompletionToken
	}
	if override.Enable != nil {
		out.Enable = override.Enable
	}
	if override.Frontier != nil {
		out.Frontier = override.Frontier
	}
	if len(override.I18n.DisplayName) > 0 {
		out.I18n.DisplayName = override.I18n.DisplayName
	}
	if len(override.I18n.Description) > 0 {
		out.I18n.Description = override.I18n.Description
	}
	return out
}

func rawModelEntryToDef(entry rawModelEntry) (modelDef, bool) {
	key := strings.TrimSpace(entry.Key)
	if key == "" || (entry.Enable != nil && !*entry.Enable) {
		return modelDef{}, false
	}
	ctxLen := int64(0)
	if entry.MaxInputTokens != nil {
		ctxLen = *entry.MaxInputTokens
	}
	if ctxLen <= 0 && entry.ContextWindow != nil {
		ctxLen = *entry.ContextWindow
	}
	if ctxLen <= 0 {
		ctxLen = dynamicModelDefaultContext
	}
	outputLen := int64(0)
	if entry.MaxOutputTokens != nil {
		outputLen = *entry.MaxOutputTokens
	}
	if outputLen <= 0 && entry.MaxCompletionToken != nil {
		outputLen = *entry.MaxCompletionToken
	}
	if outputLen <= 0 {
		outputLen = dynamicModelDefaultOutput
	}
	return modelDef{
		ID:            key,
		Name:          firstNonEmpty(entry.DisplayName, entry.Name, key),
		Desc:          strings.TrimSpace(entry.Description),
		Vision:        boolValue(entry.IsVL),
		Reasoning:     boolValue(entry.IsReasoning),
		ContextLength: ctxLen,
		MaxOutput:     outputLen,
	}, true
}

func boolValue(value *bool) bool {
	return value != nil && *value
}

func parseModelList(body []byte) []rawModelEntry {
	var root map[string]json.RawMessage
	if json.Unmarshal(body, &root) != nil || len(root) == 0 {
		return nil
	}
	maps := []map[string]json.RawMessage{root}
	if dataRaw := root["data"]; len(dataRaw) > 0 {
		var nested map[string]json.RawMessage
		if json.Unmarshal(dataRaw, &nested) == nil && len(nested) > 0 {
			maps = append(maps, nested)
		}
	}

	seen := make(map[string]bool)
	out := make([]rawModelEntry, 0)
	for _, scenes := range maps {
		for _, scene := range []string{"qwork", "chat", "app"} {
			var entries []rawModelEntry
			if json.Unmarshal(scenes[scene], &entries) != nil {
				continue
			}
			for _, entry := range entries {
				entry = normalizeRawModelEntry(entry)
				if entry.Key == "" || seen[entry.Key] {
					continue
				}
				seen[entry.Key] = true
				out = append(out, entry)
			}
		}
		if len(out) > 0 {
			break
		}
	}
	return out
}

func parseChatModes(body []byte) ([]rawModelEntry, bool) {
	var root map[string]json.RawMessage
	if json.Unmarshal(body, &root) != nil || len(root) == 0 {
		return nil, false
	}
	catalogRaw, exists := root["catalog"]
	if !exists {
		return nil, false
	}
	var catalog []rawModelEntry
	if json.Unmarshal(catalogRaw, &catalog) != nil {
		return nil, false
	}

	tierKeys := make(map[string]bool)
	for _, entry := range catalog {
		entry = normalizeRawModelEntry(entry)
		if entry.Key != "" && entry.Frontier != nil && !*entry.Frontier {
			tierKeys[entry.Key] = true
		}
	}

	positions := make(map[string]int)
	out := make([]rawModelEntry, 0, len(catalog))
	for _, entry := range catalog {
		entry = normalizeRawModelEntry(entry)
		if entry.Key == "" || tierKeys[entry.Key] {
			continue
		}
		if index, exists := positions[entry.Key]; exists {
			out[index] = mergeRawModelEntry(out[index], entry)
			continue
		}
		positions[entry.Key] = len(out)
		out = append(out, entry)
	}
	return out, true
}

func (p *Plugin) modelCacheKey(cred *credential) string {
	sum := sha256.Sum256([]byte(cred.origin + "\x00" + cred.token))
	return hex.EncodeToString(sum[:16])
}

func (p *Plugin) ensureModelDiscoveryIdentity(cred *credential) {
	if cred == nil || strings.TrimSpace(cred.uid) != "" || strings.TrimSpace(cred.token) == "" {
		return
	}
	target := strings.TrimRight(strings.TrimSpace(cred.origin), "/") + "/api/v1/adapter/user/account-context?include=user,plan"
	headers := make(http.Header)
	headers.Set("Accept", "application/json")
	headers.Set("Accept-Encoding", "identity")
	headers.Set("Authorization", "Bearer "+cred.token)
	addDesktopClientHeaders(headers)
	body, err := p.fetchModelCatalogURL(target, headers)
	if err != nil {
		return
	}
	var out struct {
		Data struct {
			User struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				Username string `json:"username"`
				Email    string `json:"email"`
			} `json:"user"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &out) != nil {
		return
	}
	cred.uid = strings.TrimSpace(out.Data.User.ID)
	if cred.label == "" {
		cred.label = firstNonEmpty(out.Data.User.Name, out.Data.User.Username)
	}
	if cred.email == "" {
		cred.email = strings.TrimSpace(out.Data.User.Email)
	}
}

func cloneModelDefs(defs []modelDef) []modelDef {
	return append([]modelDef(nil), defs...)
}

func (p *Plugin) cachedModelDefs(cred *credential) ([]modelDef, bool) {
	if cred == nil || strings.TrimSpace(cred.token) == "" {
		return nil, false
	}
	cacheKey := p.modelCacheKey(cred)
	p.modelMu.Lock()
	cached, ok := p.modelCache[cacheKey]
	p.modelMu.Unlock()
	if !ok || len(cached.defs) == 0 || !time.Now().Before(cached.expiresAt) {
		return nil, false
	}
	return cloneModelDefs(cached.defs), true
}

func (p *Plugin) hasModelCatalogCache(cred *credential) bool {
	if cred == nil || strings.TrimSpace(cred.token) == "" {
		return false
	}
	p.modelMu.Lock()
	cached, ok := p.modelCache[p.modelCacheKey(cred)]
	p.modelMu.Unlock()
	return ok && len(cached.defs) > 0
}

func (p *Plugin) invalidateModelCatalog(cred *credential) {
	if cred == nil || strings.TrimSpace(cred.token) == "" {
		return
	}
	p.modelMu.Lock()
	delete(p.modelCache, p.modelCacheKey(cred))
	p.modelMu.Unlock()
}

func (p *Plugin) discoverModelDefs(cred *credential) []modelDef {
	if cred == nil || strings.TrimSpace(cred.token) == "" {
		return cloneModelDefs(modelDefs)
	}
	if defs, ok := p.cachedModelDefs(cred); ok {
		return defs
	}

	cacheKey := p.modelCacheKey(cred)
	p.modelMu.Lock()
	cached, hasCached := p.modelCache[cacheKey]
	p.modelMu.Unlock()

	p.ensureModelDiscoveryIdentity(cred)
	defs, degraded, ok := p.fetchRemoteModelCatalog(cred)

	if ok && len(defs) > 0 {
		ttl := modelCatalogTTL
		if degraded {
			ttl = degradedModelCatalogTTL
		}
		finishedAt := time.Now()
		p.modelMu.Lock()
		if p.modelCache == nil {
			p.modelCache = make(map[string]cachedModelCatalog)
		}
		for key, entry := range p.modelCache {
			if !finishedAt.Before(entry.expiresAt) {
				delete(p.modelCache, key)
			}
		}
		p.modelCache[cacheKey] = cachedModelCatalog{
			defs:      cloneModelDefs(defs),
			expiresAt: finishedAt.Add(ttl),
			degraded:  degraded,
		}
		p.modelMu.Unlock()
		return defs
	}

	if hasCached && len(cached.defs) > 0 {
		return cloneModelDefs(cached.defs)
	}
	return cloneModelDefs(modelDefs)
}

func (p *Plugin) isDynamicModelKnown(cred *credential, model string) bool {
	for _, def := range p.discoverModelDefs(cred) {
		if def.ID == model {
			return true
		}
	}
	return false
}

type modelEndpointResult struct {
	entries []rawModelEntry
	ok      bool
}

func (p *Plugin) fetchRemoteModelCatalog(cred *credential) ([]modelDef, bool, bool) {
	var modelListResult modelEndpointResult
	var chatModesResult modelEndpointResult
	var wg sync.WaitGroup

	canFetchModelList := strings.TrimSpace(cred.uid) != "" && strings.TrimSpace(cred.token) != ""
	if canFetchModelList {
		wg.Add(1)
		go func() {
			defer wg.Done()
			entries, err := p.fetchModelList(cred)
			modelListResult = modelEndpointResult{entries: entries, ok: err == nil}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		entries, ok, err := p.fetchChatModes(cred)
		chatModesResult = modelEndpointResult{entries: entries, ok: ok && err == nil}
	}()
	wg.Wait()

	builder := newModelCatalogBuilder()
	if len(modelListResult.entries) > 0 {
		for _, entry := range modelListResult.entries {
			builder.addFirst(entry)
		}
	}
	if len(chatModesResult.entries) > 0 {
		for _, entry := range chatModesResult.entries {
			builder.merge(entry)
		}
	}
	defs := builder.defs()
	if len(defs) == 0 {
		return nil, false, false
	}

	modelListOK := modelListResult.ok && len(modelListResult.entries) > 0
	chatModesOK := chatModesResult.ok
	degraded := modelListOK && !chatModesOK
	return defs, degraded, true
}

func (p *Plugin) fetchModelList(cred *credential) ([]rawModelEntry, error) {
	target := strings.TrimRight(strings.TrimSpace(cred.origin), "/") + qwenworkModelListPath
	headers, err := buildCosyHeaders(target, cred, "", time.Now().Unix())
	if err != nil {
		return nil, err
	}
	addDesktopClientHeaders(headers)
	body, err := p.fetchModelCatalogURL(target, headers)
	if err != nil {
		return nil, err
	}
	entries := parseModelList(body)
	if len(entries) == 0 {
		return nil, errors.New("model list response contained no models")
	}
	return entries, nil
}

func (p *Plugin) fetchChatModes(cred *credential) ([]rawModelEntry, bool, error) {
	target := strings.TrimRight(strings.TrimSpace(cred.origin), "/") + qwenworkChatModesPath
	headers := make(http.Header)
	headers.Set("Accept", "application/json")
	headers.Set("Accept-Encoding", "identity")
	headers.Set("Authorization", "Bearer "+cred.token)
	addDesktopClientHeaders(headers)
	body, err := p.fetchModelCatalogURL(target, headers)
	if err != nil {
		return nil, false, err
	}
	entries, ok := parseChatModes(body)
	if !ok {
		return nil, false, errors.New("chat-modes response contained no catalog")
	}
	return entries, true, nil
}

func addDesktopClientHeaders(headers http.Header) {
	if headers == nil {
		return
	}
	headers.Set("User-Agent", "qoderwork/"+clientVersion)
	headers.Set("X-Request-Id", newUUID())
	headers.Set("X-QwenWork-Channel", "stable")
	for key, value := range clientHeaders() {
		headers.Set(key, value)
	}
}

func (p *Plugin) fetchModelCatalogURL(target string, headers http.Header) ([]byte, error) {
	parent := p.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, modelDiscoveryTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	for key, values := range headers {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxModelCatalogBody))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncate(string(body), 200))
	}
	return body, nil
}

func loadCosyPublicKey() (*rsa.PublicKey, error) {
	cosyPubKeyOnce.Do(func() {
		block, _ := pem.Decode([]byte(qwenworkCosyPublicKeyPEM))
		if block == nil {
			cosyPubKeyErr = errors.New("invalid COSY RSA public key")
			return
		}
		pub, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			cosyPubKeyErr = err
			return
		}
		rsaPub, ok := pub.(*rsa.PublicKey)
		if !ok {
			cosyPubKeyErr = errors.New("COSY public key is not RSA")
			return
		}
		cosyPubKey = rsaPub
	})
	return cosyPubKey, cosyPubKeyErr
}

func pkcs7Pad(in []byte, blockSize int) []byte {
	padding := blockSize - (len(in) % blockSize)
	return append(in, bytes.Repeat([]byte{byte(padding)}, padding)...)
}

func cosyUserBlob(cred *credential) (infoB64 string, wrappedKeyB64 string, err error) {
	pub, err := loadCosyPublicKey()
	if err != nil {
		return "", "", err
	}
	raw, err := json.Marshal(map[string]string{
		"uid":                  cred.uid,
		"aid":                  "",
		"name":                 cred.label,
		"email":                cred.email,
		"security_oauth_token": cred.token,
	})
	if err != nil {
		return "", "", err
	}

	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", "", err
	}
	aesKey := []byte(hex.EncodeToString(rnd[:]))
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return "", "", err
	}
	padded := pkcs7Pad(raw, aes.BlockSize)
	encrypted := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, aesKey).CryptBlocks(encrypted, padded)

	wrapped, err := rsa.EncryptPKCS1v15(rand.Reader, pub, aesKey)
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(encrypted), base64.StdEncoding.EncodeToString(wrapped), nil
}

func cosyMachineOS() string {
	switch runtime.GOOS {
	case "darwin":
		return "MacOS"
	case "windows":
		return "Windows"
	case "linux":
		return "Linux"
	default:
		return runtime.GOOS
	}
}

func buildCosyHeaders(targetURL string, cred *credential, body string, ts int64) (http.Header, error) {
	if cred == nil {
		return nil, errors.New("missing credential")
	}
	if strings.TrimSpace(cred.uid) == "" || strings.TrimSpace(cred.token) == "" {
		return nil, errors.New("credential missing uid or token")
	}
	machineID := strings.TrimSpace(cred.machineID)
	if machineID == "" {
		machineID = newUUID()
	}
	info, wrappedKey, err := cosyUserBlob(cred)
	if err != nil {
		return nil, err
	}
	payloadRaw, err := json.Marshal(map[string]string{
		"version":     "v1",
		"requestId":   newUUID(),
		"info":        info,
		"cosyVersion": qwenworkCosyVersion,
		"ideVersion":  "",
	})
	if err != nil {
		return nil, err
	}
	payloadB64 := base64.StdEncoding.EncodeToString(payloadRaw)

	parsed, err := url.Parse(targetURL)
	if err != nil {
		return nil, err
	}
	signPath := parsed.Path
	if strings.HasPrefix(signPath, "/algo") {
		signPath = strings.TrimPrefix(signPath, "/algo")
	}
	tsStr := strconv.FormatInt(ts, 10)
	sigSum := md5.Sum([]byte(payloadB64 + "\n" + wrappedKey + "\n" + tsStr + "\n" + body + "\n" + signPath))

	headers := make(http.Header)
	headers.Set("Accept", "application/json")
	headers.Set("Accept-Encoding", "identity")
	headers.Set("Content-Type", "application/json")
	headers.Set("Authorization", "Bearer COSY."+payloadB64+"."+hex.EncodeToString(sigSum[:]))
	headers.Set("Cosy-Business-Product", qwenworkCosyProduct)
	headers.Set("Cosy-Business-Type", "agent")
	headers.Set("Cosy-ClientIp", machineID)
	headers.Set("Cosy-ClientType", qwenworkCosyClientType)
	headers.Set("Cosy-Data-Policy", "disagree")
	headers.Set("Cosy-Date", tsStr)
	headers.Set("Cosy-Key", wrappedKey)
	headers.Set("Cosy-MachineId", machineID)
	headers.Set("Cosy-MachineToken", machineID)
	headers.Set("Cosy-MachineType", "5")
	headers.Set("Cosy-MachineOS", cosyMachineOS())
	headers.Set("Cosy-Scene", qwenworkCosyScene)
	headers.Set("Cosy-User", cred.uid)
	headers.Set("Cosy-Version", qwenworkCosyVersion)
	headers.Set("Login-Version", "v2")
	return headers, nil
}
