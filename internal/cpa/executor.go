package cpa

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginabi"
	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

var (
	streamClient = &http.Client{}
	execClient   = &http.Client{Timeout: 5 * time.Minute}
)

type rpcExecutorRequest struct {
	pluginapi.ExecutorRequest
	StreamID       string `json:"stream_id,omitempty"`
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

type rpcExecutorStreamResponse struct {
	Headers http.Header `json:"headers,omitempty"`
}

// normalizeResponseModel rewrites the top-level model in an OpenAI-compatible
// response to the actual base model while leaving the request and route model
// identifiers untouched.
func normalizeResponseModel(payload []byte, model string) []byte {
	if model == "" || len(payload) == 0 {
		return payload
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(payload, &obj) != nil || obj == nil {
		return payload
	}
	encoded, err := json.Marshal(model)
	if err != nil {
		return payload
	}
	obj["model"] = encoded
	updated, err := json.Marshal(obj)
	if err != nil {
		return payload
	}
	return updated
}

// normalizeSSELineResponseModel rewrites JSON data events only. Comments,
// keep-alives, and the terminal [DONE] event pass through unchanged.
func normalizeSSELineResponseModel(line []byte, model string) []byte {
	if model == "" || len(line) == 0 {
		return line
	}
	trimmed := bytes.TrimSpace(line)
	payload, ok := bytes.CutPrefix(trimmed, []byte("data:"))
	if !ok {
		return line
	}
	jsonPart := bytes.TrimSpace(payload)
	if len(jsonPart) == 0 || jsonPart[0] != '{' {
		return line
	}
	updated := normalizeResponseModel(jsonPart, model)
	if bytes.Equal(updated, jsonPart) {
		return line
	}
	ending := []byte{}
	if bytes.HasSuffix(line, []byte("\r\n")) {
		ending = []byte("\r\n")
	} else if bytes.HasSuffix(line, []byte("\n")) {
		ending = []byte("\n")
	}
	return append(append([]byte("data: "), updated...), ending...)
}

func (p *Plugin) upstream(model string, payload []byte, stream bool, storageJSON []byte) (*http.Response, error) {
	cfg := p.Config()
	clean := CleanModelName(model, cfg.ModelPrefix)
	if strings.TrimSpace(clean) == "" {
		return nil, pluginabi.NewError("model_not_found", "unknown qwenwork model: "+model, http.StatusNotFound)
	}
	if len(payload) == 0 {
		return nil, pluginabi.NewError("invalid_request", "empty request payload", http.StatusBadRequest)
	}
	var body map[string]any
	if err := json.Unmarshal(payload, &body); err != nil {
		return nil, pluginabi.NewError("invalid_request", "payload is not a JSON object: "+err.Error(), http.StatusBadRequest)
	}
	body["model"] = clean
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	cred, err := credentialFromStorage(storageJSON, cfg)
	if err != nil {
		return nil, pluginabi.NewError("auth_error", "千问办公凭据不可用: "+err.Error(), http.StatusUnauthorized)
	}
	if !IsKnownModel(clean, "") && !p.isDynamicModelKnown(cred, clean) {
		return nil, pluginabi.NewError("model_not_found", "unknown qwenwork model: "+model, http.StatusNotFound)
	}
	for attempt := 0; attempt < 2; attempt++ {
		sess, err := ensureSessionFor(cred)
		if err != nil {
			return nil, pluginabi.NewError("auth_error", "千问办公登录态不可用: "+err.Error(), http.StatusUnauthorized)
		}
		base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
		if base == "" {
			base = sess.BaseURL
		}
		client := execClient
		if stream {
			client = streamClient
		}
		req, err := http.NewRequestWithContext(p.ctx, http.MethodPost, base+"/v1/chat/completions", bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		req.Header.Set("authorization", "Bearer "+sess.AccessToken)
		req.Header.Set("content-type", "application/json")
		req.Header.Set("accept-encoding", "identity")
		if stream {
			req.Header.Set("accept", "text/event-stream")
		} else {
			req.Header.Set("accept", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			resp.Body.Close()
			invalidateSession(cred)
			continue
		}
		return resp, nil
	}
	return nil, pluginabi.NewError("auth_error", "上游鉴权失败", http.StatusUnauthorized)
}

func (p *Plugin) handleExecute(raw []byte) (any, error) {
	var req pluginapi.ExecutorRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, fmt.Errorf("decode executor.execute: %w", err)
	}
	payload := req.Payload
	if len(payload) == 0 {
		payload = req.OriginalRequest
	}
	resp, err := p.upstream(req.Model, payload, false, req.StorageJSON)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, pluginabi.NewError("upstream_error", truncate(string(body), 600), resp.StatusCode)
	}
	body, err = filterCompletionThoughts(body)
	if err != nil {
		outputErr := pluginabi.NewError("upstream_invalid_output", err.Error(), http.StatusBadGateway)
		outputErr.Retryable = true
		return nil, outputErr
	}
	body = normalizeResponseModel(body, CleanModelName(req.Model, p.Config().ModelPrefix))
	headers := http.Header{}
	if ct := resp.Header.Get("content-type"); ct != "" {
		headers.Set("content-type", ct)
	}
	return pluginapi.ExecutorResponse{Payload: body, Headers: headers}, nil
}

func (p *Plugin) handleExecuteStream(raw []byte) (any, error) {
	var req rpcExecutorRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, fmt.Errorf("decode executor.execute_stream: %w", err)
	}
	payload := req.Payload
	if len(payload) == 0 {
		payload = req.OriginalRequest
	}
	resp, err := p.upstream(req.Model, payload, true, req.StorageJSON)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return nil, pluginabi.NewError("upstream_error", truncate(string(body), 600), resp.StatusCode)
	}

	headers := http.Header{}
	headers.Set("Content-Type", "text/event-stream")
	headers.Set("Cache-Control", "no-cache")
	headers.Set("Connection", "keep-alive")
	streamID := strings.TrimSpace(req.StreamID)
	if streamID == "" {
		streamID = newUUID()
	}
	responseModel := CleanModelName(req.Model, p.Config().ModelPrefix)
	go func() {
		defer resp.Body.Close()
		reader := bufio.NewReaderSize(resp.Body, 32*1024)
		filter := newThoughtFilter()
		for {
			line, err := reader.ReadBytes('\n')
			if len(line) > 0 {
				filtered, filterErr := filter.filterSSELine(line)
				if filterErr != nil {
					outputErr := pluginabi.NewError("upstream_invalid_output", filterErr.Error(), http.StatusBadGateway)
					outputErr.Retryable = true
					_ = p.closeStream(streamID, outputErr)
					return
				}
				for _, chunk := range filtered {
					chunk = normalizeSSELineResponseModel(chunk, responseModel)
					if emitErr := p.emitStreamChunk(streamID, chunk); emitErr != nil {
						_ = p.closeStream(streamID, emitErr)
						return
					}
				}
			}
			if err != nil {
				if pending := filter.flushSSEChunk(); len(pending) > 0 {
					pending = normalizeSSELineResponseModel(pending, responseModel)
					if emitErr := p.emitStreamChunk(streamID, pending); emitErr != nil {
						_ = p.closeStream(streamID, emitErr)
						return
					}
				}
				if err != io.EOF {
					_ = p.closeStream(streamID, err)
				} else {
					_ = p.closeStream(streamID, nil)
				}
				return
			}
		}
	}()
	return rpcExecutorStreamResponse{Headers: headers}, nil
}
