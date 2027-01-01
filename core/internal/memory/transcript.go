package memory

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"agentproxy.dev/core/internal/secrets"
)

const (
	maxLine         = 1 << 20 // longer lines hold tool output or images
	maxMessage      = 6000    // characters
	maxStart        = 12_000  // the task is usually set at the start
	maxConversation = 60_000
)

type message struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

var errTranscript = errors.New("журнал сессии не разобран: его формат мог измениться")

// readTranscript returns the messages after the offset, without tools and system
// text and with secrets masked, and the size of the file. A journal may take more
// than 100 MB, so only the kept messages stay in memory.
func readTranscript(ctx context.Context, path, agent string, from int64) ([]message, int64, error) {
	unavailable := errors.New("журнал сессии недоступен")
	if !filepath.IsAbs(path) || filepath.Ext(path) != ".jsonl" {
		return nil, 0, unavailable
	}
	info, e := os.Stat(path) // before opening: a pipe would block
	if e != nil || !info.Mode().IsRegular() {
		return nil, 0, unavailable
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, 0, unavailable
	}
	defer f.Close()
	size := info.Size()
	if from > size {
		from = 0 // the file was written anew
	}
	if _, e = f.Seek(from, io.SeekStart); e != nil {
		return nil, 0, unavailable
	}
	var start, end []message
	startSize, endSize := 0, 0
	r := bufio.NewReaderSize(io.LimitReader(f, size-from), 64<<10)
	for {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		line, e := readLine(r)
		for _, m := range parseLine(agent, line) {
			// Whole tokens are masked first: half of a token would not be recognized.
			m.Text = clip(secrets.Mask(clip(m.Text, 4*maxMessage)), maxMessage)
			n := len([]rune(m.Text))
			if len(end) == 0 && startSize+n <= maxStart {
				start, startSize = append(start, m), startSize+n
				continue
			}
			end, endSize = append(end, m), endSize+n
			for endSize > maxConversation-maxStart {
				endSize -= len([]rune(end[0].Text))
				end = end[1:]
			}
		}
		if e == io.EOF {
			return append(start, end...), size, nil
		}
		if e != nil {
			return nil, 0, unavailable
		}
	}
}

// readLine returns nil for a line that is too long.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	long := false
	for {
		part, e := r.ReadSlice('\n')
		if long = long || len(line)+len(part) > maxLine; long {
			line = nil
		} else {
			line = append(line, part...)
		}
		if e != bufio.ErrBufferFull {
			return line, e
		}
	}
}

// parseLine knows the journals of Claude Code 2.1 and Codex 0.180. Neither format is
// promised to stay, so anything unknown is skipped.
func parseLine(agent string, line []byte) []message {
	if !bytes.Contains(line, []byte(`"message"`)) {
		return nil
	}
	type content struct {
		Role    string          `json:"role"`
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}
	var in struct {
		Type      string  `json:"type"`
		Meta      bool    `json:"isMeta"`
		Sidechain bool    `json:"isSidechain"`
		Compact   bool    `json:"isCompactSummary"`
		Failed    bool    `json:"isApiErrorMessage"`
		Message   content `json:"message"`
		Payload   content `json:"payload"`
	}
	if json.Unmarshal(line, &in) != nil {
		return nil
	}
	c := in.Payload
	if agent == "claude" {
		c = in.Message
		if in.Meta || in.Sidechain || in.Compact || in.Failed || in.Type != c.Role {
			return nil
		}
	} else if in.Type != "response_item" || c.Type != "message" {
		return nil
	}
	if c.Role != "user" && c.Role != "assistant" {
		return nil
	}
	var blocks []struct{ Type, Text string }
	var plain string
	if json.Unmarshal(c.Content, &plain) == nil {
		blocks = append(blocks, struct{ Type, Text string }{"text", plain})
	} else if json.Unmarshal(c.Content, &blocks) != nil {
		return nil
	}
	var out []message
	for _, b := range blocks {
		switch b.Type {
		case "tool_result":
			return nil // the text next to it comes from hooks and tools
		case "text", "input_text", "output_text":
			text := visible(reminder.ReplaceAllString(b.Text, ""), true)
			if text != "" && (c.Role == "assistant" || !inserted(text)) {
				out = append(out, message{c.Role, text})
			}
		}
	}
	return out
}

var (
	reminder = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)
	opening  = regexp.MustCompile(`^<([A-Za-z][\w-]*)[^>]*>`)
)

// inserted recognizes what the program adds in the name of the user: commands, their
// output, notifications, descriptions of the environment.
func inserted(text string) bool {
	if strings.HasPrefix(text, "# AGENTS.md instructions") || strings.HasPrefix(text, "[Request interrupted") {
		return true
	}
	tag := opening.FindStringSubmatch(text)
	return tag != nil && (strings.HasSuffix(text, "</"+tag[1]+">") || strings.HasPrefix(tag[1], "command-") || strings.HasPrefix(tag[1], "local-command-"))
}
