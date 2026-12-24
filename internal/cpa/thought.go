package cpa

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
)

const (
	thinkOpen                = "<think>"
	thinkClose               = "</think>"
	unmatchedThinkCloseText  = "upstream emitted an unmatched thinking close tag"
	unmatchedThinkCloseLimit = 10
	initialContentLimit      = 128
)

type thoughtPiece struct {
	Text      string
	Reasoning string
	Err       string
}

type thoughtSplitter struct {
	pending   string
	inThink   bool
	decided   bool
	unmatched int
}

func (s *thoughtSplitter) feed(input string) []thoughtPiece {
	s.pending += input
	var out []thoughtPiece
	for {
		if s.inThink {
			end := strings.Index(s.pending, thinkClose)
			if end < 0 {
				keep := partialTagSuffix(s.pending, thinkClose)
				if keep < len(s.pending) {
					out = append(out, thoughtPiece{Reasoning: s.pending[:len(s.pending)-keep]})
				}
				s.pending = s.pending[len(s.pending)-keep:]
				return out
			}
			if end > 0 {
				out = append(out, thoughtPiece{Reasoning: s.pending[:end]})
			}
			s.pending = s.pending[end+len(thinkClose):]
			s.inThink = false
			s.decided = true
			continue
		}
		if !s.decided {
			trimmed := strings.TrimLeft(s.pending, " \t\r\n")
			if trimmed == "" {
				out = append(out, thoughtPiece{Text: s.pending})
				s.pending = ""
				return out
			}
			if strings.HasPrefix(trimmed, thinkOpen) {
				leading := s.pending[:len(s.pending)-len(trimmed)]
				if leading != "" {
					out = append(out, thoughtPiece{Text: leading})
				}
				s.pending = trimmed[len(thinkOpen):]
				s.inThink = true
				continue
			}
			if strings.HasPrefix(trimmed, thinkClose) {
				return append(out, thoughtPiece{Err: unmatchedThinkCloseText})
			}
			if isTagPrefix(trimmed, thinkOpen, thinkClose) {
				return out
			}
			if strings.HasPrefix(trimmed, "<") {
				s.decided = true
				continue
			}
			if strings.Contains(trimmed, "<tool_call") || strings.Contains(trimmed, "<invoke") || strings.Contains(trimmed, "<function_calls") || strings.Contains(trimmed, "<function=") {
				s.decided = true
				continue
			}
			if end := strings.Index(trimmed, thinkClose); end >= 0 {
				if looksCodeLike(trimmed[:end]) {
					s.decided = true
					continue
				}
				if end <= initialContentLimit {
					return append(out, thoughtPiece{Err: unmatchedThinkCloseText})
				}
			}
			if len(s.pending) < initialContentLimit {
				return out
			}
			s.decided = true
			continue
		}

		combined := s.pending
		keep := partialTagSuffix(combined, thinkClose)
		scan := combined
		if keep > 0 {
			scan = combined[:len(combined)-keep]
		}
		if count := strings.Count(scan, thinkClose); count > 0 {
			s.unmatched += count
			if s.unmatched >= unmatchedThinkCloseLimit {
				return append(out, thoughtPiece{Err: unmatchedThinkCloseText})
			}
		}
		if keep < len(combined) {
			out = append(out, thoughtPiece{Text: combined[:len(combined)-keep]})
		}
		s.pending = combined[len(combined)-keep:]
		return out
	}
}

func (s *thoughtSplitter) flush() []thoughtPiece {
	if s.pending == "" {
		s.inThink = false
		s.decided = true
		return nil
	}
	piece := thoughtPiece{Text: s.pending}
	if s.inThink {
		piece = thoughtPiece{Reasoning: s.pending}
	}
	s.pending = ""
	s.inThink = false
	s.decided = true
	return []thoughtPiece{piece}
}

func isTagPrefix(text string, tags ...string) bool {
	for _, tag := range tags {
		if len(text) < len(tag) && strings.HasPrefix(tag, text) {
			return true
		}
	}
	return false
}

func looksCodeLike(text string) bool {
	return strings.ContainsAny(text, "=\"`{}[]")
}

func partialTagSuffix(text string, tags ...string) int {
	keep := 0
	for _, tag := range tags {
		limit := len(tag) - 1
		if len(text) < limit {
			limit = len(text)
		}
		for size := limit; size > keep; size-- {
			if strings.HasSuffix(text, tag[:size]) {
				keep = size
				break
			}
		}
	}
	return keep
}

func joinThoughtPieces(pieces []thoughtPiece) (string, string, error) {
	var text strings.Builder
	var reasoning strings.Builder
	for _, piece := range pieces {
		if piece.Err != "" {
			return "", "", &thoughtOutputError{message: piece.Err}
		}
		text.WriteString(piece.Text)
		reasoning.WriteString(piece.Reasoning)
	}
	return text.String(), reasoning.String(), nil
}

type thoughtOutputError struct {
	message string
}

func (e *thoughtOutputError) Error() string { return e.message }

type thoughtFilter struct {
	choices map[int]*thoughtSplitter
	id      string
	object  string
	created any
}

func newThoughtFilter() *thoughtFilter {
	return &thoughtFilter{choices: map[int]*thoughtSplitter{}}
}

