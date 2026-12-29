package engine

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func otelStore(t *testing.T) *Store {
	t.Helper()
	s, e := OpenStore(privateDir(t))
	if e != nil {
		t.Fatal(e)
	}
	return s
}

// otelPoint builds one synthetic input-token point; value holds the raw number fields.
func otelPoint(at, value string) string {
	return fmt.Sprintf(`{"startTimeUnixNano":"1","timeUnixNano":%s,%s,"attributes":[{"key":"session.id","value":{"stringValue":"s"}},{"key":"model","value":{"stringValue":"m"}},{"key":"type","value":{"stringValue":"input"}}]}`, at, value)
}
func otelBatch(temporality string, points ...string) []byte {
	return []byte(`{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"claude_code.token.usage","sum":{` + temporality + `"dataPoints":[` + strings.Join(points, ",") + `]}}]}]}]}`)
}

const cumulativeSum, deltaSum = `"aggregationTemporality":2,`, `"aggregationTemporality":1,`

func otelInput(s *Store) int64 {
	var n int64
	for _, r := range s.Usage() {
		n += r.Counts.Input
	}
	return n
}

// Fixtures are unmodified output of @opentelemetry/sdk-metrics 1.30.1 with a default
// createCounter (valueType DOUBLE), serialized by otlp-transformer 0.41.2 (numeric
// timestamps) and 0.205.0 (string timestamps). Adds 10/4/3/2, export, adds 5/1/1/1, export.
func TestOTELOfficialJSSDKPayloads(t *testing.T) {
	for _, name := range []string{"0.41-cumulative", "0.205-cumulative", "0.205-delta"} {
		t.Run(name, func(t *testing.T) {
			raw, e := os.ReadFile(filepath.Join("testdata", "claude-otel-js-"+name+".jsonl"))
			if e != nil {
				t.Fatal(e)
			}
			exports := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
			if len(exports) != 2 {
				t.Fatalf("exports=%d", len(exports))
			}
			s := otelStore(t)
			b, e := NewBroker("http://127.0.0.1:9", Credentials{})
			if e != nil {
				t.Fatal(e)
			}
			defer b.Close()
			b.SetMetricsHandler(func(raw []byte) error { _, e := s.ImportEvent("claude", raw); return e })
			// Each export is delivered twice, then the first one arrives again late.
			for _, i := range []int{0, 0, 1, 1, 0} {
				req, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/v1/metrics", b.Port()), bytes.NewReader(exports[i]))
				req.Header.Set("Authorization", "Bearer "+b.TelemetryToken())
				r, e := http.DefaultClient.Do(req)
				if e != nil {
					t.Fatal(e)
				}
				r.Body.Close()
				if r.StatusCode != 200 {
					t.Fatalf("SDK export rejected: %d", r.StatusCode)
				}
			}
			rows := s.Usage()
			if len(rows) != 1 || rows[0].Model != "claude-test" || rows[0].Counts != (Counts{Input: 15, Output: 5, Cached: 4, CacheWrite: 3}) || len(rows[0].Available) != 4 {
				t.Fatalf("usage=%+v", rows)
			}
		})
	}
}

func TestOTELNumberValidation(t *testing.T) {
	for value, want := range map[string]int64{
		`"asInt":"10"`:                     10,
		`"asInt":10`:                       10,
		`"asInt":"999999999999999"`:        999999999999999,
		`"asDouble":0`:                     0,
		`"asDouble":10`:                    10,
		`"asDouble":10.0`:                  10,
		`"asDouble":1.5e3`:                 1500,
		`"asDouble":999999999999999`:       999999999999999,
		`"asDouble":1e15`:                  1000000000000000,
		`"asInt":null,"asDouble":10`:       10,
		`"asInt":"10","asDouble":null`:     10,
		`"asInt":"-1"`:                     -1,
		`"asInt":"1000000000000001"`:       -1,
		`"asInt":"9223372036854775808"`:    -1,
		`"asInt":1.5`:                      -1,
		`"asInt":true`:                     -1,
		`"asInt":""`:                       -1,
		`"asDouble":-1`:                    -1,
		`"asDouble":-1e-400`:               -1,
		`"asDouble":10.5`:                  -1,
		`"asDouble":1000000000000001`:      -1,
		`"asDouble":9007199254740993`:      -1,
		`"asDouble":1e300`:                 -1,
		`"asDouble":1e999`:                 -1,
		`"asDouble":"10"`:                  -1,
		`"asDouble":"NaN"`:                 -1,
		`"asDouble":"Infinity"`:            -1,
		`"asDouble":true`:                  -1,
		`"asInt":"10","asDouble":10`:       -1,
		`"asInt":"10","asDouble":20`:       -1,
		`"asInt":null,"asDouble":null`:     -1,
		`"value":10`:                       -1,
		`"asDouble":10,"asDouble":20`:      -1,
		`"asDouble":10,"\u0061sDouble":20`: -1,
	} {
		t.Run(value, func(t *testing.T) {
			s := otelStore(t)
			ok, e := s.ImportEvent("claude", otelBatch(cumulativeSum, otelPoint(`"2"`, value)))
			if want < 0 {
				if ok || e == nil || len(s.Usage()) != 0 {
					t.Fatalf("accepted: %v %v %+v", ok, e, s.Usage())
				}
				return
			}
			if !ok || e != nil || otelInput(s) != want {
				t.Fatalf("got %v %v %d, want %d", ok, e, otelInput(s), want)
			}
		})
	}
}

