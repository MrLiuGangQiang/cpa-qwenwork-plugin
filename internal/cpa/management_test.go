package cpa

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginabi"
	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

func TestManagementRegistrationExposesPanelRoutes(t *testing.T) {
	plugin := NewPlugin(nil)
	result, err := plugin.HandleMethod(pluginabi.MethodManagementRegister, nil)
	if err != nil {
		t.Fatalf("register management routes: %v", err)
	}
	registration, ok := result.(pluginapi.ManagementRegistrationResponse)
	if !ok {
		t.Fatalf("expected ManagementRegistrationResponse, got %T", result)
	}
	want := map[string]string{
		http.MethodGet + " " + managementBasePath + "/usage":             "usage",
		http.MethodGet + " " + managementBasePath + "/audit":             "audit",
		http.MethodGet + " " + managementBasePath + "/updates":           "updates",
		http.MethodPost + " " + managementBasePath + "/diagnostics":      "diagnostics",
		http.MethodPost + " " + managementBasePath + "/account/models":   "account/models",
		http.MethodPost + " " + managementBasePath + "/account/refresh":  "account/refresh",
		http.MethodGet + " " + legacyStatePath:                           "state",
		http.MethodGet + " " + managementBasePath + "/dashboard":         "dashboard",
		http.MethodGet + " " + managementBasePath + "/models":            "models",
		http.MethodPost + " " + managementBasePath + "/account/disabled": "disabled",
		http.MethodPost + " " + managementBasePath + "/login/start":      "login-start",
		http.MethodGet + " " + managementBasePath + "/login/poll":        "login-poll",
		http.MethodPost + " " + managementBasePath + "/transfer/preview": "preview",
		http.MethodPost + " " + managementBasePath + "/transfer/export":  "export",
		http.MethodPost + " " + managementBasePath + "/transfer/import":  "import",
	}
	if len(registration.Routes) != len(want) {
		t.Fatalf("management route count = %d, want %d: %#v", len(registration.Routes), len(want), registration.Routes)
	}
	seen := make(map[string]bool, len(registration.Routes))
	for _, route := range registration.Routes {
		key := route.Method + " " + route.Path
		if _, ok := want[key]; !ok {
			t.Fatalf("unexpected management route %q", key)
		}
		if seen[key] {
			t.Fatalf("duplicate management route %q", key)
		}
		seen[key] = true
		if strings.TrimSpace(route.Description) == "" {
			t.Fatalf("management route %q has empty description", key)
		}
	}

	if len(registration.Resources) != 2 {
		t.Fatalf("resource count = %d, want 2: %#v", len(registration.Resources), registration.Resources)
	}
	resources := make(map[string]pluginapi.ResourceRoute, len(registration.Resources))
	for _, resource := range registration.Resources {
		resources[resource.Path] = resource
	}
	panel, ok := resources["/panel"]
	if !ok || panel.Menu != "QwenWork" || strings.TrimSpace(panel.Description) == "" {
		t.Fatalf("panel resource = %#v, ok=%v", panel, ok)
	}
	icon, ok := resources["/icon.png"]
	if !ok || icon.Menu != "" {
		t.Fatalf("icon resource = %#v, ok=%v", icon, ok)
	}
}

