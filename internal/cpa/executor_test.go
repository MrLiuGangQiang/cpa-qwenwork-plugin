package cpa

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginabi"
	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

func TestExecuteNormalizesResponseModel(t *testing.T) {
	requestModels := make(chan string, 1)
	server := newQwenWorkExecutorTestServer(t, false, requestModels)
	defer server.Close()

	plugin := NewPlugin(nil)
	defer plugin.cancel()
	storage := []byte(fmt.Sprintf(`{"token":%q,"origin":%q}`, "execute-"+t.Name(), server.URL))
	raw := marshalQwenWorkTest(t, pluginapi.ExecutorRequest{
		Model:        "qwenwork/flash",
		AuthProvider: ProviderID,
		Payload:      []byte(`{"model":"qwenwork/flash","messages":[{"role":"user","content":"test"}]}`),
		StorageJSON:  storage,
	})
	result, err := plugin.handleExecute(raw)
	if err != nil {
		t.Fatalf("handleExecute: %v", err)
	}
	response, ok := result.(pluginapi.ExecutorResponse)
	if !ok {
		t.Fatalf("expected ExecutorResponse, got %T", result)
	}
	var payload struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(response.Payload, &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload.Model != "flash" {
		t.Fatalf("response model = %q, want flash", payload.Model)
	}
	if len(payload.Choices) != 1 || payload.Choices[0].Message.Content != "OK" {
		t.Fatalf("response content changed: %s", response.Payload)
	}
	if got := <-requestModels; got != "flash" {
		t.Fatalf("upstream request model = %q, want flash", got)
	}
}

func TestExecuteStreamNormalizesResponseModel(t *testing.T) {
	requestModels := make(chan string, 1)
	server := newQwenWorkExecutorTestServer(t, true, requestModels)
	defer server.Close()

	type callback struct {
		method  string
		payload []byte
		err     string
	}
	callbacks := make(chan callback, 16)
	plugin := NewPlugin(func(method string, data []byte) ([]byte, error) {
		var value struct {
			Payload []byte `json:"payload"`
			Error   string `json:"error"`
		}
		if err := json.Unmarshal(data, &value); err != nil {
			return nil, err
		}
		callbacks <- callback{method: method, payload: value.Payload, err: value.Error}
		return []byte(`{"ok":true}`), nil
	})
	defer plugin.cancel()
	storage := []byte(fmt.Sprintf(`{"token":%q,"origin":%q}`, "stream-"+t.Name(), server.URL))
	raw := marshalQwenWorkTest(t, rpcExecutorRequest{
		ExecutorRequest: pluginapi.ExecutorRequest{
			Model:        "qwenwork/flash",
			AuthProvider: ProviderID,
			Payload:      []byte(`{"model":"qwenwork/flash","messages":[{"role":"user","content":"test"}]}`),
			StorageJSON:  storage,
		},
		StreamID: "stream-1",
	})
	if _, err := plugin.handleExecuteStream(raw); err != nil {
		t.Fatalf("handleExecuteStream: %v", err)
	}

	var stream bytes.Buffer
	closed := false
	timeout := time.After(3 * time.Second)
	for !closed {
		select {
		case item := <-callbacks:
			switch item.method {
			case pluginabi.MethodHostStreamEmit:
				stream.Write(item.payload)
			case pluginabi.MethodHostStreamClose:
				if item.err != "" {
					t.Fatalf("stream closed with error: %s", item.err)
				}
				closed = true
			}
		case <-timeout:
			t.Fatal("timed out waiting for stream close")
		}
	}
	got := stream.String()
	if strings.Contains(got, `"model":"qwenwork/`) || !strings.Contains(got, `"model":"flash"`) {
		t.Fatalf("stream response model was not normalized: %q", got)
	}
	if !strings.Contains(got, "data: [DONE]") {
		t.Fatalf("stream terminal event was not preserved: %q", got)
	}
	if gotModel := <-requestModels; gotModel != "flash" {
		t.Fatalf("upstream request model = %q, want flash", gotModel)
	}
}

type qwenWorkStreamCallback struct {
	method  string
	payload []byte
	err     string
}

func TestExecuteFiltersThinkingTags(t *testing.T) {
	server := newQwenWorkThoughtTestServer(t, false, `{"id":"chatcmpl-test","object":"chat.completion","model":"qwenwork/glm-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"<think>hidden</think>before after"},"finish_reason":"stop"}]}`)
	defer server.Close()
	plugin := NewPlugin(nil)
	defer plugin.cancel()
	storage := []byte(fmt.Sprintf(`{"token":%q,"origin":%q}`, "think-"+t.Name(), server.URL))
	raw := marshalQwenWorkTest(t, pluginapi.ExecutorRequest{
		Model:        "qwenwork/glm-5.4",
		AuthProvider: ProviderID,
		Payload:      []byte(`{"model":"qwenwork/glm-5.4","messages":[{"role":"user","content":"test"}]}`),
		StorageJSON:  storage,
	})
	result, err := plugin.handleExecute(raw)
	if err != nil {
		t.Fatalf("handleExecute: %v", err)
	}
	response := result.(pluginapi.ExecutorResponse)
	var payload struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(response.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Choices) != 1 || payload.Choices[0].Message.Content != "before after" || payload.Choices[0].Message.ReasoningContent != "hidden" {
		t.Fatalf("filtered response: %s", response.Payload)
	}
}

func TestExecuteRejectsUnmatchedThinkClose(t *testing.T) {
	server := newQwenWorkThoughtTestServer(t, false, `{"id":"chatcmpl-test","object":"chat.completion","model":"qwenwork/glm-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"line</think>garbage"},"finish_reason":"stop"}]}`)
	defer server.Close()
	plugin := NewPlugin(nil)
	defer plugin.cancel()
	storage := []byte(fmt.Sprintf(`{"token":%q,"origin":%q}`, "think-error-"+t.Name(), server.URL))
	raw := marshalQwenWorkTest(t, pluginapi.ExecutorRequest{
		Model:        "qwenwork/glm-5.4",
		AuthProvider: ProviderID,
		Payload:      []byte(`{"model":"qwenwork/glm-5.4","messages":[{"role":"user","content":"test"}]}`),
		StorageJSON:  storage,
	})
	_, err := plugin.handleExecute(raw)
	detail, ok := err.(*pluginabi.Error)
	if !ok || detail.HTTPStatus != 502 || !detail.Retryable {
		t.Fatalf("error=%#v", err)
	}
}

func TestExecuteStreamFiltersThinkingTags(t *testing.T) {
	server := newQwenWorkThoughtTestServer(t, true, "data: {\"model\":\"qwenwork/glm-5.4\",\"choices\":[{\"delta\":{\"content\":\"<think>hidden</think>before after\"}}]}\n\ndata: [DONE]\n\n")
	defer server.Close()
	plugin := NewPlugin(nil)
	defer plugin.cancel()
	storage := []byte(fmt.Sprintf(`{"token":%q,"origin":%q}`, "think-stream-"+t.Name(), server.URL))
	raw := marshalQwenWorkTest(t, rpcExecutorRequest{
		ExecutorRequest: pluginapi.ExecutorRequest{
			Model:        "qwenwork/glm-5.4",
			AuthProvider: ProviderID,
			Payload:      []byte(`{"model":"qwenwork/glm-5.4","messages":[{"role":"user","content":"test"}]}`),
			StorageJSON:  storage,
		},
		StreamID: "think-stream",
	})
	callbacks := make(chan qwenWorkStreamCallback, 16)
	plugin.SetHostCall(func(method string, data []byte) ([]byte, error) {
		var value struct {
			Payload []byte `json:"payload"`
			Error   string `json:"error"`
		}
		if err := json.Unmarshal(data, &value); err != nil {
			return nil, err
		}
		callbacks <- qwenWorkStreamCallback{method: method, payload: value.Payload, err: value.Error}
		return []byte(`{"ok":true}`), nil
	})
	if _, err := plugin.handleExecuteStream(raw); err != nil {
		t.Fatalf("handleExecuteStream: %v", err)
	}
	var stream bytes.Buffer
	timeout := time.After(3 * time.Second)
	for {
		select {
		case item := <-callbacks:
			if item.method == pluginabi.MethodHostStreamEmit {
				stream.Write(item.payload)
			}
			if item.method == pluginabi.MethodHostStreamClose {
				if item.err != "" {
					t.Fatalf("stream closed with error: %s", item.err)
				}
				got := stream.String()
				if strings.Contains(got, "<think>") || strings.Contains(got, "</think>") || !strings.Contains(got, `"content":"before after"`) || !strings.Contains(got, `"reasoning_content":"hidden"`) {
					t.Fatalf("stream was not filtered: %s", got)
				}
				return
			}
		case <-timeout:
			t.Fatal("timed out waiting for stream close")
		}
	}
}

func TestExecuteStreamRejectsUnmatchedThinkClose(t *testing.T) {
	server := newQwenWorkThoughtTestServer(t, true, "data: {\"model\":\"qwenwork/glm-5.4\",\"choices\":[{\"delta\":{\"content\":\"line</think>garbage\"}}]}\n\n")
	defer server.Close()
	plugin := NewPlugin(nil)
	defer plugin.cancel()
	storage := []byte(fmt.Sprintf(`{"token":%q,"origin":%q}`, "think-error-"+t.Name(), server.URL))
	raw := marshalQwenWorkTest(t, rpcExecutorRequest{
		ExecutorRequest: pluginapi.ExecutorRequest{
			Model:        "qwenwork/glm-5.4",
			AuthProvider: ProviderID,
			Payload:      []byte(`{"model":"qwenwork/glm-5.4","messages":[{"role":"user","content":"test"}]}`),
			StorageJSON:  storage,
		},
		StreamID: "think-error",
	})
	callbacks := make(chan qwenWorkStreamCallback, 16)
	sawDetail := false
	plugin.SetHostCall(func(method string, data []byte) ([]byte, error) {
		var value struct {
			Payload     []byte          `json:"payload"`
			Error       string          `json:"error"`
			ErrorDetail json.RawMessage `json:"error_detail"`
		}
		if err := json.Unmarshal(data, &value); err != nil {
			return nil, err
		}
		callbacks <- qwenWorkStreamCallback{method: method, payload: value.Payload, err: value.Error}
		if method == pluginabi.MethodHostStreamClose && len(value.ErrorDetail) > 0 {
			sawDetail = true
			var detail pluginabi.Error
			if err := json.Unmarshal(value.ErrorDetail, &detail); err != nil {
				return nil, err
			}
			if detail.HTTPStatus != 502 || !detail.Retryable {
				t.Errorf("error detail = %+v", detail)
			}
		}
		return []byte(`{"ok":true}`), nil
	})
	if _, err := plugin.handleExecuteStream(raw); err != nil {
		t.Fatalf("handleExecuteStream: %v", err)
	}
	timeout := time.After(3 * time.Second)
	for {
		select {
		case item := <-callbacks:
			if item.method == pluginabi.MethodHostStreamEmit && bytes.Contains(item.payload, []byte("garbage")) {
				t.Fatalf("garbage reached stream: %s", item.payload)
			}
			if item.method == pluginabi.MethodHostStreamClose {
				if !sawDetail {
					t.Fatal("stream close omitted error_detail")
				}
				if item.err == "" {
					t.Fatal("stream closed without error")
				}
				return
			}
		case <-timeout:
			t.Fatal("timed out waiting for stream close")
		}
	}
}

func newQwenWorkThoughtTestServer(t *testing.T, stream bool, body string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/desktop-sessions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "session-token",
				"base_url":      "http://" + r.Host,
				"expires_at_ms": time.Now().Add(time.Hour).UnixMilli(),
			})
		case "/v1/chat/completions":
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, body)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, body)
		default:
			http.NotFound(w, r)
		}
	}))
}

func newQwenWorkExecutorTestServer(t *testing.T, stream bool, requestModels chan<- string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/desktop-sessions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "session-token",
				"base_url":      "http://" + r.Host,
				"expires_at_ms": time.Now().Add(time.Hour).UnixMilli(),
			})
		case "/v1/chat/completions":
			var body struct {
				Model string `json:"model"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode upstream request: %v", err)
			}
			requestModels <- body.Model
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"model\":\"qwenwork/flash\",\"choices\":[{\"delta\":{\"content\":\"OK\"}}]}\r\n\r\n")
				fmt.Fprint(w, "data: {\"model\":\"qwenwork/flash\",\"choices\":[],\"usage\":{\"prompt_tokens\":10}}\n\n")
				fmt.Fprint(w, "data: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"chatcmpl-test","object":"chat.completion","model":"qwenwork/flash","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
}

func marshalQwenWorkTest(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
