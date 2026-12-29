package cpa

import (
	"encoding/json"
	"strings"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

type modelDef struct {
	ID            string
	Name          string
	Desc          string
	Vision        bool
	Reasoning     bool
	ContextLength int64
	MaxOutput     int64
}

var modelDefs = []modelDef{
	{ID: "flash", Name: "标准", Desc: "极速全能，秒杀日常任务", Vision: true, Reasoning: true},
	{ID: "pro", Name: "高级", Desc: "性能均衡，擅长复杂任务", Reasoning: true},
	{ID: "qwen4-max", Name: "Qwen4-Max", Desc: "强大出众，适合大型任务", Vision: true, Reasoning: true},
	{ID: "qwen3.8-max-preview", Name: "Qwen3.8-Max", Desc: "全维旗舰，驾驭高难任务", Vision: true, Reasoning: true},
	{ID: "qwen3.8-flash", Name: "Qwen3.8-Flash", Desc: "轻量高效，适合高频任务", Vision: true, Reasoning: true},
	{ID: "minimax-m3.1-flash", Name: "MiniMax-M3.1-Flash", Desc: "多模态，擅长办公、Agent 与编程", Vision: true, Reasoning: true},
	{ID: "glm-5.4", Name: "GLM-5.4", Desc: "擅长编程，适合多步骤和视觉任务", Reasoning: true},
	{ID: "ling-3.1-flash", Name: "Ling-3.1-Flash", Desc: "长程推理，擅长办公与编程", Reasoning: true},
	{ID: "deepseek-flash", Name: "DeepSeek-V4.1-Flash", Desc: "视觉推理，擅长编程与智能体任务", Vision: true, Reasoning: true},
	{ID: "deepseek-v4-pro", Name: "Deepseek-V4-Pro", Desc: "深度推理，擅长数理与编程", Reasoning: true},
	{ID: "glm-5.3", Name: "GLM-5.3", Desc: "百万上下文，擅长工程与 Agent", Reasoning: true},
	{ID: "glm-5.3-flash", Name: "GLM-5.3-Flash", Desc: "轻量多模态，擅长视觉编程", Vision: true, Reasoning: true},
	{ID: "kimi-k3.1-pro", Name: "Kimi-K3.1-Pro", Desc: "长上下文，擅长前端与深研", Vision: true, Reasoning: true},
	{ID: "step-5-preview", Name: "Step-5-Preview", Desc: "多模态，擅长 CLI、深研与编程", Vision: true, Reasoning: true},
}

const (
	defaultModelContextLimit = 1000000
	defaultModelOutputLimit  = 32768
)

func buildModelInfos(defs []modelDef, prefix string) []pluginapi.ModelInfo {
	out := make([]pluginapi.ModelInfo, 0, len(defs))
	for _, m := range defs {
		if strings.TrimSpace(m.ID) == "" {
			continue
		}
		id := m.ID
		if prefix != "" {
			id = prefix + "/" + m.ID
		}
		mods := []string{"text"}
		if m.Vision {
			mods = append(mods, "image")
		}
		ctxLen := m.ContextLength
		if ctxLen <= 0 {
			ctxLen = defaultModelContextLimit
		}
		outputLen := m.MaxOutput
		if outputLen <= 0 {
			outputLen = defaultModelOutputLimit
		}
		out = append(out, pluginapi.ModelInfo{
			ID:                         id,
			Object:                     "model",
			OwnedBy:                    ProviderID,
			Type:                       "chat",
			DisplayName:                firstNonEmpty(m.Name, m.ID),
			Name:                       m.ID,
			Description:                m.Desc,
			InputTokenLimit:            ctxLen,
			OutputTokenLimit:           outputLen,
			ContextLength:              ctxLen,
			MaxCompletionTokens:        outputLen,
			SupportedGenerationMethods: []string{"chat"},
			SupportedParameters:        []string{"temperature", "top_p", "max_tokens", "stream", "tools", "tool_choice"},
			SupportedInputModalities:   mods,
			SupportedOutputModalities:  []string{"text"},
		})
	}
	return out
}

func StaticModels(prefix string) []pluginapi.ModelInfo {
	return buildModelInfos(modelDefs, prefix)
}

func credentialDiscoveryAvailable(doc credentialFile) bool {
	return strings.TrimSpace(doc.Token) != "" ||
		strings.EqualFold(strings.TrimSpace(doc.AuthKind), "local") ||
		strings.TrimSpace(doc.AuthDir) != ""
}

func (p *Plugin) handleModelForAuth(raw []byte) (any, error) {
	var req pluginapi.AuthModelRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
	}

	var doc credentialFile
	if len(req.StorageJSON) > 0 {
		_ = json.Unmarshal(req.StorageJSON, &doc)
	}
	metadataDisabled, _ := req.Metadata["disabled"].(bool)
	if doc.Disabled || metadataDisabled {
		return pluginapi.ModelResponse{Provider: ProviderID, Models: []pluginapi.ModelInfo{}}, nil
	}

	defs := modelDefs
	if credentialDiscoveryAvailable(doc) {
		if cred, err := credentialFromStorage(req.StorageJSON, p.Config()); err == nil {
			if cred.uid == "" {
				if uid, ok := req.Metadata["uid"].(string); ok {
					cred.uid = strings.TrimSpace(uid)
				}
			}
			defs = p.discoverModelDefs(cred)
		}
	}

	rules := append([]string{}, req.Host.ExcludedModels[ProviderID]...)
	cfg := p.Config()
	rules = append(rules, doc.ExcludedModels...)
	rules = append(rules, cfg.modelRules()...)
	prefix := cfg.ModelPrefix
	allModels := buildModelInfos(defs, prefix)
	models := make([]pluginapi.ModelInfo, 0, len(allModels))
	for _, model := range allModels {
		if !modelMatchesAnyRule(model, rules) {
			models = append(models, model)
		}
	}
	// Advertise an alias only for a model available to this specific account.
	if cfg.DefaultModel != "" && !excludedID("default", prefix, rules) {
		for _, m := range models {
			if m.Name == cfg.DefaultModel {
				m.ID = strings.TrimPrefix(prefix+"/default", "/")
				m.Name = "default"
				m.DisplayName = "默认 · " + m.DisplayName
				models = append(models, m)
				break
			}
		}
	}
	return pluginapi.ModelResponse{Provider: ProviderID, Models: models}, nil
}