func TestOTELBadPointDoesNotDropGoodOnes(t *testing.T) {
	bad, good := otelPoint(`"2"`, `"asDouble":1.5`), otelPoint(`"3"`, `"asDouble":10`)
	for _, sum := range []string{cumulativeSum, deltaSum} {
		for _, batch := range [][]byte{otelBatch(sum, bad, good), otelBatch(sum, good, bad)} {
			s := otelStore(t)
			for range 2 {
				if ok, e := s.ImportEvent("claude", batch); !ok || e != nil {
					t.Fatalf("mixed batch: %v %v", ok, e)
				}
			}
			if otelInput(s) != 10 {
				t.Fatalf("input=%d", otelInput(s))
			}
		}
	}
}

// Bad points must not move the high-water mark, and the same reading must count once
// whichever number or timestamp encoding delivers it.
func TestOTELDeltaAcrossEncodingsAndRedelivery(t *testing.T) {
	s := otelStore(t)
	for _, step := range []struct {
		at, value string
		want      int64
	}{
		{`"2"`, `"asInt":"10"`, 10},
		{`2`, `"asDouble":10`, 10},
		{`"3"`, `"asDouble":1e300`, 10},
		{`"4"`, `"asDouble":25`, 25},
		{`"2"`, `"asInt":"10"`, 25},
		{`"5"`, `"asInt":"30"`, 30},
	} {
		s.ImportEvent("claude", otelBatch(cumulativeSum, otelPoint(step.at, step.value)))
		if otelInput(s) != step.want {
			t.Fatalf("after %+v input=%d", step, otelInput(s))
		}
	}
	s = otelStore(t)
	for _, at := range []string{`"7"`, `7`, `"7"`, `"8"`} {
		if _, e := s.ImportEvent("claude", otelBatch(deltaSum, otelPoint(at, `"asDouble":3`))); e != nil {
			t.Fatal(e)
		}
	}
	if otelInput(s) != 6 {
		t.Fatalf("delta input=%d", otelInput(s))
	}
}

func TestOTELAmbiguousPointsRejected(t *testing.T) {
	point := otelPoint(`"2"`, `"asInt":"10"`)
	for name, raw := range map[string][]byte{
		"repeat under empty name": otelBatch(cumulativeSum, strings.Replace(point, `{`, `{"":{"a":1,"a":2},`, 1)),
		"duplicate attribute":     otelBatch(cumulativeSum, strings.Replace(point, `"attributes":[`, `"attributes":[{"key":"type","value":{"stringValue":"output"}},`, 1)),
		"missing temporality":     otelBatch("", point),
		"unknown temporality":     otelBatch(`"aggregationTemporality":0,`, point),
		"fractional timestamp":    otelBatch(cumulativeSum, otelPoint(`2.5`, `"asInt":"10"`)),
		"negative timestamp":      otelBatch(cumulativeSum, otelPoint(`"-2"`, `"asInt":"10"`)),
		"malformed start time":    otelBatch(cumulativeSum, strings.Replace(point, `"startTimeUnixNano":"1"`, `"startTimeUnixNano":true`, 1)),
		"duplicate JSON sum key":  otelBatch(`"aggregationTemporality":1,"aggregationTemporality":2,`, point),
	} {
		t.Run(name, func(t *testing.T) {
			s := otelStore(t)
			if ok, e := s.ImportEvent("claude", raw); ok || e == nil || len(s.Usage()) != 0 {
				t.Fatalf("accepted: %v %v %+v", ok, e, s.Usage())
			}
		})
	}
}

// The fixture is state written by the importer before timestamps were normalized: one
// asInt 10 per model, named <start form>-<temporality>. Upgrading must neither count
// those points again nor lose later growth, including across another restart.
func TestOTELUpgradeKeepsSavedSeries(t *testing.T) {
	saved, e := os.ReadFile(filepath.Join("testdata", "claude-otel-state-before-normalization.json"))
	if e != nil {
		t.Fatal(e)
	}
	for form, start := range map[string]string{"canonical": `"1"`, "numeric": `1`, "padded": `"01"`} {
		for temporality, want := range map[int][]int64{1: {10, 10, 25, 25}, 2: {10, 10, 15, 15}} {
			name := fmt.Sprintf("%s-%d", form, temporality)
			t.Run(name, func(t *testing.T) {
				dir := privateDir(t)
				if e := os.WriteFile(filepath.Join(dir, "state.json"), saved, 0600); e != nil {
					t.Fatal(e)
				}
				point := func(at, value string) []byte {
					p := strings.Replace(otelPoint(at, value), `"startTimeUnixNano":"1"`, `"startTimeUnixNano":`+start, 1)
					p = strings.Replace(p, `"stringValue":"s"`, `"stringValue":"`+name+`"`, 1)
					p = strings.Replace(p, `"stringValue":"m"`, `"stringValue":"`+name+`"`, 1)
					return otelBatch(fmt.Sprintf(`"aggregationTemporality":%d,`, temporality), p)
				}
				replay, growth := point(`"2"`, `"asInt":"10"`), point(`"3"`, `"asDouble":15`)
				for i, raw := range [][]byte{replay, replay, growth, growth} {
					s, e := OpenStore(dir)
					if e != nil {
						t.Fatal(e)
					}
					if _, e = s.ImportEvent("claude", raw); e != nil {
						t.Fatal(e)
					}
					for _, r := range s.Usage() {
						if r.Model == name && r.Counts.Input != want[i] {
							t.Fatalf("step %d: input=%d want=%d", i, r.Counts.Input, want[i])
						}
					}
				}
			})
		}
	}
}

func output(point string) string {
	return strings.Replace(point, `"stringValue":"input"`, `"stringValue":"output"`, 1)
}

