package cpa

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginabi"
	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

func TestDynamicModelsMergeCacheAndExecute(t *testing.T) {
	var modelListCalls atomic.Int32
	var chatModesCalls atomic.Int32
	var upstreamModels = make(chan string, 1)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/algo/api/v2/model/list":
			modelListCalls.Add(1)
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer COSY.") {
				t.Errorf("model list authorization = %q", r.Header.Get("Authorization"))
			}
			if r.Header.Get("Cosy-Scene") != "qwork" || r.Header.Get("Cosy-User") != "uid-dynamic" {
				t.Errorf("model list COSY headers = %#v", r.Header)
			}
			if r.Header.Get("Cosy-Key") == "" || r.Header.Get("Cosy-Clienttype") != "6" {
				t.Errorf("model list missing COSY key/client type: %#v", r.Header)
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"qwork":[
				{"key":"flash","display_name":"旧标准","is_vl":true,"is_reasoning":true,"max_input_tokens":200000,"enable":true},
				{"key":"dynamic-model","display_name":"旧名称","description":"旧描述","is_vl":false,"is_reasoning":true,"max_input_tokens":128000,"max_output_tokens":8192,"enable":true},
				{"key":"disabled-model","display_name":"隐藏模型","enable":false}
			]}`)
		case "/api/desktop/chat-modes":
			chatModesCalls.Add(1)
			if r.Header.Get("Authorization") != "Bearer dynamic-token" {
				t.Errorf("chat modes authorization = %q", r.Header.Get("Authorization"))
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"schema_version":2,"catalog":[
				{"key":"flash","frontier":false,"i18n":{"display_name":{"zh":"档位"}},"max_input_tokens":999},
				{"key":"dynamic-model","frontier":true,"i18n":{"display_name":{"zh":"动态模型","en":"Dynamic Model"},"description":{"zh":"动态描述","en":"Dynamic description"}},"is_vl":true,"is_reasoning":false,"max_input_tokens":256000,"max_output_tokens":16384,"enable":true},
				{"key":"chat-only","frontier":true,"i18n":{"display_name":{"zh":"直连模型","en":"Chat Only"}},"is_vl":true,"is_reasoning":true,"max_input_tokens":64000,"enable":true}
			]}`)
		case "/api/desktop-sessions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "session-token",
				"base_url":      server.URL,
				"expires_at_ms": time.Now().Add(time.Hour).UnixMilli(),
			})
		case "/v1/chat/completions":
			var body struct {
				Model string `json:"model"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode upstream request: %v", err)
			}
			upstreamModels <- body.Model
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"chatcmpl-dynamic","model":"qwenwork/dynamic-model","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	plugin := NewPlugin(nil)
	defer plugin.cancel()
	storage := marshalQwenWorkTest(t, credentialFile{
		AuthKind:  "oauth",
		Token:     "dynamic-token",
		UID:       "uid-dynamic",
		MachineID: "machine-dynamic",
		Label:     "Dynamic Account",
		Origin:    server.URL,
	})

	callModels := func(rules []string) pluginapi.ModelResponse {
		t.Helper()
		raw := marshalQwenWorkTest(t, pluginapi.AuthModelRequest{
			AuthID:      "dynamic-account",
			StorageJSON: storage,
			Host: pluginapi.HostConfigSummary{ExcludedModels: map[string][]string{
				ProviderID: rules,
			}},
		})
		result, err := plugin.HandleMethod(pluginabi.MethodModelForAuth, raw)
		if err != nil {
			t.Fatalf("model.for_auth: %v", err)
		}
		return result.(pluginapi.ModelResponse)
	}

	response := callModels(nil)

	if len(response.Models) != 3 {
		t.Fatalf("dynamic model count = %d, want 3: %+v", len(response.Models), response.Models)
	}
	byID := make(map[string]pluginapi.ModelInfo, len(response.Models))
	for _, model := range response.Models {
		byID[model.ID] = model
	}
	if _, exists := byID["qwenwork/disabled-model"]; exists {
		t.Fatal("disabled dynamic model was exposed")
	}
	flash, ok := byID["qwenwork/flash"]
	if !ok || flash.DisplayName != "旧标准" || flash.ContextLength != 200000 {
		t.Fatalf("flash model = %+v, ok=%v", flash, ok)
	}
	dynamic, ok := byID["qwenwork/dynamic-model"]
	if !ok {
		t.Fatalf("dynamic model missing: %+v", response.Models)
	}
	if dynamic.DisplayName != "动态模型" || dynamic.Description != "动态描述" || dynamic.ContextLength != 256000 || dynamic.OutputTokenLimit != 16384 || dynamic.MaxCompletionTokens != 16384 {
		t.Fatalf("dynamic model metadata = %+v", dynamic)
	}
	if !dynamicVision(dynamic) {
		t.Fatalf("dynamic model lost vision modality: %+v", dynamic)
	}
	chatOnly, ok := byID["qwenwork/chat-only"]
	if !ok || chatOnly.DisplayName != "直连模型" || chatOnly.ContextLength != 64000 || chatOnly.OutputTokenLimit != dynamicModelDefaultOutput {
		t.Fatalf("chat-only model = %+v, ok=%v", chatOnly, ok)
	}

	filtered := callModels([]string{"dynamic-*"})
	if len(filtered.Models) != 2 {
		t.Fatalf("filtered dynamic model count = %d, want 2: %+v", len(filtered.Models), filtered.Models)
	}
	for _, model := range filtered.Models {
		if model.Name == "dynamic-model" {
			t.Fatal("excluded dynamic model was still exposed")
		}
	}
	if modelListCalls.Load() != 1 || chatModesCalls.Load() != 1 {
		t.Fatalf("expected cached catalog calls (model/list=%d chat-modes=%d)", modelListCalls.Load(), chatModesCalls.Load())
	}

	execRaw := marshalQwenWorkTest(t, pluginapi.ExecutorRequest{
		Model:        "qwenwork/dynamic-model",
		AuthProvider: ProviderID,
		Payload:      []byte(`{"model":"qwenwork/dynamic-model","messages":[{"role":"user","content":"test"}]}`),
		StorageJSON:  storage,
	})
	execResult, err := plugin.handleExecute(execRaw)
	if err != nil {
		t.Fatalf("execute dynamic model: %v", err)
	}
	if got := <-upstreamModels; got != "dynamic-model" {
		t.Fatalf("upstream model = %q, want dynamic-model", got)
	}
	var payload struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(execResult.(pluginapi.ExecutorResponse).Payload, &payload); err != nil {
		t.Fatalf("decode execution response: %v", err)
	}
	if payload.Model != "dynamic-model" {
		t.Fatalf("normalized response model = %q, want dynamic-model", payload.Model)
	}
	if modelListCalls.Load() != 1 || chatModesCalls.Load() != 1 {
		t.Fatalf("execution unexpectedly refreshed catalog (model/list=%d chat-modes=%d)", modelListCalls.Load(), chatModesCalls.Load())
	}
}

func dynamicVision(model pluginapi.ModelInfo) bool {
	for _, modality := range model.SupportedInputModalities {
		if modality == "image" {
			return true
		}
	}
	return false
}

func TestDynamicModelsFallbackToStaticCatalog(t *testing.T) {
	var modelListCalls atomic.Int32
	var chatModesCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/algo/api/v2/model/list":
			modelListCalls.Add(1)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		case "/api/desktop/chat-modes":
			chatModesCalls.Add(1)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	plugin := NewPlugin(nil)
	defer plugin.cancel()
	storage := marshalQwenWorkTest(t, credentialFile{
		AuthKind:  "oauth",
		Token:     "fallback-token",
		UID:       "uid-fallback",
		MachineID: "machine-fallback",
		Origin:    server.URL,
	})
	raw := marshalQwenWorkTest(t, pluginapi.AuthModelRequest{AuthID: "fallback-account", StorageJSON: storage})
	result, err := plugin.HandleMethod(pluginabi.MethodModelForAuth, raw)
	if err != nil {
		t.Fatalf("model.for_auth: %v", err)
	}
	response := result.(pluginapi.ModelResponse)
	if len(response.Models) != len(modelDefs) {
		t.Fatalf("fallback model count = %d, want %d", len(response.Models), len(modelDefs))
	}
	if response.Models[0].ID != "qwenwork/flash" {
		t.Fatalf("fallback first model = %q, want qwenwork/flash", response.Models[0].ID)
	}
	if modelListCalls.Load() != 1 || chatModesCalls.Load() != 1 {
		t.Fatalf("expected both discovery endpoints to be tried once (model/list=%d chat-modes=%d)", modelListCalls.Load(), chatModesCalls.Load())
	}
}

func TestDynamicModelsUseModelListWhenChatModesFails(t *testing.T) {
	var modelListCalls atomic.Int32
	var chatModesCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/algo/api/v2/model/list":
			modelListCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":{"qwork":[{"key":"list-only","display_name":"List Only","max_input_tokens":50000}]}}`)
		case "/api/desktop/chat-modes":
			chatModesCalls.Add(1)
			http.Error(w, "unavailable", http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	plugin := NewPlugin(nil)
	defer plugin.cancel()
	storage := marshalQwenWorkTest(t, credentialFile{
		AuthKind:  "oauth",
		Token:     "degraded-token",
		UID:       "uid-degraded",
		MachineID: "machine-degraded",
		Origin:    server.URL,
	})
	callModels := func() pluginapi.ModelResponse {
		t.Helper()
		raw := marshalQwenWorkTest(t, pluginapi.AuthModelRequest{AuthID: "degraded-account", StorageJSON: storage})
		result, err := plugin.HandleMethod(pluginabi.MethodModelForAuth, raw)
		if err != nil {
			t.Fatalf("model.for_auth: %v", err)
		}
		return result.(pluginapi.ModelResponse)
	}

	response := callModels()
	if len(response.Models) != 1 || response.Models[0].ID != "qwenwork/list-only" || response.Models[0].ContextLength != 50000 {
		t.Fatalf("degraded catalog = %+v", response.Models)
	}
	_ = callModels()
	if modelListCalls.Load() != 1 || chatModesCalls.Load() != 1 {
		t.Fatalf("degraded catalog was not cached (model/list=%d chat-modes=%d)", modelListCalls.Load(), chatModesCalls.Load())
	}
}