func excludedID(id, prefix string, rules []string) bool {
	return modelMatchesAnyRule(pluginapi.ModelInfo{ID: strings.TrimPrefix(prefix+"/"+id, "/"), Name: id}, rules)
}

func modelMatchesAnyRule(model pluginapi.ModelInfo, rules []string) bool {
	for _, rule := range rules {
		if matchesModelPattern(model.ID, rule) || matchesModelPattern(model.Name, rule) {
			return true
		}
	}
	return false
}

func matchesModelPattern(value, pattern string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	pattern = strings.ToLower(strings.TrimSpace(pattern))
	if pattern == "" || pattern == "null" {
		return false
	}
	if !strings.Contains(pattern, "*") {
		return value == pattern
	}
	parts := strings.Split(pattern, "*")
	if prefix := parts[0]; prefix != "" {
		if !strings.HasPrefix(value, prefix) {
			return false
		}
		value = value[len(prefix):]
	}
	if suffix := parts[len(parts)-1]; suffix != "" {
		if !strings.HasSuffix(value, suffix) {
			return false
		}
		value = value[:len(value)-len(suffix)]
	}
	for _, part := range parts[1 : len(parts)-1] {
		if part == "" {
			continue
		}
		index := strings.Index(value, part)
		if index < 0 {
			return false
		}
		value = value[index+len(part):]
	}
	return true
}

func IsKnownModel(id string, prefix string) bool {
	clean := id
	if prefix != "" && len(id) > len(prefix)+1 && id[:len(prefix)+1] == prefix+"/" {
		clean = id[len(prefix)+1:]
	}
	for _, m := range modelDefs {
		if m.ID == clean {
			return true
		}
	}
	return false
}

func CleanModelName(id string, prefix string) string {
	if prefix != "" && len(id) > len(prefix)+1 && id[:len(prefix)+1] == prefix+"/" {
		return id[len(prefix)+1:]
	}
	return id
}