// A repeated JSON field rejects only the smallest container it makes ambiguous.
func TestOTELRepeatedFieldKeepsIndependentData(t *testing.T) {
	good := otelPoint(`"3"`, `"asInt":"10"`)
	inPoint := output(otelPoint(`"2"`, `"asInt":"7","asInt":"8"`))
	inAttribute := strings.Replace(output(otelPoint(`"2"`, `"asInt":"7"`)), `{"stringValue":"output"}`, `{"stringValue":"input","stringValue":"output"}`, 1)
	for _, sum := range []string{cumulativeSum, deltaSum} {
		metric := func(sum string, points ...string) string {
			return `{"name":"claude_code.token.usage","sum":{` + sum + `"dataPoints":[` + strings.Join(points, ",") + `]}}`
		}
		scope := func(metrics ...string) string { return `{"metrics":[` + strings.Join(metrics, ",") + `]}` }
		resource := func(scopes ...string) string { return `{"scopeMetrics":[` + strings.Join(scopes, ",") + `]}` }
		request := func(resources ...string) string {
			return `{"resourceMetrics":[` + strings.Join(resources, ",") + `]}`
		}
		bad := output(otelPoint(`"2"`, `"asInt":"7"`))
		badMetric := metric(sum+sum, bad)
		badScope := `{"metrics":[],` + scope(metric(sum, bad))[1:]
		badResource := `{"resource":{"attributes":[],"attributes":[]},` + resource(scope(metric(sum, bad)))[1:]
		for name, pair := range map[string][2]string{
			"point":     {request(resource(scope(metric(sum, inPoint, good)))), request(resource(scope(metric(sum, good, inPoint))))},
			"attribute": {request(resource(scope(metric(sum, inAttribute, good)))), request(resource(scope(metric(sum, good, inAttribute))))},
			"metric":    {request(resource(scope(badMetric, metric(sum, good)))), request(resource(scope(metric(sum, good), badMetric)))},
			"scope":     {request(resource(badScope, scope(metric(sum, good)))), request(resource(scope(metric(sum, good)), badScope))},
			"resource":  {request(badResource, resource(scope(metric(sum, good)))), request(resource(scope(metric(sum, good))), badResource)},
		} {
			for i, raw := range pair {
				t.Run(fmt.Sprintf("%s/%s/%d", sum[:len(sum)-1], name, i), func(t *testing.T) {
					s := otelStore(t)
					for range 2 {
						if ok, e := s.ImportEvent("claude", []byte(raw)); !ok || e != nil {
							t.Fatalf("valid sibling rejected: %v %v", ok, e)
						}
						if s, _ = OpenStore(filepath.Dir(s.path)); len(s.Usage()) != 1 || s.Usage()[0].Counts != (Counts{Input: 10}) {
							t.Fatalf("usage=%+v", s.Usage())
						}
					}
					// The rejected reading left no trace, so its corrected form still counts.
					if _, e := s.ImportEvent("claude", otelBatch(sum, bad)); e != nil || s.Usage()[0].Counts != (Counts{Input: 10, Output: 7}) {
						t.Fatalf("corrected point: %v %+v", e, s.Usage())
					}
				})
			}
		}
		for name, raw := range map[string]string{
			"only ambiguous points": request(resource(scope(metric(sum, inPoint, inAttribute)))),
			"repeated top field":    `{"resourceMetrics":[],` + request(resource(scope(metric(sum, good))))[1:],
		} {
			s := otelStore(t)
			if ok, e := s.ImportEvent("claude", []byte(raw)); ok || e == nil || len(s.Usage()) != 0 {
				t.Fatalf("%s accepted: %v %v %+v", name, ok, e, s.Usage())
			}
		}
	}
}

// upgradeStep is one reading of the seeded session after an upgrade; want is the row total.
type upgradeStep struct {
	start, at, value string // an empty start omits the field
	want             int64
}

