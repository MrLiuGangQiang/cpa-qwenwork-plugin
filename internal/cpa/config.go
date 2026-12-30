package cpa

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type PluginConfig struct {
	AuthDir             string
	ModelPrefix         string
	BaseURL             string
	PublicBaseURL       string
	DefaultModel        string
	ModelExclusions     string
	Scheduler           string
	CooldownSeconds     int
	AutoRenew           bool
	QuotaRefreshMinutes int
	LowCreditPercent    int
	ExpiryDays          int
}

func DefaultAuthDir() string {
	return filepath.Join(os.Getenv("APPDATA"), "QwenWorkCN")
}

func DefaultPluginConfig() PluginConfig {
	return PluginConfig{
		AuthDir: DefaultAuthDir(), ModelPrefix: "qwenwork", PublicBaseURL: "http://127.0.0.1:8317",
		Scheduler: "builtin", CooldownSeconds: 60, AutoRenew: true, LowCreditPercent: 20, ExpiryDays: 7,
	}
}

func ParsePluginConfig(raw []byte) PluginConfig {
	cfg := DefaultPluginConfig()
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "auth_dir":
			if v != "" {
				cfg.AuthDir = v
			}
		case "model_prefix":
			cfg.ModelPrefix = v
		case "default_model":
			cfg.DefaultModel = v
		case "model_exclusions":
			cfg.ModelExclusions = v
		case "account_scheduler":
			if v == "round_robin" || v == "credits" {
				cfg.Scheduler = v
			}
		case "cooldown_seconds":
			cfg.CooldownSeconds = boundedNumber(v, 10, 3600, cfg.CooldownSeconds)
		case "auto_renew":
			value, _, _ := strings.Cut(v, "#")
			if enabled, err := strconv.ParseBool(strings.Trim(strings.TrimSpace(value), "\"'")); err == nil {
				cfg.AutoRenew = enabled
			}
		case "quota_refresh_minutes":
			if v == "15" || v == "30" || v == "60" {
				cfg.QuotaRefreshMinutes, _ = strconv.Atoi(v)
			}
		case "low_credit_percent":
			cfg.LowCreditPercent = boundedNumber(v, 1, 100, cfg.LowCreditPercent)
		case "expiry_days":
			cfg.ExpiryDays = boundedNumber(v, 1, 90, cfg.ExpiryDays)
		case "base_url":
			cfg.BaseURL = v
		case "public_base_url":
			if v != "" {
				cfg.PublicBaseURL = v
			}
		}
	}
	cfg.ModelPrefix = strings.Trim(cfg.ModelPrefix, "/")
	cfg.DefaultModel = CleanModelName(cfg.DefaultModel, cfg.ModelPrefix)
	if cfg.DefaultModel == "default" {
		cfg.DefaultModel = ""
	}
	return cfg
}

func boundedNumber(v string, minValue, maxValue, fallback int) int {
	n, err := strconv.Atoi(v)
	if err != nil || n < minValue || n > maxValue {
		return fallback
	}
	return n
}

func (cfg PluginConfig) useScheduler() bool {
	return cfg.Scheduler == "credits" || cfg.Scheduler == "round_robin"
}

func (cfg PluginConfig) modelRules() []string {
	return strings.FieldsFunc(cfg.ModelExclusions, func(r rune) bool { return r == ',' || r == '，' || r == ' ' })
}

func (cfg PluginConfig) resolveModel(model string) string {
	clean := CleanModelName(model, cfg.ModelPrefix)
	if clean == "default" && cfg.DefaultModel != "" {
		return cfg.DefaultModel
	}
	return clean
}

// Only expose settings that can be edited on the panel, not host paths or upstream URLs.
func (cfg PluginConfig) panelSettings() map[string]any {
	return map[string]any{
		"model_prefix": cfg.ModelPrefix, "model_exclusions": cfg.ModelExclusions, "default_model": cfg.DefaultModel,
		"account_scheduler": cfg.Scheduler, "cooldown_seconds": cfg.CooldownSeconds, "auto_renew": cfg.AutoRenew,
		"quota_refresh_minutes": cfg.QuotaRefreshMinutes, "low_credit_percent": cfg.LowCreditPercent, "expiry_days": cfg.ExpiryDays,
	}
}
