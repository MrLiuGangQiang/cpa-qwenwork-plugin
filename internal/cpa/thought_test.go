package cpa

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestThoughtSplitter(t *testing.T) {
	cases := []struct {
		name      string
		chunks    []string
		wantText  string
		wantThink string
		wantErr   bool
	}{
		{name: "complete block", chunks: []string{"<think>hidden</think>before after"}, wantText: "before after", wantThink: "hidden"},
		{name: "split tags", chunks: []string{"<thi", "nk>hidden</thi", "nk>before after"}, wantText: "before after", wantThink: "hidden"},
		{name: "unclosed block", chunks: []string{"<think>hidden"}, wantThink: "hidden"},
		{name: "partial opener", chunks: []string{"before <thi"}, wantText: "before <thi"},
		{name: "stray close", chunks: []string{"line</think>garbage"}, wantErr: true},
		{name: "literal tags in code", chunks: []string{`const thinkOpen = "<think>"; const thinkClose = "</think>";`}, wantText: `const thinkOpen = "<think>"; const thinkClose = "</think>";`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var splitter thoughtSplitter
			var pieces []thoughtPiece
			for _, chunk := range tc.chunks {
				pieces = append(pieces, splitter.feed(chunk)...)
			}
			pieces = append(pieces, splitter.flush()...)
			text, reasoning, err := joinThoughtPieces(pieces)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected unmatched thinking close error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if text != tc.wantText || reasoning != tc.wantThink {
				t.Fatalf("text=%q reasoning=%q, want text=%q reasoning=%q", text, reasoning, tc.wantText, tc.wantThink)
			}
		})
	}
}

func TestThoughtFilterSSEAllModels(t *testing.T) {
	for _, model := range modelDefs {
		t.Run(model.ID, func(t *testing.T) {
			filter := newThoughtFilter()
			line := []byte(fmt.Sprintf(`data: {"model":"qwenwork/%s","choices":[{"delta":{"content":"<think>hidden</think>before after"}}]}`, model.ID))
			lines, err := filter.filterSSELine(line)
			if err != nil {
				t.Fatal(err)
			}
			if len(lines) != 1 {
				t.Fatalf("lines=%d, want 1", len(lines))
			}
			text, reasoning := decodeThoughtSSE(t, lines[0])
			if text != "before after" || reasoning != "hidden" {
				t.Fatalf("text=%q reasoning=%q", text, reasoning)
			}
		})
	}
}

func TestThoughtFilterSSENoiseAllModels(t *testing.T) {
	for _, model := range modelDefs {
		t.Run(model.ID, func(t *testing.T) {
			filter := newThoughtFilter()
			line := []byte(fmt.Sprintf(`data: {"model":"qwenwork/%s","choices":[{"delta":{"content":"line</think>garbage"}}]}`, model.ID))
			if _, err := filter.filterSSELine(line); err == nil {
				t.Fatal("expected unmatched thinking close error")
			}
		})
	}
}

func TestThoughtFilterObservedNoiseVariants(t *testing.T) {
	samples := []string{
		"line</think>pull the wool.</think>##Case already completed技术 system training， (</think>I</think>Actual work been execute completed recovery.语句</think>",
		"The baseball journal needs head nature provide useful information.\n\n summarizeThe system plan，</think>Brief</think> summary</think>Let user wants: enter application currently and Princeton exact discussion.We encountered ( question � the#\"I just can run my工程师 Received Craft produced tool stdexec47Evaluate final following plan为 Wach helpful Nice</think></think>",
		"ll analysis observed's execution shows users bearing succeeded.</think>代语言模型就 default</think> text:I user wants we, Chinese stone itTo current response planpending tasks) 《 feature",
	}
	for i, sample := range samples {
		t.Run(fmt.Sprintf("sample_%d", i), func(t *testing.T) {
			filter := newThoughtFilter()
			line := []byte(`data: {"choices":[{"delta":{"content":` + fmt.Sprintf("%q", sample) + `}}]}`)
			if lines, err := filter.filterSSELine(line); err == nil || len(lines) != 0 {
				t.Fatalf("lines=%v err=%v", lines, err)
			}
		})
	}
}

