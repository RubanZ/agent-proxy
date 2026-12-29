package engine

import (
	"encoding/json"
	"errors"
)

// UsageStream associates exec's unlabelled cumulative turn snapshots with the
// preceding thread.started envelope. Never inspect assistant-message text.
// A scanner owns one instance; interleaved CLI processes own separate instances.
type UsageStream struct{ thread string }

func (s *UsageStream) Event(agent string, raw []byte) ([]byte, error) {
	if agent != "codex" {
		return raw, nil
	}
	m, err := decode(raw)
	if err != nil {
		return nil, err
	}
	if !json.Valid(raw) || ambiguous(decodeMarked(raw), "") {
		return nil, errors.New("неоднозначное usage JSON")
	}
	switch str(m["type"]) {
	case "thread.started":
		s.thread = str(m["thread_id"])
		if s.thread == "" || len(s.thread) > 256 {
			s.thread = ""
			return nil, errors.New("неверная идентичность exec usage")
		}
		return nil, nil
	case "turn.completed":
		if s.thread == "" {
			return nil, errors.New("exec usage без thread.started")
		}
		u := obj(m["usage"])
		if u == nil {
			return nil, errors.New("exec usage отсутствует")
		}
		mapping := map[string]string{"input_tokens": "inputTokens", "output_tokens": "outputTokens", "cached_input_tokens": "cachedInputTokens", "reasoning_output_tokens": "reasoningOutputTokens"}
		total := map[string]any{}
		for from, to := range mapping {
			v, ok := u[from]
			if !ok {
				if from == "input_tokens" || from == "output_tokens" {
					return nil, errors.New("неполное exec usage")
				}
				continue
			}
			n, ok := v.(json.Number)
			if !ok {
				return nil, errors.New("нечисловое exec usage")
			}
			i, e := n.Int64()
			if e != nil || i < 0 || i > 1e15 {
				return nil, errors.New("неверный счётчик exec usage")
			}
			total[to] = i
		}
		if v, ok := total["cachedInputTokens"].(int64); ok && v > total["inputTokens"].(int64) {
			return nil, errors.New("кэш превышает входные токены")
		}
		if v, ok := total["reasoningOutputTokens"].(int64); ok && v > total["outputTokens"].(int64) {
			return nil, errors.New("reasoning превышает выходные токены")
		}
		// Both APIs expose thread totals. Reuse the app-server series so replay,
		// resumed threads, and observing both transports cannot count a total twice.
		return json.Marshal(map[string]any{"method": "thread/tokenUsage/updated", "params": map[string]any{"threadId": s.thread, "tokenUsage": map[string]any{"total": total}}})
	default:
		return raw, nil
	}
}
