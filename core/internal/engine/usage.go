package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var modelName = regexp.MustCompile(`^[a-zA-Z0-9._:/-]{1,120}$`)

func cleanModel(m string) string {
	if !modelName.MatchString(m) {
		return "unknown"
	}
	return m
}
func digest(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
func validCounts(c Counts) bool {
	for _, v := range []int64{c.Input, c.Output, c.Cached, c.CacheWrite, c.Reasoning} {
		if v < 0 || v > 1e15 {
			return false
		}
	}
	return true
}
func difference(now, old Counts) Counts {
	return Counts{max(now.Input-old.Input, 0), max(now.Output-old.Output, 0), max(now.Cached-old.Cached, 0), max(now.CacheWrite-old.CacheWrite, 0), max(now.Reasoning-old.Reasoning, 0)}
}
func highWater(a, b Counts) Counts {
	return Counts{max(a.Input, b.Input), max(a.Output, b.Output), max(a.Cached, b.Cached), max(a.CacheWrite, b.CacheWrite), max(a.Reasoning, b.Reasoning)}
}
func add(a, b Counts) Counts {
	return Counts{a.Input + b.Input, a.Output + b.Output, a.Cached + b.Cached, a.CacheWrite + b.CacheWrite, a.Reasoning + b.Reasoning}
}
func (s *Store) Record(agent, model, source, series, event string, c Counts, cumulative bool, available ...string) error {
	if (agent != "codex" && agent != "claude" && agent != "agy") || !validCounts(c) || series == "" {
		return errors.New("неверное usage-событие")
	}
	model = cleanModel(model)
	key := digest(agent + "|" + source + "|" + series)
	event = digest(key + "|" + event)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !cumulative && s.db.Seen[event] {
		return nil
	}
	if len(s.db.Seen) > 100000 || len(s.db.Counters) > 100000 {
		return errors.New("достигнут лимит индекса usage; нужен архив")
	}
	// Transactional copy: a failed disk write must not acknowledge or lose telemetry.
	previous, _ := json.Marshal(s.db)
	delta := c
	if cumulative {
		delta = difference(c, s.db.Counters[key])
		s.db.Counters[key] = highWater(c, s.db.Counters[key])
	} else {
		s.db.Seen[event] = true
	}
	{
		found := false
		for i := range s.db.Usage {
			r := &s.db.Usage[i]
			if r.Agent == agent && r.Model == model && r.Source == source {
				r.Counts = add(r.Counts, delta)
				r.Available = union(r.Available, available)
				r.Updated = time.Now().UTC().Format(time.RFC3339)
				found = true
				break
			}
		}
		if !found {
			s.db.Usage = append(s.db.Usage, UsageRow{agent, model, source, delta, time.Now().UTC().Format(time.RFC3339), available})
		}
	}
	if e := s.saveLocked(); e != nil {
		json.Unmarshal(previous, &s.db)
		return e
	}
	return nil
}
func obj(v any) map[string]any { m, _ := v.(map[string]any); return m }
func str(v any) string         { s, _ := v.(string); return s }
func number(v any) int64 {
	switch n := v.(type) {
	case json.Number:
		i, e := n.Int64()
		if e != nil {
			return -1
		}
		return i
	case string:
		i, e := strconv.ParseInt(n, 10, 64)
		if e != nil {
			return -1
		}
		return i
	case nil:
		return 0
	}
	return -1
}
func array(v any) []any { a, _ := v.([]any); return a }
func decode(raw []byte) (map[string]any, error) {
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.UseNumber()
	var m map[string]any
	e := d.Decode(&m)
	return m, e
}

// ImportEvent extracts only allowlisted counters; prompts, responses, tools and credentials are discarded.
func (s *Store) ImportEvent(agent string, raw []byte) (bool, error) {
	m, e := decode(raw)
	if e != nil {
		return false, errors.New("ожидается usage JSON")
	}
	switch agent {
	case "codex":
		if str(m["method"]) != "thread/tokenUsage/updated" {
			return false, nil
		}
		p := obj(m["params"])
		u := obj(obj(p["tokenUsage"])["total"])
		thread := str(p["threadId"])
		if u == nil || thread == "" {
			return false, errors.New("неполное событие Codex")
		}
		c := Counts{Input: number(u["inputTokens"]), Output: number(u["outputTokens"]), Cached: number(u["cachedInputTokens"]), Reasoning: number(u["reasoningOutputTokens"])}
		return true, s.Record(agent, str(p["model"]), "codex-app-server", thread, "", c, true, known(u, map[string]string{"inputTokens": "input", "outputTokens": "output", "cachedInputTokens": "cached", "reasoningOutputTokens": "reasoning"})...)
	case "agy":
		// Final results are cumulative within a conversation; intermediate steps must not be added again.
		if str(m["event"]) != "" {
			if str(m["event"]) != "result" {
				return false, nil
			}
			m = obj(m["result"])
		}
		u := obj(m["usage"])
		session := str(m["conversation_id"])
		if u == nil || session == "" {
			return false, nil
		}
		c := Counts{Input: number(u["input_tokens"]), Output: number(u["output_tokens"]), Cached: number(u["cache_read_tokens"]), Reasoning: number(u["thinking_tokens"])}
		return true, s.Record(agent, str(m["model"]), "agy-headless", session, "", c, true, known(u, map[string]string{"input_tokens": "input", "output_tokens": "output", "cache_read_tokens": "cached", "thinking_tokens": "reasoning"})...)
	case "claude":
		// decode above has already bounded the nesting depth.
		return s.importOTEL(decodeMarked(raw))
	default:
		return false, errors.New("неизвестный источник usage")
	}
}

// repeatedField replaces a JSON object that names a field twice. The standard decoder
// silently keeps the last value, which would make a counter depend on field order.
type repeatedField struct{}

func decodeMarked(raw []byte) any {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return markedValue(d)
}
func markedValue(d *json.Decoder) any {
	t, _ := d.Token()
	switch t {
	case json.Delim('{'):
		m, repeated := map[string]any{}, false
		for d.More() {
			t, _ := d.Token()
			key := str(t)
			_, seen := m[key]
			repeated = repeated || seen
			m[key] = markedValue(d)
		}
		d.Token()
		if repeated {
			return repeatedField{}
		}
		return m
	case json.Delim('['):
		a := []any{}
		for d.More() {
			a = append(a, markedValue(d))
		}
		d.Token()
		return a
	}
	return t
}

// ambiguous reports a repeated field in v itself or below it. The children field is
// left out: its elements are independent and are checked one by one.
func ambiguous(v any, children string) bool {
	switch v := v.(type) {
	case repeatedField:
		return true
	case map[string]any:
		for key, value := range v {
			if (children == "" || key != children) && ambiguous(value, "") {
				return true
			}
		}
	case []any:
		for _, value := range v {
			if ambiguous(value, "") {
				return true
			}
		}
	}
	return false
}

// attributes reports false when a key repeats: the value would be ambiguous.
func attributes(v any) (map[string]string, bool) {
	r, seen := map[string]string{}, map[string]bool{}
	for _, a := range array(v) {
		m := obj(a)
		key := str(m["key"])
		if seen[key] {
			return nil, false
		}
		seen[key] = true
		if s := str(obj(m["value"])["stringValue"]); s != "" {
			r[key] = s
		}
	}
	return r, true
}

// tokenValue reads the point's single number. JS SDK counters default to asDouble even
// for whole tokens. Doubles up to the 1e15 limit hold every integer exactly (< 2^53).
func tokenValue(point map[string]any) (int64, bool) {
	i, d := point["asInt"], point["asDouble"]
	if (i == nil) == (d == nil) {
		return 0, false
	}
	if i != nil {
		n := number(i)
		return n, validCounts(Counts{Input: n})
	}
	literal, ok := d.(json.Number)
	if !ok {
		return 0, false
	}
	f, e := literal.Float64()
	if e != nil || math.Signbit(f) || f > 1e15 || f != math.Trunc(f) {
		return 0, false
	}
	return int64(f), true
}

// unixNano normalizes both encodings in use: a decimal string (OTLP) and a bare number
// (older JS SDKs), so redelivery in the other one is still recognized. Absent is "".
func unixNano(v any) (text string, n uint64, ok bool) {
	if v == nil || v == "" {
		return "", 0, true
	}
	text = str(v)
	if n, ok := v.(json.Number); ok {
		text = n.String()
	}
	n, e := strconv.ParseUint(text, 10, 64)
	return strconv.FormatUint(n, 10), n, e == nil
}

// otelReading is one valid point; its times are kept normalized and as sent.
type otelReading struct {
	session, dims, model, field        string
	start, event, sentStart, sentEvent string
	startNano, eventNano               uint64
	c                                  Counts
	cumulative                         bool
}

// importOTEL skips invalid points so they cannot discard valid ones in the same batch.
// It fails when nothing usable was found, and always when the store cannot save or a
// reading may have been counted before an upgrade. Nothing is counted until the whole
// request is read, so the order of its points does not matter for recognizing those.
func (s *Store) importOTEL(request any) (bool, error) {
	repeated := errors.New("неоднозначный OTEL JSON: повтор поля")
	if ambiguous(request, "resourceMetrics") {
		return false, repeated
	}
	readings := []otelReading{}
	var rejected error
	for _, resource := range array(obj(request)["resourceMetrics"]) {
		if ambiguous(resource, "scopeMetrics") {
			rejected = repeated
			continue
		}
		rm := obj(resource)
		ra, raOK := attributes(obj(rm["resource"])["attributes"])
		for _, scope := range array(rm["scopeMetrics"]) {
			if ambiguous(scope, "metrics") {
				rejected = repeated
				continue
			}
			for _, metric := range array(obj(scope)["metrics"]) {
				if _, bad := metric.(repeatedField); bad {
					rejected = repeated
					continue
				}
				metric := obj(metric)
				if str(metric["name"]) != "claude_code.token.usage" {
					continue
				}
				if ambiguous(metric, "sum") || ambiguous(metric["sum"], "dataPoints") {
					rejected = repeated
					continue
				}
				sum := obj(metric["sum"])
				temporality := number(sum["aggregationTemporality"])
				for _, point := range array(sum["dataPoints"]) {
					if ambiguous(point, "") {
						rejected = repeated
						continue
					}
					point := obj(point)
					attrs, ok := attributes(point["attributes"])
					if !ok || !raOK {
						rejected = errors.New("OTEL с повтором атрибута не учитывается")
						continue
					}
					session := attrs["session.id"]
					if session == "" {
						session = ra["session.id"]
					}
					if session == "" {
						rejected = errors.New("OTEL без session.id не учитывается")
						continue
					}
					// Guessing delta for an unknown temporality would add totals repeatedly.
					if temporality != 1 && temporality != 2 {
						rejected = errors.New("OTEL без aggregationTemporality не учитывается")
						continue
					}
					value, ok := tokenValue(point)
					if !ok {
						rejected = errors.New("ожидается целочисленный token counter")
						continue
					}
					c := Counts{}
					switch attrs["type"] {
					case "input":
						c.Input = value
					case "output":
						c.Output = value
					case "cacheRead":
						c.Cached = value
					case "cacheCreation":
						c.CacheWrite = value
					default:
						continue
					}
					start, startNano, startOK := unixNano(point["startTimeUnixNano"])
					event, eventNano, eventOK := unixNano(point["timeUnixNano"])
					if !startOK || !eventOK || event == "" {
						rejected = errors.New("OTEL без timestamp не учитывается")
						continue
					}
					// Attribute dimensions split series; hash all dimensions, never persist identity attributes.
					dims, _ := json.Marshal(attrs)
					readings = append(readings, otelReading{
						session: session, dims: string(dims), model: attrs["model"],
						field: map[string]string{"input": "input", "output": "output", "cacheRead": "cached", "cacheCreation": "cacheWrite"}[attrs["type"]],
						start: start, event: event, sentStart: str(point["startTimeUnixNano"]), sentEvent: str(point["timeUnixNano"]),
						startNano: startNano, eventNano: eventNano, c: c, cumulative: temporality == 2,
					})
				}
			}
		}
	}
	if len(readings) == 0 {
		return false, rejected
	}
	if e := s.learnOTELWidths(readings); e != nil {
		return false, e
	}
	found := false
	var refused error
	for _, r := range readings {
		if e := s.adoptSavedOTEL(r); e == errOTELUnrecognized {
			refused = e // the others are independent and safe to send again
			continue
		} else if e != nil {
			return found, e
		}
		if e := s.Record("claude", r.model, "claude-otel", otelSeries(r.session, r.start, r.dims), r.event, r.c, r.cumulative, r.field); e != nil {
			return found, e
		}
		found = true
	}
	return found, refused
}

func union(a, b []string) []string {
	r := append([]string{}, a...)
	for _, v := range b {
		found := false
		for _, old := range r {
			if old == v {
				found = true
			}
		}
		if !found {
			r = append(r, v)
		}
	}
	return r
}
func known(m map[string]any, fields map[string]string) []string {
	r := []string{}
	for k, v := range fields {
		if m[k] != nil {
			r = append(r, v)
		}
	}
	return r
}