func (f *thoughtFilter) splitter(index int) *thoughtSplitter {
	splitter := f.choices[index]
	if splitter == nil {
		splitter = &thoughtSplitter{}
		f.choices[index] = splitter
	}
	return splitter
}

func (f *thoughtFilter) rememberMetadata(doc map[string]any) {
	if value, ok := doc["id"].(string); ok && value != "" {
		f.id = value
	}
	if value, ok := doc["object"].(string); ok && value != "" {
		f.object = value
	}
	if value, ok := doc["created"]; ok {
		f.created = value
	}
}

func mergeReasoning(existing any, extracted string) string {
	current, _ := existing.(string)
	return current + extracted
}

func mergeThoughtDelta(delta map[string]any, text, reasoning string) bool {
	changed := false
	if text != "" {
		current, _ := delta["content"].(string)
		delta["content"] = current + text
		changed = true
	}
	if reasoning != "" {
		delta["reasoning_content"] = mergeReasoning(delta["reasoning_content"], reasoning)
		changed = true
	}
	return changed
}

func filterCompletionThoughts(payload []byte) ([]byte, error) {
	var doc map[string]any
	if json.Unmarshal(payload, &doc) != nil || doc == nil {
		return payload, nil
	}
	choices, _ := doc["choices"].([]any)
	changed := false
	for _, rawChoice := range choices {
		choice, _ := rawChoice.(map[string]any)
		message, _ := choice["message"].(map[string]any)
		content, _ := message["content"].(string)
		if content == "" {
			continue
		}
		var splitter thoughtSplitter
		pieces := append(splitter.feed(content), splitter.flush()...)
		text, reasoning, err := joinThoughtPieces(pieces)
		if err != nil {
			return nil, err
		}
		if text != content {
			message["content"] = text
			changed = true
		}
		if reasoning != "" {
			message["reasoning_content"] = mergeReasoning(message["reasoning_content"], reasoning)
			changed = true
		}
	}
	if !changed {
		return payload, nil
	}
	return json.Marshal(doc)
}

func (f *thoughtFilter) filterSSELine(line []byte) ([][]byte, error) {
	trimmed := bytes.TrimSpace(line)
	payload, ok := bytes.CutPrefix(trimmed, []byte("data:"))
	if !ok {
		return [][]byte{line}, nil
	}
	jsonPart := bytes.TrimSpace(payload)
	if bytes.Equal(jsonPart, []byte("[DONE]")) {
		out := [][]byte{}
		if chunk := f.flushSSEChunk(); len(chunk) > 0 {
			out = append(out, chunk)
		}
		return append(out, line), nil
	}
	if len(jsonPart) == 0 || jsonPart[0] != '{' {
		return [][]byte{line}, nil
	}
	var doc map[string]any
	if json.Unmarshal(jsonPart, &doc) != nil || doc == nil {
		return [][]byte{line}, nil
	}
	f.rememberMetadata(doc)
	choices, _ := doc["choices"].([]any)
	changed := false
	for _, rawChoice := range choices {
		choice, _ := rawChoice.(map[string]any)
		index := 0
		if value, ok := choice["index"].(float64); ok {
			index = int(value)
		}
		delta, _ := choice["delta"].(map[string]any)
		if delta == nil {
			delta = map[string]any{}
			choice["delta"] = delta
		}
		splitter := f.splitter(index)
		if content, ok := delta["content"].(string); ok && content != "" {
			text, reasoning, err := joinThoughtPieces(splitter.feed(content))
			if err != nil {
				return nil, err
			}
			if text != content || reasoning != "" {
				delta["content"] = text
				if reasoning != "" {
					delta["reasoning_content"] = mergeReasoning(delta["reasoning_content"], reasoning)
				}
				changed = true
			}
		}
		if finish, _ := choice["finish_reason"].(string); finish != "" {
			text, reasoning, err := joinThoughtPieces(splitter.flush())
			if err != nil {
				return nil, err
			}
			if mergeThoughtDelta(delta, text, reasoning) {
				changed = true
			}
		}
	}
	if !changed {
		return [][]byte{line}, nil
	}
	updated, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	ending := []byte{}
	if bytes.HasSuffix(line, []byte("\r\n")) {
		ending = []byte("\r\n")
	} else if bytes.HasSuffix(line, []byte("\n")) {
		ending = []byte("\n")
	}
	filtered := append(append([]byte("data: "), updated...), ending...)
	return [][]byte{filtered}, nil
}

func (f *thoughtFilter) flushSSEChunk() []byte {
	indices := make([]int, 0, len(f.choices))
	for index := range f.choices {
		indices = append(indices, index)
	}
	sort.Ints(indices)
	var choices []any
	for _, index := range indices {
		text, reasoning, err := joinThoughtPieces(f.choices[index].flush())
		if err != nil || (text == "" && reasoning == "") {
			continue
		}
		delta := map[string]any{}
		mergeThoughtDelta(delta, text, reasoning)
		choices = append(choices, map[string]any{"index": index, "delta": delta})
	}
	if len(choices) == 0 {
		return nil
	}
	doc := map[string]any{"choices": choices}
	if f.id != "" {
		doc["id"] = f.id
	}
	if f.object != "" {
		doc["object"] = f.object
	}
	if f.created != nil {
		doc["created"] = f.created
	}
	raw, _ := json.Marshal(doc)
	return append([]byte("data: "), append(raw, []byte("\n\n")...)...)
}