func TestManagementPanelServesStaticHTML(t *testing.T) {
	hostCalls := 0
	plugin := NewPlugin(func(method string, payload []byte) ([]byte, error) {
		hostCalls++
		t.Fatalf("panel resource unexpectedly called host method %s", method)
		return nil, nil
	})
	for _, path := range []string{panelResourcePath, "/panel"} {
		raw, err := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: path})
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
		result, err := plugin.HandleMethod(pluginabi.MethodManagementHandle, raw)
		if err != nil {
			t.Fatalf("handle panel %s: %v", path, err)
		}
		response, ok := result.(pluginapi.ManagementResponse)
		if !ok {
			t.Fatalf("expected ManagementResponse, got %T", result)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d, want %d", path, response.StatusCode, http.StatusOK)
		}
		if got := response.Headers.Get("Content-Type"); got != "text/html; charset=utf-8" {
			t.Fatalf("%s content type = %q", path, got)
		}
		if got := response.Headers.Get("Cache-Control"); got != "no-store" {
			t.Fatalf("%s cache control = %q", path, got)
		}
		if got := response.Headers.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("%s nosniff = %q", path, got)
		}
		if !strings.Contains(response.Headers.Get("Content-Security-Policy"), "frame-ancestors 'self'") {
			t.Fatalf("%s missing CSP frame-ancestors: %q", path, response.Headers.Get("Content-Security-Policy"))
		}
		body := string(response.Body)
		if !strings.Contains(strings.ToLower(body), "<!doctype html>") || !strings.Contains(body, "QwenWork") {
			t.Fatalf("%s did not return the QwenWork panel HTML", path)
		}
		if strings.Contains(body, "CPA QwenWork") || strings.Contains(body, "buildMetaItem(") || strings.Contains(body, `class="meta-grid"`) {
			t.Fatalf("%s still contains removed legacy panel markup", path)
		}
		for _, marker := range []string{"overview-strip", `id="accountsGrid"`, "MGMT_BASE", `id="loginModal"`, `id="modelsModal"`, `id="importModal"`} {
			if !strings.Contains(body, marker) {
				t.Fatalf("%s missing panel marker %q", path, marker)
			}
		}
	}
	if hostCalls != 0 {
		t.Fatalf("panel resource made %d host calls, want 0", hostCalls)
	}
}

func TestManagementUnknownRoutesReturnNotFound(t *testing.T) {
	plugin := NewPlugin(nil)
	for _, req := range []pluginapi.ManagementRequest{
		{Method: http.MethodGet, Path: panelResourcePath + "-missing"},
		{Method: http.MethodPost, Path: managementBasePath + "/missing"},
	} {
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
		result, err := plugin.HandleMethod(pluginabi.MethodManagementHandle, raw)
		if err != nil {
			t.Fatalf("handle %s: %v", req.Path, err)
		}
		response, ok := result.(pluginapi.ManagementResponse)
		if !ok {
			t.Fatalf("expected ManagementResponse, got %T", result)
		}
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("%s status = %d, want %d", req.Path, response.StatusCode, http.StatusNotFound)
		}
		if strings.Contains(strings.ToLower(string(response.Body)), "<!doctype html>") {
			t.Fatalf("%s unexpectedly returned HTML", req.Path)
		}
	}
}

func TestManagementIconRemainsAvailable(t *testing.T) {
	plugin := NewPlugin(nil)
	raw, err := json.Marshal(pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   iconResourcePath,
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	result, err := plugin.HandleMethod(pluginabi.MethodManagementHandle, raw)
	if err != nil {
		t.Fatalf("handle icon: %v", err)
	}
	response, ok := result.(pluginapi.ManagementResponse)
	if !ok {
		t.Fatalf("expected ManagementResponse, got %T", result)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusOK)
	}
	if response.Headers.Get("Content-Type") != "image/png" {
		t.Fatalf("content type = %q, want image/png", response.Headers.Get("Content-Type"))
	}
	if !bytes.HasPrefix(response.Body, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatal("icon response is not a PNG")
	}
}

func TestProviderCapabilitiesRemainRegistered(t *testing.T) {
	plugin := NewPlugin(nil)
	result, err := plugin.HandleMethod(pluginabi.MethodPluginRegister, nil)
	if err != nil {
		t.Fatalf("register plugin: %v", err)
	}
	registration, ok := result.(rpcRegistration)
	if !ok {
		t.Fatalf("expected rpcRegistration, got %T", result)
	}
	capabilities := registration.Capabilities
	if !capabilities.ModelProvider || !capabilities.AuthProvider || !capabilities.Executor || !capabilities.QuotaProvider || !capabilities.ManagementAPI {
		t.Fatalf("capabilities = %#v, want model, auth, executor, quota and management APIs", capabilities)
	}
	if capabilities.ExecutorModelScope != pluginapi.ExecutorModelScopeOAuth {
		t.Fatalf("executor model scope = %q, want %q", capabilities.ExecutorModelScope, pluginapi.ExecutorModelScopeOAuth)
	}
}
