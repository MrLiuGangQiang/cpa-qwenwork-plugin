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

func TestManagementRegistrationKeepsFeaturesWithoutFrontendPage(t *testing.T) {
	plugin := NewPlugin(nil)
	result, err := plugin.HandleMethod(pluginabi.MethodManagementRegister, nil)
	if err != nil {
		t.Fatalf("register management routes: %v", err)
	}
	registration, ok := result.(pluginapi.ManagementRegistrationResponse)
	if !ok {
		t.Fatalf("expected ManagementRegistrationResponse, got %T", result)
	}
	if len(registration.Routes) != 1 || registration.Routes[0].Method != http.MethodGet || registration.Routes[0].Path != "/v0/management/cpa-qwenwork/api/state" {
		t.Fatalf("management routes = %#v, want only state API", registration.Routes)
	}
	if len(registration.Resources) != 1 || registration.Resources[0].Path != "/icon.png" {
		t.Fatalf("resources = %#v, want only icon resource", registration.Resources)
	}
	if registration.Resources[0].Menu != "" {
		t.Fatalf("icon menu = %q, want empty", registration.Resources[0].Menu)
	}
}

func TestRemovedManagementPanelReturnsNotFound(t *testing.T) {
	plugin := NewPlugin(nil)
	raw, err := json.Marshal(pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/resource/plugins/cpa-qwenwork/panel",
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	result, err := plugin.HandleMethod(pluginabi.MethodManagementHandle, raw)
	if err != nil {
		t.Fatalf("handle removed panel: %v", err)
	}
	response, ok := result.(pluginapi.ManagementResponse)
	if !ok {
		t.Fatalf("expected ManagementResponse, got %T", result)
	}
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusNotFound)
	}
	if strings.Contains(strings.ToLower(string(response.Body)), "<!doctype html>") {
		t.Fatal("removed panel endpoint still returns HTML")
	}
}

func TestManagementIconRemainsAvailable(t *testing.T) {
	plugin := NewPlugin(nil)
	raw, err := json.Marshal(pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/resource/plugins/cpa-qwenwork/icon.png",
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