// Every case starts from state written by the previous importer, see
// TestOTELUpgradeKeepsSavedSeries, and reopens the store before each step.
func TestOTELUpgradeEpochsAndEncodings(t *testing.T) {
	saved, e := os.ReadFile(filepath.Join("testdata", "claude-otel-state-before-normalization.json"))
	if e != nil {
		t.Fatal(e)
	}
	const later = `"4000000000000000000"` // 2096, after the fixture was saved
	long := func(width int, n string) string { return `"` + strings.Repeat("0", width-len(n)) + n + `"` }
	const long10, long40, long50 = `"0000000000000000000010"`, `"0000000000000000000040"`, `"0000000000000000000050"`
	for name, c := range map[string]struct {
		row   string
		steps []upgradeStep
	}{
		// A saved mark must not raise the mark of an epoch that is already being counted.
		"live mark keeps growth": {"numeric-2", []upgradeStep{{`"5"`, `"6"`, `"asInt":"3"`, 13}, {`5`, `"6"`, `"asInt":"3"`, 13}, {`"5"`, `"7"`, `"asInt":"8"`, 18}, {`5`, `8`, `"asDouble":12`, 22}}},
		"live mark, large":       {"large-2", []upgradeStep{{`5`, `6`, `"asDouble":3`, 1000003}, {`"5"`, `"6"`, `"asInt":"3"`, 1000003}, {`5`, `7`, `"asDouble":8`, 1000008}, {`"5"`, `"8"`, `"asInt":"1000012"`, 2000012}}},
		// The mark is not subtracted again for every epoch.
		"many numeric epochs": {"numeric-2", []upgradeStep{{`5`, `"6"`, `"asInt":3`, 13}, {`5`, `"7"`, `"asInt":12`, 22}, {`9`, `"10"`, `"asInt":7`, 29}, {`13`, `"14"`, `"asInt":10`, 39}}},
		"large, small first":  {"large-2", []upgradeStep{{`5`, `"6"`, `"asInt":999999`, 1999999}, {`9`, `"10"`, `"asInt":1500000`, 3499999}}},
		// Epochs that began after the last old save are certainly new, whatever their value.
		"later epoch, larger value": {"numeric-2", []upgradeStep{{later, later, `"asInt":12`, 22}, {`4000000000000000000`, later, `"asDouble":12`, 22}, {`1`, `"2"`, `"asInt":"10"`, 22}, {`"1"`, `3`, `"asInt":"15"`, 27}}},
		"later epoch, delta":        {"numeric-1", []upgradeStep{{later, later, `"asInt":10`, 20}, {`1`, `2`, `"asInt":"10"`, 20}}},
		// The saved reading comes back in other encodings, before or after a new epoch.
		"cumulative as string":     {"numeric-2", []upgradeStep{{`"1"`, `"2"`, `"asDouble":10`, 10}, {`1`, `2`, `"asInt":"10"`, 10}, {`"1"`, `"3"`, `"asInt":"15"`, 15}, {`1`, `"2"`, `"asInt":"10"`, 15}, {`"5"`, `"6"`, `"asInt":"10"`, 25}}},
		"cumulative after new one": {"numeric-2", []upgradeStep{{`"5"`, `"6"`, `"asInt":3`, 13}, {`"1"`, `"2"`, `"asInt":7`, 13}, {`"1"`, `2`, `"asInt":10`, 13}, {`1`, `"3"`, `"asInt":11`, 14}, {`"5"`, `"7"`, `"asInt":12`, 23}}},
		"cumulative, padded":       {"padded-2", []upgradeStep{{`"1"`, `"2"`, `"asInt":10`, 10}, {`1`, `3`, `"asDouble":15`, 15}, {`"01"`, `"2"`, `"asInt":10`, 15}, {`"5"`, `"6"`, `"asInt":12`, 27}}},
		"delta numeric time":       {"numeric-1", []upgradeStep{{`1`, `2`, `"asDouble":10`, 10}, {`"1"`, `"2"`, `"asInt":10`, 10}, {`2`, `3`, `"asDouble":5`, 15}, {`"2"`, `"3"`, `"asInt":5`, 15}}},
		"delta as string":          {"numeric-1", []upgradeStep{{`"1"`, `"2"`, `"asInt":10`, 10}, {`"2"`, `"3"`, `"asInt":5`, 15}, {`1`, `"02"`, `"asInt":10`, 15}}},
		"delta, padded":            {"padded-1", []upgradeStep{{`1`, `2`, `"asDouble":10`, 10}, {`"01"`, `"02"`, `"asInt":10`, 10}, {`"2"`, `"3"`, `"asInt":5`, 15}}},
		"canonical":                {"canonical-2", []upgradeStep{{`1`, `2`, `"asDouble":10`, 10}, {`5`, `6`, `"asDouble":12`, 22}, {`"1"`, `"3"`, `"asInt":15`, 27}}},
		"canonical delta":          {"canonical-1", []upgradeStep{{`1`, `2`, `"asDouble":10`, 10}, {`2`, `3`, `"asDouble":5`, 15}}},
		// A delta without a start time is still recognized by its time, in any form.
		"delta, null start":        {"absent-1", []upgradeStep{{`null`, `"00040"`, `"asInt":"10"`, 10}, {`null`, `40`, `"asInt":"10"`, 10}, {``, `"40"`, `"asDouble":10`, 10}, {`null`, `50`, `"asInt":5`, 15}, {``, `"00050"`, `"asInt":5`, 15}}},
		"delta, no start":          {"absent-1", []upgradeStep{{``, `40`, `"asDouble":10`, 10}, {``, `"00040"`, `"asInt":10`, 10}, {``, `"41"`, `"asInt":10`, 20}}},
		"cumulative, no start":     {"absent-2", []upgradeStep{{``, `40`, `"asInt":10`, 10}, {`null`, `"00041"`, `"asInt":15`, 15}, {``, `"00040"`, `"asInt":10`, 15}}},
		"delta, no start, long at": {"absentlong-1", []upgradeStep{{``, long40, `"asInt":10`, 10}, {`null`, `40`, `"asInt":10`, 10}, {`null`, long50, `"asInt":5`, 15}, {``, `"50"`, `"asInt":5`, 15}}},
		// Zero padding may exceed the digits of a uint64. Once the original text is seen again, the
		// normalized form is remembered across a restart.
		"long start":               {"long-2", []upgradeStep{{long10, `"40"`, `"asInt":"10"`, 10}, {`10`, `40`, `"asDouble":10`, 10}, {`"10"`, `"41"`, `"asInt":15`, 15}, {long10, `"42"`, `"asInt":18`, 18}, {`50`, `51`, `"asInt":12`, 30}}},
		"long start, growth first": {"long-2", []upgradeStep{{long10, `"41"`, `"asInt":15`, 15}, {`"010"`, `"40"`, `"asInt":10`, 15}, {`5`, `6`, `"asInt":3`, 18}}},
		"long start, delta":        {"long-1", []upgradeStep{{long10, `"40"`, `"asInt":"10"`, 10}, {`10`, `40`, `"asDouble":10`, 10}, {`"10"`, `"41"`, `"asInt":5`, 15}, {long10, `41`, `"asInt":5`, 15}, {long50, `"60"`, `"asInt":7`, 22}, {`50`, `60`, `"asInt":7`, 22}}},
		"long event, delta":        {"longevent-1", []upgradeStep{{`10`, long40, `"asInt":"10"`, 10}, {`"10"`, `40`, `"asInt":10`, 10}, {`10`, `"0050"`, `"asInt":5`, 15}, {`10`, long50, `"asInt":5`, 15}}},
		"long start and event":     {"longboth-1", []upgradeStep{{long10, long40, `"asInt":10`, 10}, {`10`, `40`, `"asInt":10`, 10}, {long10, long50, `"asInt":5`, 15}}},
		// Once long padding was seen, other saved readings written with it are found too,
		// whichever comes first. Other epochs and new readings still count.
		"growth before old delta": {"long-1", []upgradeStep{{long10, `"41"`, `"asInt":5`, 15}, {`10`, `40`, `"asDouble":10`, 15}, {long10, `"40"`, `"asInt":"10"`, 15}, {`"10"`, `41`, `"asInt":5`, 15}, {`50`, `40`, `"asInt":3`, 18}}},
		"old delta before growth": {"long-1", []upgradeStep{{long10, `"40"`, `"asInt":"10"`, 10}, {long10, `"41"`, `"asInt":5`, 15}, {`10`, `40`, `"asDouble":10`, 15}}},
		"two old deltas, second":  {"pair-1", []upgradeStep{{long10, `"41"`, `"asInt":5`, 15}, {`10`, `40`, `"asDouble":10`, 15}, {`10`, `42`, `"asInt":2`, 17}, {long10, `"40"`, `"asInt":10`, 17}}},
		"two old deltas, first":   {"pair-1", []upgradeStep{{long10, `"40"`, `"asInt":10`, 15}, {`10`, `41`, `"asDouble":5`, 15}, {`11`, `41`, `"asInt":5`, 20}}},
		// Delta exporters move the start with every reading, and may pad both times.
		"old delta chain":     {"chain-1", []upgradeStep{{long(22, "30"), long(24, "40"), `"asInt":7`, 22}, {`10`, `20`, `"asDouble":10`, 22}, {`"20"`, `"30"`, `"asInt":5`, 22}, {`30`, `40`, `"asInt":7`, 22}, {`40`, `50`, `"asInt":1`, 23}}},
		"several long widths": {"widths-1", []upgradeStep{{long(83, "50"), `"60"`, `"asInt":1`, 16}, {long(22, "60"), `"70"`, `"asInt":1`, 17}, {`10`, `40`, `"asInt":10`, 17}, {`10`, `41`, `"asInt":5`, 17}}},
		"another cumulative":  {"long-2", []upgradeStep{{long(22, "50"), `"60"`, `"asInt":3`, 13}, {`10`, `40`, `"asInt":10`, 13}, {`10`, `41`, `"asInt":12`, 15}, {`50`, `61`, `"asInt":4`, 16}}},
		// Known limit: the old key is a hash, so padding beyond uint64 width that is never
		// sent again cannot be found from the normalized form. It counts once more, once.
		"lost long start":        {"long-2", []upgradeStep{{`10`, `40`, `"asInt":10`, 20}, {long10, `"40"`, `"asInt":10`, 20}, {`"10"`, `41`, `"asInt":15`, 25}}},
		"lost long start, delta": {"long-1", []upgradeStep{{`10`, `40`, `"asInt":10`, 20}, {long10, `"40"`, `"asInt":10`, 20}, {`10`, `41`, `"asInt":5`, 25}}},
		// Known limit: among times before the save, an unseen epoch that starts at or above
		// the mark looks like growth of the saved one. The mark is withheld once, not again.
		"ambiguous growth": {"large-2", []upgradeStep{{`5`, `"6"`, `"asInt":1500000`, 1500000}, {`9`, `"10"`, `"asInt":999999`, 2499999}, {`13`, `"14"`, `"asInt":2000000`, 4499999}, {`1`, `"2"`, `"asInt":1000000`, 5499999}}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := privateDir(t)
			if e := os.WriteFile(filepath.Join(dir, "state.json"), saved, 0600); e != nil {
				t.Fatal(e)
			}
			sum := cumulativeSum
			if strings.HasSuffix(c.row, "-1") {
				sum = deltaSum
			}
			bad := output(otelPoint(`"2"`, `"asInt":"7","asInt":"8"`))
			for i, step := range c.steps {
				start := ""
				if step.start != "" {
					start = `"startTimeUnixNano":` + step.start + `,`
				}
				p := strings.Replace(otelPoint(step.at, step.value), `"startTimeUnixNano":"1",`, start, 1)
				p = strings.NewReplacer(`"stringValue":"s"`, `"stringValue":"`+c.row+`"`, `"stringValue":"m"`, `"stringValue":"`+c.row+`"`).Replace(p)
				// Twice in one export next to an ambiguous point, then once more after reopening.
				for _, raw := range [][]byte{otelBatch(sum, p, bad, p), otelBatch(sum, p)} {
					s, e := OpenStore(dir)
					if e != nil {
						t.Fatal(e)
					}
					if ok, e := s.ImportEvent("claude", raw); !ok || e != nil {
						t.Fatal(ok, e)
					}
					for _, r := range s.Usage() {
						if r.Model == c.row && r.Counts != (Counts{Input: step.want}) {
							t.Fatalf("step %d %+v: %+v", i, step, r.Counts)
						}
						if r.Model == "m" {
							t.Fatal("ambiguous point counted")
						}
					}
				}
			}
		})
	}
}