func TestDynamicModelsFromChatModesWithoutUID(t *testing.T) {
	var modelListCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/algo/api/v2/model/list":
			modelListCalls.Add(1)
			http.Error(w, "COSY should not be requested without uid", http.StatusInternalServerError)
		case "/api/desktop/chat-modes":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"catalog":[{"key":"local-dynamic","i18n":{"display_name":{"zh":"本机动态模型"}},"is_vl":true,"max_input_tokens":96000}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	plugin := NewPlugin(nil)
	defer plugin.cancel()
	storage := marshalQwenWorkTest(t, credentialFile{
		AuthKind: "local",
		Token:    "local-token",
		Origin:   server.URL,
	})
	raw := marshalQwenWorkTest(t, pluginapi.AuthModelRequest{AuthID: "local-account", StorageJSON: storage})
	result, err := plugin.HandleMethod(pluginabi.MethodModelForAuth, raw)
	if err != nil {
		t.Fatalf("model.for_auth: %v", err)
	}
	response := result.(pluginapi.ModelResponse)
	if len(response.Models) != 1 || response.Models[0].ID != "qwenwork/local-dynamic" || response.Models[0].DisplayName != "本机动态模型" {
		t.Fatalf("local dynamic catalog = %+v", response.Models)
	}
	if modelListCalls.Load() != 0 {
		t.Fatalf("model/list should be skipped without uid, got %d calls", modelListCalls.Load())
	}
}

func TestBuildCosyHeaders(t *testing.T) {
	cred := &credential{
		uid:       "cosy-uid",
		label:     "COSY User",
		email:     "cosy@example.com",
		token:     "cosy-token",
		machineID: "cosy-machine",
		origin:    defaultOrigin,
	}
	headers, err := buildCosyHeaders(defaultOrigin+qwenworkModelListPath, cred, "", 1700000000)
	if err != nil {
		t.Fatalf("buildCosyHeaders: %v", err)
	}
	auth := headers.Get("Authorization")
	parts := strings.Split(auth, ".")
	if len(parts) != 3 || parts[0] != "Bearer COSY" || parts[1] == "" || len(parts[2]) != 32 {
		t.Fatalf("unexpected COSY authorization: %q", auth)
	}
	if headers.Get("Cosy-Key") == "" || headers.Get("Cosy-Date") != "1700000000" || headers.Get("Cosy-Scene") != "qwork" || headers.Get("Cosy-User") != "cosy-uid" || headers.Get("Cosy-MachineId") != "cosy-machine" || headers.Get("Cosy-Version") != qwenworkCosyVersion || headers.Get("Cosy-Business-Product") != qwenworkCosyProduct {
		t.Fatalf("unexpected COSY headers: %#v", headers)
	}
}

func TestDynamicModelsResolveMissingLocalUID(t *testing.T) {
	var accountContextCalls atomic.Int32
	var modelListCalls atomic.Int32
	var chatModesCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/adapter/user/account-context":
			accountContextCalls.Add(1)
			if r.Header.Get("Authorization") != "Bearer uidless-token" {
				t.Errorf("account-context authorization = %q", r.Header.Get("Authorization"))
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":{"user":{"id":"uid-from-context","name":"Local User","email":"local@example.com"}}}`)
		case "/algo/api/v2/model/list":
			modelListCalls.Add(1)
			if r.Header.Get("Cosy-User") != "uid-from-context" {
				t.Errorf("Cosy-User = %q, want uid-from-context", r.Header.Get("Cosy-User"))
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"qwork":[{"key":"resolved-dynamic","display_name":"Resolved Dynamic","max_input_tokens":48000}]}`)
		case "/api/desktop/chat-modes":
			chatModesCalls.Add(1)
			http.Error(w, "unavailable", http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	plugin := NewPlugin(nil)
	defer plugin.cancel()
	storage := marshalQwenWorkTest(t, credentialFile{
		AuthKind: "local",
		Token:    "uidless-token",
		Origin:   server.URL,
	})
	callModels := func() pluginapi.ModelResponse {
		t.Helper()
		raw := marshalQwenWorkTest(t, pluginapi.AuthModelRequest{AuthID: "local-account", StorageJSON: storage})
		result, err := plugin.HandleMethod(pluginabi.MethodModelForAuth, raw)
		if err != nil {
			t.Fatalf("model.for_auth: %v", err)
		}
		return result.(pluginapi.ModelResponse)
	}

	first := callModels()
	if len(first.Models) != 1 || first.Models[0].ID != "qwenwork/resolved-dynamic" {
		t.Fatalf("resolved local catalog = %+v", first.Models)
	}
	_ = callModels()
	if accountContextCalls.Load() != 1 || modelListCalls.Load() != 1 || chatModesCalls.Load() != 1 {
		t.Fatalf("catalog cache missed after identity resolution (account=%d model/list=%d chat-modes=%d)", accountContextCalls.Load(), modelListCalls.Load(), chatModesCalls.Load())
	}
}
