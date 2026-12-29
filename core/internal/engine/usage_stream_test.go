package engine

import (
	"fmt"
	"testing"
)

func TestExecUsageStream(t *testing.T) {
	s, e := OpenStore(privateDir(t))
	if e != nil {
		t.Fatal(e)
	}
	feed := func(stream *UsageStream, raw string) {
		t.Helper()
		b, e := stream.Event("codex", []byte(raw))
		if e != nil {
			t.Fatal(e)
		}
		if len(b) > 0 {
			if _, e = s.ImportEvent("codex", b); e != nil {
				t.Fatal(e)
			}
		}
	}
	for replay := 0; replay < 2; replay++ {
		stream := &UsageStream{}
		feed(stream, `{"type":"thread.started","thread_id":"synthetic-only"}`)
		for _, n := range []int{9879, 9879, 9999, 9980} {
			feed(stream, `{"type":"turn.started"}`)
			feed(stream, fmt.Sprintf(`{"type":"turn.completed","usage":{"input_tokens":%d,"cached_input_tokens":6656,"output_tokens":5,"reasoning_output_tokens":2}}`, n))
		}
	}
	rows := s.Usage()
	if len(rows) != 1 || rows[0].Counts != (Counts{Input: 9999, Cached: 6656, Output: 5, Reasoning: 2}) {
		t.Fatal("wrong cumulative counts")
	}
	// The app-server transport for the same thread shares its persisted high water.
	s.ImportEvent("codex", []byte(`{"method":"thread/tokenUsage/updated","params":{"threadId":"synthetic-only","tokenUsage":{"total":{"inputTokens":9999,"cachedInputTokens":6656,"outputTokens":5,"reasoningOutputTokens":2}}}}`))
	if s.Usage()[0].Counts.Input != 9999 {
		t.Fatal("cross transport double count")
	}
	other := &UsageStream{}
	feed(other, `{"type":"thread.started","thread_id":"independent"}`)
	feed(other, `{"type":"turn.completed","usage":{"input_tokens":9879,"cached_input_tokens":6656,"output_tokens":5}}`)
	if s.Usage()[0].Counts.Input != 19878 || s.Usage()[0].Counts.Output != 10 {
		t.Fatal("independent thread lost")
	}
}
func TestExecUsageRejectsBadData(t *testing.T) {
	for _, usage := range []string{`{}`, `{"input_tokens":-1,"output_tokens":5}`, `{"input_tokens":1.5,"output_tokens":5}`, `{"input_tokens":"9879","output_tokens":5}`, `{"input_tokens":9879,"output_tokens":5,"cached_input_tokens":9999}`, `{"input_tokens":9879,"output_tokens":5,"reasoning_output_tokens":6}`, `{"input_tokens":1e30,"output_tokens":5}`} {
		stream := &UsageStream{thread: "fixture"}
		if _, e := stream.Event("codex", []byte(`{"type":"turn.completed","usage":`+usage+`}`)); e == nil {
			t.Fatal("accepted invalid counts")
		}
	}
	if _, e := (&UsageStream{}).Event("codex", []byte(`{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`)); e == nil {
		t.Fatal("accepted unlabelled total")
	}
	s, _ := OpenStore(privateDir(t))
	stream := &UsageStream{}
	raw := []byte(`{"type":"item.completed","item":{"type":"agent_message","text":"{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":9999,\"output_tokens\":5}}"}}`)
	b, e := stream.Event("codex", raw)
	if e != nil {
		t.Fatal(e)
	}
	s.ImportEvent("codex", b)
	if len(s.Usage()) != 0 {
		t.Fatal("model text became usage")
	}
}