// Without saved OTEL usage there is nothing to attribute, even when a client omits start.
func TestOTELFreshStoreAttributesNothing(t *testing.T) {
	s := otelStore(t)
	for i, start := range []string{`null`, `"1"`, `5`} {
		p := strings.Replace(otelPoint(`"9"`, `"asInt":10`), `"startTimeUnixNano":"1"`, `"startTimeUnixNano":`+start, 1)
		if _, e := s.ImportEvent("claude", otelBatch(cumulativeSum, p)); e != nil {
			t.Fatal(e)
		}
		if s, _ = OpenStore(filepath.Dir(s.path)); otelInput(s) != int64(10*(i+1)) {
			t.Fatalf("start %s: input=%d", start, otelInput(s))
		}
	}
}

// A failed save must report an error and leave nothing behind that hides a retry.
func TestOTELUpgradeDeltaSaveFailure(t *testing.T) {
	saved, e := os.ReadFile(filepath.Join("testdata", "claude-otel-state-before-normalization.json"))
	if e != nil {
		t.Fatal(e)
	}
	for row, c := range map[string]struct{ sent, normalized, at string }{
		"long-1":   {"0000000000000000000010", "10", "40"}, // fails when the padding is saved
		"padded-1": {"01", "1", "2"},                       // fails when the match is saved
	} {
		dir := privateDir(t)
		if e := os.WriteFile(filepath.Join(dir, "state.json"), saved, 0600); e != nil {
			t.Fatal(e)
		}
		s, e := OpenStore(dir)
		if e != nil {
			t.Fatal(e)
		}
		replay := func(start string) []byte {
			p := strings.Replace(otelPoint(`"`+c.at+`"`, `"asInt":10`), `"startTimeUnixNano":"1"`, `"startTimeUnixNano":"`+start+`"`, 1)
			return otelBatch(deltaSum, strings.NewReplacer(`"stringValue":"s"`, `"stringValue":"`+row+`"`, `"stringValue":"m"`, `"stringValue":"`+row+`"`).Replace(p))
		}
		path := s.path
		s.path = filepath.Join(dir, "missing", "state.json")
		for range 2 {
			if _, e := s.ImportEvent("claude", replay(c.sent)); e == nil {
				t.Fatal("unsaved match reported as success")
			}
		}
		s.path = path
		for _, start := range []string{c.sent, c.normalized} {
			if _, e := s.ImportEvent("claude", replay(start)); e != nil {
				t.Fatal(e)
			}
			if s, e = OpenStore(dir); e != nil {
				t.Fatal(e)
			}
			for _, r := range s.Usage() {
				if r.Model == row && r.Counts.Input != 10 {
					t.Fatalf("%s, start %s: input=%d", row, start, r.Counts.Input)
				}
			}
		}
	}
}

