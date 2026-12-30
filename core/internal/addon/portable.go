package addon

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
)

// toPortable turns a Claude or Codex event into the Agent Plugins 1.1.0 input. Only
// fields of the standard are passed; nil means the event does not apply.
func toPortable(event string, raw []byte) []byte {
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return nil
	}
	out := map[string]any{"hook_event_name": event}
	for _, k := range []string{"session_id", "cwd"} {
		out[k], _ = in[k].(string)
	}
	switch event {
	case "SessionStart":
		// The standard starts a session once; resume and compaction are not a start.
		if source, _ := in["source"].(string); source == "resume" || source == "compact" {
			return nil
		}
	case "UserPromptSubmit":
		out["prompt"], _ = in["prompt"].(string)
	case "PreToolUse", "PostToolUse":
		name, _ := in["tool_name"].(string)
		out["tool_name"], out["tool_input"] = name, in["tool_input"]
		out["tool_use_id"], _ = in["tool_use_id"].(string)
		profile := toolProfile(name, in["tool_input"])
		if event == "PostToolUse" {
			out["tool_result"] = in["tool_response"]
			// ponytail: agents do not report exit codes or MCP results in the shape the
			// profiles require, and the standard says to omit a profile then.
			profile = nil
		}
		if profile != nil {
			out["tool_profile"] = profile
		}
	case "Stop":
		active, _ := in["stop_hook_active"].(bool)
		out["continuation_active"] = active
	default:
		return nil
	}
	raw, _ = json.Marshal(out)
	return raw
}

func toolProfile(name string, raw any) map[string]any {
	input, _ := raw.(map[string]any)
	field := func(k string) string { v, _ := input[k].(string); return v }
	profile := func(name string, input map[string]any) map[string]any {
		return map[string]any{"name": name, "input": input}
	}
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		if _, tool, ok := strings.Cut(rest, "__"); ok {
			if input == nil {
				input = map[string]any{}
			}
			return profile("mcp", map[string]any{"name": tool, "arguments": input})
		}
		return nil
	}
	path := field("file_path")
	switch {
	case name == "Bash" && field("command") != "":
		return profile("shell", map[string]any{"command": field("command")})
	case name == "Read" && filepath.IsAbs(path):
		return profile("file.read", map[string]any{"path": path})
	case (name == "Edit" || name == "Write") && filepath.IsAbs(path):
		return profile("file.modify", map[string]any{"operations": []any{map[string]any{"kind": strings.ToLower(name), "path": path}}})
	case name == "WebFetch" && field("url") != "":
		return profile("web.fetch", map[string]any{"url": field("url")})
	case name == "WebSearch" && field("query") != "":
		return profile("web.search", map[string]any{"queries": []string{field("query")}})
	}
	return nil
}

// fromPortable checks a portable answer strictly and turns it into the shape that
// both agents share.
func fromPortable(event string, raw []byte) ([]byte, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	invalid := errors.New("ответ не соответствует Agent Plugins 1.1.0")
	var out map[string]json.RawMessage
	if json.Unmarshal(raw, &out) != nil {
		return nil, invalid
	}
	context, decision, reason := text(out["additional_context"]), text(out["decision"]), text(out["reason"])
	specific := map[string]any{"hookEventName": event}
	answer := map[string]any{"hookSpecificOutput": specific}
	switch {
	case context != "" && len(out) == 1 && event != "PreToolUse" && event != "Stop":
		specific["additionalContext"] = context
	case event == "UserPromptSubmit" && decision == "deny" && reason != "" && len(out) == 2,
		event == "Stop" && decision == "continue" && reason != "" && len(out) == 2:
		answer = map[string]any{"decision": "block", "reason": reason}
	case event == "PreToolUse" && decision == "deny" && reason != "" && len(out) == 2:
		specific["permissionDecision"], specific["permissionDecisionReason"] = "deny", reason
	case event == "PreToolUse" && decision == "allow" && len(out) == 1:
		specific["permissionDecision"] = "allow"
	default:
		return nil, invalid
	}
	return json.Marshal(answer)
}