func TestThoughtFilterSSESplitTagsAndDoneFlush(t *testing.T) {
	filter := newThoughtFilter()
	chunks := []string{
		`data: {"choices":[{"delta":{"content":"<thi"}}]}`,
		`data: {"choices":[{"delta":{"content":"nk>hidden</thi"}}]}`,
		`data: {"choices":[{"delta":{"content":"nk>before after"}}]}`,
	}
	var text, reasoning string
	for _, chunk := range chunks {
		lines, err := filter.filterSSELine([]byte(chunk))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range lines {
			partText, partReasoning := decodeThoughtSSE(t, line)
			text += partText
			reasoning += partReasoning
		}
	}
	if text != "before after" || reasoning != "hidden" {
		t.Fatalf("text=%q reasoning=%q", text, reasoning)
	}

	filter = newThoughtFilter()
	if _, err := filter.filterSSELine([]byte(`data: {"choices":[{"delta":{"content":"<thi"}}]}`)); err != nil {
		t.Fatal(err)
	}
	lines, err := filter.filterSSELine([]byte("data: [DONE]\n\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 {
		t.Fatalf("done lines=%d, want 2", len(lines))
	}
	text, reasoning = decodeThoughtSSE(t, lines[0])
	if text != "<thi" || reasoning != "" {
		t.Fatalf("flush text=%q reasoning=%q", text, reasoning)
	}
}

func TestFilterCompletionThoughtsAllModels(t *testing.T) {
	for _, model := range modelDefs {
		t.Run(model.ID, func(t *testing.T) {
			payload := []byte(fmt.Sprintf(`{"model":"qwenwork/%s","choices":[{"message":{"role":"assistant","content":"<think>hidden</think>before after"}}]}`, model.ID))
			filtered, err := filterCompletionThoughts(payload)
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				Choices []struct {
					Message struct {
						Content          string `json:"content"`
						ReasoningContent string `json:"reasoning_content"`
					} `json:"message"`
				} `json:"choices"`
			}
			if err := json.Unmarshal(filtered, &doc); err != nil {
				t.Fatal(err)
			}
			if len(doc.Choices) != 1 || doc.Choices[0].Message.Content != "before after" || doc.Choices[0].Message.ReasoningContent != "hidden" {
				t.Fatalf("filtered=%s", filtered)
			}
		})
	}
}

func TestThoughtFilterLiteralTagsPassThrough(t *testing.T) {
	filter := newThoughtFilter()
	content := `const thinkOpen = "<think>"; const thinkClose = "</think>";`
	line := []byte(`data: {"choices":[{"delta":{"content":` + fmt.Sprintf("%q", content) + `}}]}`)
	lines, err := filter.filterSSELine(line)
	if err != nil {
		t.Fatal(err)
	}
	text, reasoning := decodeThoughtSSE(t, lines[0])
	if text != content || reasoning != "" {
		t.Fatalf("text=%q reasoning=%q line=%s", text, reasoning, lines[0])
	}
}