// The padding learned from new usage is saved before the usage or not at all: a failed save changes
// nothing, and the retry counts the usage once and still finds the older reading.
func TestOTELUpgradeGrowthSaveFailure(t *testing.T) {
	saved, e := os.ReadFile(filepath.Join("testdata", "claude-otel-state-before-normalization.json"))
	if e != nil {
		t.Fatal(e)
	}
	for _, reopen := range []bool{false, true} {
		dir := privateDir(t)
		path := filepath.Join(dir, "state.json")
		if e := os.WriteFile(path, saved, 0600); e != nil {
			t.Fatal(e)
		}
		s, e := OpenStore(dir)
		if e != nil {
			t.Fatal(e)
		}
		reading := func(start, at, value string) []byte {
			p := strings.Replace(otelPoint(at, value), `"startTimeUnixNano":"1"`, `"startTimeUnixNano":`+start, 1)
			return otelBatch(deltaSum, strings.NewReplacer(`"stringValue":"s"`, `"stringValue":"pair-1"`, `"stringValue":"m"`, `"stringValue":"pair-1"`).Replace(p))
		}
		total := func() (n int64) {
			for _, r := range s.Usage() {
				if r.Model == "pair-1" {
					n += r.Counts.Input
				}
			}
			return n
		}
		growth := reading(`"0000000000000000000010"`, `"42"`, `"asInt":2`)
		for range 2 {
			s.path = filepath.Join(dir, "missing", "state.json")
			if _, e := s.ImportEvent("claude", growth); e == nil {
				t.Fatal("unsaved usage reported as success")
			}
			s.path = path
			if raw, e := os.ReadFile(path); e != nil || string(raw) != string(saved) || total() != 15 {
				t.Fatal("failed save left a trace", e, total())
			}
			if reopen {
				if s, e = OpenStore(dir); e != nil {
					t.Fatal(e)
				}
			}
		}
		for i, raw := range [][]byte{growth, reading(`10`, `40`, `"asDouble":10`), reading(`10`, `41`, `"asDouble":5`), growth} {
			if _, e := s.ImportEvent("claude", raw); e != nil {
				t.Fatal(e)
			}
			if s, e = OpenStore(dir); e != nil {
				t.Fatal(e)
			}
			if total() != 17 {
				t.Fatalf("reopen %v, step %d: input=%d", reopen, i, total())
			}
		}
	}
}

// upgradePoint is a reading of a seeded session; row names both the session and the model.
type upgradePoint struct {
	row, start, at string
	n              int64
}