func TestThoughtFilterMultipleChoices(t *testing.T) {
	filter := newThoughtFilter()
	lines := []string{
		`data: {"choices":[{"index":0,"delta":{"content":"<thi"}},{"index":1,"delta":{"content":"<think>one</think>A"}}]}`,
		`data: {"choices":[{"index":0,"delta":{"content":"nk>zero</think>B"}},{"index":1,"delta":{"content":"C"}}]}`,
	}
	texts := map[int]string{}
	reasoning := map[int]string{}
	for _, line := range lines {
		filtered, err := filter.filterSSELine([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		for _, chunk := range filtered {
			var doc struct {
				Choices []struct {
					Index int `json:"index"`
					Delta struct {
						Content          string `json:"content"`
						ReasoningContent string `json:"reasoning_content"`
					} `json:"delta"`
				} `json:"choices"`
			}
			if err := json.Unmarshal(bytes.TrimSpace(bytes.TrimPrefix(chunk, []byte("data:"))), &doc); err != nil {
				t.Fatal(err)
			}
			for _, choice := range doc.Choices {
				texts[choice.Index] += choice.Delta.Content
				reasoning[choice.Index] += choice.Delta.ReasoningContent
			}
		}
	}
	if texts[0] != "B" || reasoning[0] != "zero" || texts[1] != "AC" || reasoning[1] != "one" {
		t.Fatalf("texts=%v reasoning=%v", texts, reasoning)
	}
}

func TestThoughtFilterFlushesBeforeFinish(t *testing.T) {
	filter := newThoughtFilter()
	if _, err := filter.filterSSELine([]byte(`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":123,"choices":[{"index":0,"delta":{"content":"<thi"}}]}`)); err != nil {
		t.Fatal(err)
	}
	lines, err := filter.filterSSELine([]byte(`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":123,"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 {
		t.Fatalf("lines=%d", len(lines))
	}
	var doc struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int    `json:"created"`
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
			Finish string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(bytes.TrimPrefix(lines[0], []byte("data:"))), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.ID != "chatcmpl-1" || doc.Object != "chat.completion.chunk" || doc.Created != 123 || len(doc.Choices) != 1 || doc.Choices[0].Delta.Content != "<thi" || doc.Choices[0].Finish != "stop" {
		t.Fatalf("finish chunk=%s", lines[0])
	}
}

func TestThoughtFilterPreservesExistingReasoningAndToolCalls(t *testing.T) {
	filter := newThoughtFilter()
	line := []byte(`data: {"choices":[{"index":0,"delta":{"reasoning_content":"first","content":"<think>second</think>ok","tool_calls":[{"index":0,"id":"call_1","function":{"name":"fs_read","arguments":"{}"}}]}}]}`)
	lines, err := filter.filterSSELine(line)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Choices []struct {
			Delta struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(bytes.TrimPrefix(lines[0], []byte("data:"))), &doc); err != nil {
		t.Fatal(err)
	}
	delta := doc.Choices[0].Delta
	if delta.Content != "ok" || delta.ReasoningContent != "firstsecond" || len(delta.ToolCalls) != 1 || delta.ToolCalls[0].ID != "call_1" || delta.ToolCalls[0].Function.Name != "fs_read" || delta.ToolCalls[0].Function.Arguments != "{}" {
		t.Fatalf("delta=%+v", delta)
	}
}

func TestThoughtFilterToolCallAtStartPassThrough(t *testing.T) {
	filter := newThoughtFilter()
	content := `<tool_call>{"name":"fs_read","arguments":{"path":"README.md"}}</tool_call>`
	line := []byte(`data: {"choices":[{"delta":{"content":` + fmt.Sprintf("%q", content) + `}}]}`)
	lines, err := filter.filterSSELine(line)
	if err != nil {
		t.Fatal(err)
	}
	text, reasoning := decodeThoughtSSE(t, lines[0])
	if text != content || reasoning != "" {
		t.Fatalf("text=%q reasoning=%q", text, reasoning)
	}
}

func TestThoughtFilterPreservesCRLF(t *testing.T) {
	filter := newThoughtFilter()
	lines, err := filter.filterSSELine([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"<think>hidden</think>ok\"}}]}\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(lines[0], []byte("\r\n")) {
		t.Fatalf("line ending lost: %q", lines[0])
	}
}

func decodeThoughtSSE(t *testing.T, line []byte) (string, string) {
	t.Helper()
	payload := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(line), []byte("data:")))
	if bytes.Equal(payload, []byte("[DONE]")) {
		return "", ""
	}
	var doc struct {
		Choices []struct {
			Delta struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		t.Fatalf("decode SSE %q: %v", line, err)
	}
	var text, reasoning strings.Builder
	for _, choice := range doc.Choices {
		text.WriteString(choice.Delta.Content)
		reasoning.WriteString(choice.Delta.ReasoningContent)
	}
	return text.String(), reasoning.String()
}