func padded(width int, n string) string {
	return `"` + strings.Repeat("0", width-len(n)) + n + `"`
}
func upgradeBatch(points ...upgradePoint) []byte {
	sum, sent := deltaSum, []string{}
	for _, p := range points {
		if strings.HasSuffix(p.row, "-2") {
			sum = cumulativeSum
		}
		raw := strings.Replace(otelPoint(p.at, fmt.Sprintf(`"asInt":%d`, p.n)), `"startTimeUnixNano":"1"`, `"startTimeUnixNano":`+p.start, 1)
		sent = append(sent, strings.NewReplacer(`"stringValue":"s"`, `"stringValue":"`+p.row+`"`, `"stringValue":"m"`, `"stringValue":"`+p.row+`"`).Replace(raw))
	}
	return otelBatch(sum, sent...)
}
func upgradeStore(t *testing.T) *Store {
	t.Helper()
	saved, e := os.ReadFile(filepath.Join("testdata", "claude-otel-state-before-normalization.json"))
	if e != nil {
		t.Fatal(e)
	}
	dir := privateDir(t)
	if e := os.WriteFile(filepath.Join(dir, "state.json"), saved, 0600); e != nil {
		t.Fatal(e)
	}
	return reopened(t, &Store{path: filepath.Join(dir, "state.json")})
}
func reopened(t *testing.T, s *Store) *Store {
	t.Helper()
	s, e := OpenStore(filepath.Dir(s.path))
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func rowInput(s *Store, row string) int64 {
	for _, r := range s.Usage() {
		if r.Model == row {
			return r.Counts.Input
		}
	}
	return 0
}
func permutations(n int) [][]int {
	if n == 0 {
		return [][]int{{}}
	}
	all := [][]int{}
	for _, p := range permutations(n - 1) {
		for i := 0; i <= len(p); i++ {
			all = append(all, slices.Insert(slices.Clone(p), i, n-1))
		}
	}
	return all
}

// The order of points in one export must not matter: what a later point tells about the
// original form of the times is used for an earlier one. Delta and cumulative rows.
func TestOTELUpgradeExportOrder(t *testing.T) {
	for name, c := range map[string]struct {
		points []upgradePoint
		want   map[string]int64
	}{
		"one old event":         {[]upgradePoint{{"long-1", `10`, `40`, 10}, {"long-1", padded(22, "10"), `"40"`, 10}}, map[string]int64{"long-1": 10}},
		"old event and growth":  {[]upgradePoint{{"long-1", `10`, `40`, 10}, {"long-1", padded(22, "10"), `"41"`, 5}}, map[string]int64{"long-1": 15}},
		"long event":            {[]upgradePoint{{"longevent-1", `10`, `40`, 10}, {"longevent-1", `10`, padded(22, "41"), 5}, {"longevent-1", `"10"`, `41`, 5}}, map[string]int64{"longevent-1": 15}},
		"long start and event":  {[]upgradePoint{{"longboth-1", `10`, `40`, 10}, {"longboth-1", padded(22, "40"), `"41"`, 5}, {"longboth-1", `"41"`, `42`, 2}}, map[string]int64{"longboth-1": 17}},
		"width split over rows": {[]upgradePoint{{"chain-1", `10`, `20`, 10}, {"new-1", padded(22, "50"), `"60"`, 1}, {"new-1", `60`, padded(24, "70"), 1}, {"chain-1", `20`, `30`, 5}}, map[string]int64{"chain-1": 15, "new-1": 2}},
		"two old, widths 22+83": {[]upgradePoint{{"widths-1", `10`, `40`, 10}, {"widths-1", `10`, `41`, 5}, {"widths-1", padded(22, "41"), `"42"`, 1}, {"widths-1", padded(83, "42"), `"43"`, 1}}, map[string]int64{"widths-1": 17}},
		"two old, width 84":     {[]upgradePoint{{"wide-1", `10`, `40`, 10}, {"wide-1", padded(84, "10"), `"41"`, 5}, {"wide-1", `41`, `42`, 2}}, map[string]int64{"wide-1": 17}},
		"widths 5000 and 300":   {[]upgradePoint{{"huge-1", `10`, `40`, 10}, {"huge-1", padded(5000, "40"), padded(300, "41"), 5}}, map[string]int64{"huge-1": 15}},
		"cumulative":            {[]upgradePoint{{"wide-2", `10`, `40`, 10}, {"wide-2", padded(84, "10"), `"41"`, 15}, {"long-2", `10`, `40`, 10}, {"new-2", padded(22, "50"), `60`, 3}}, map[string]int64{"wide-2": 15, "long-2": 10, "new-2": 3}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			check := func(s *Store, when string) {
				t.Helper()
				for row, want := range c.want {
					if got := rowInput(s, row); got != want {
						t.Errorf("%s, %s: input=%d, want %d", when, row, got, want)
					}
				}
			}
			for _, order := range permutations(len(c.points)) {
				points := []upgradePoint{}
				for _, i := range order {
					points = append(points, c.points[i])
				}
				s := upgradeStore(t)
				for _, when := range []string{"first", "again"} {
					if _, e := s.ImportEvent("claude", upgradeBatch(points...)); e != nil {
						t.Fatal(e)
					}
					s = reopened(t, s)
					check(s, fmt.Sprint(order, " ", when))
				}
				if t.Failed() {
					return
				}
			}
		})
	}
}

// A width of any size that was seen is still known after a restart.
func TestOTELUpgradeWidthsSurviveRestart(t *testing.T) {
	s := upgradeStore(t)
	for i, step := range []struct {
		upgradePoint
		want int64
	}{
		{upgradePoint{"wide-1", padded(84, "41"), `"42"`, 2}, 17}, {upgradePoint{"wide-1", `10`, `40`, 10}, 17}, {upgradePoint{"wide-1", `10`, `41`, 5}, 17},
		{upgradePoint{"huge-1", padded(5000, "40"), padded(300, "41"), 5}, 15}, {upgradePoint{"huge-1", `10`, `40`, 10}, 15},
		{upgradePoint{"long-1", padded(22, "40"), `"41"`, 5}, 15}, {upgradePoint{"long-1", `10`, `40`, 10}, 15}, {upgradePoint{"long-1", `11`, `40`, 1}, 16},
	} {
		if _, e := s.ImportEvent("claude", upgradeBatch(step.upgradePoint)); e != nil {
			t.Fatal(e)
		}
		if s = reopened(t, s); rowInput(s, step.row) != step.want {
			t.Fatalf("step %d %.40v: input=%d, want %d", i, step, rowInput(s, step.row), step.want)
		}
	}
}

// Rejected points are not a source of knowledge, and a failed save happens before any
// point of the export is counted.
func TestOTELUpgradeExportSaveFailure(t *testing.T) {
	s := upgradeStore(t)
	path := s.path
	saved, _ := os.ReadFile(path)
	raw := upgradeBatch(upgradePoint{"new-1", `10`, `40`, 3}, upgradePoint{"long-1", `10`, `40`, 10}, upgradePoint{"long-1", padded(22, "10"), `"41"`, 5}, upgradePoint{"wide-1", padded(84, "10"), `"41"`, 5})
	for range 2 {
		s.path = filepath.Join(filepath.Dir(path), "missing", "state.json")
		if ok, e := s.ImportEvent("claude", raw); ok || e == nil {
			t.Fatal("unsaved usage reported as success", ok, e)
		}
		s.path = path
		if now, _ := os.ReadFile(path); string(now) != string(saved) || rowInput(s, "new-1") != 0 || rowInput(s, "long-1") != 10 || rowInput(s, "wide-1") != 15 {
			t.Fatal("failed save left a trace")
		}
	}
	for range 2 {
		if _, e := s.ImportEvent("claude", raw); e != nil {
			t.Fatal(e)
		}
		if s = reopened(t, s); rowInput(s, "new-1") != 3 || rowInput(s, "long-1") != 15 || rowInput(s, "wide-1") != 15 {
			t.Fatalf("after retry: %+v", s.Usage())
		}
	}

	s = upgradeStore(t)
	bad := strings.Replace(string(upgradeBatch(upgradePoint{"long-1", padded(22, "10"), `"41"`, 5})), `"asInt":5`, `"asInt":-5`, 1)
	if ok, e := s.ImportEvent("claude", []byte(bad)); ok || e == nil {
		t.Fatal("invalid point accepted")
	}
	if now, _ := os.ReadFile(s.path); string(now) != string(saved) {
		t.Fatal("invalid point changed the state")
	}
}

// The search is bounded. When a width does not fit, readings from before the upgrade that
// are not recognized are refused with an error rather than counted twice; everything else
// goes on, in the same export too.
func TestOTELUpgradeWidthLimit(t *testing.T) {
	const later, latest = `4000000000000000000`, `4000000000000000001` // 2096
	many := func() []upgradePoint {
		points := []upgradePoint{}
		for w := 100; w < 170; w++ {
			points = append(points, upgradePoint{"new-1", later, padded(w, fmt.Sprint(4000000000000000000+w)), 1})
		}
		return points
	}
	for name, c := range map[string]struct {
		first []upgradePoint
		n     int64
	}{
		"one long width": {[]upgradePoint{{"new-1", later, padded(20000, latest), 1}}, 1},
		"many widths":    {many(), 70},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := upgradeStore(t)
			path := s.path
			saved, _ := os.ReadFile(path)
			for range 2 {
				s.path = filepath.Join(filepath.Dir(path), "missing", "state.json")
				if ok, e := s.ImportEvent("claude", upgradeBatch(c.first...)); ok || e == nil {
					t.Fatal("unsaved limit reported as success", ok, e)
				}
				s.path = path
				if now, _ := os.ReadFile(path); string(now) != string(saved) || rowInput(s, "new-1") != 0 {
					t.Fatal("failed save left a trace")
				}
			}
			for range 2 {
				if _, e := s.ImportEvent("claude", upgradeBatch(c.first...)); e != nil {
					t.Fatal(e)
				}
				if s = reopened(t, s); rowInput(s, "new-1") != c.n {
					t.Fatalf("new usage: %d, want %d", rowInput(s, "new-1"), c.n)
				}
			}
			for range 2 { // unrecognized, next to new usage
				ok, e := s.ImportEvent("claude", upgradeBatch(upgradePoint{"beyond-1", `10`, `40`, 10}, upgradePoint{"next-1", later, latest, 4}))
				if !ok || e == nil {
					t.Fatal("refusal not reported", ok, e)
				}
				if s = reopened(t, s); rowInput(s, "beyond-1") != 10 || rowInput(s, "next-1") != 4 {
					t.Fatalf("after refusal: %+v", s.Usage())
				}
			}
			if _, e := s.ImportEvent("claude", upgradeBatch(upgradePoint{"beyond-2", `10`, `41`, 15})); e == nil {
				t.Fatal("cumulative refusal not reported")
			}
			for _, p := range []upgradePoint{ // recognized as sent, or canonical all along
				{"beyond-1", padded(20000, "10"), `"40"`, 10}, {"beyond-1", `10`, `40`, 10}, {"canonical-1", `1`, `2`, 10},
				{"beyond-2", padded(20000, "10"), `"40"`, 10}, {"beyond-2", `10`, `40`, 10}, {"canonical-2", `1`, `2`, 10},
			} {
				if _, e := s.ImportEvent("claude", upgradeBatch(p)); e != nil {
					t.Fatalf("%.30v: %v", p, e)
				}
				if s = reopened(t, s); rowInput(s, p.row) != 10 {
					t.Fatalf("%.30v: input=%d", p, rowInput(s, p.row))
				}
			}
			if _, e := s.ImportEvent("claude", upgradeBatch(upgradePoint{"beyond-2", `10`, `41`, 15})); e != nil || rowInput(s, "beyond-2") != 15 {
				t.Fatal("growth of a recognized series", e, rowInput(s, "beyond-2"))
			}
		})
	}
}
