package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// tailSize is how much of a transcript is read first, from its end. Transcripts can be large and are read at every
// poll.
const tailSize = 1 << 20

// questionPattern matches the line a worker's question starts with, also as a heading or in bold.
var questionPattern = regexp.MustCompile(`(?m)^[ \t#*_]*QUESTION:[ \t*_]*`)

// message is the last thing a session wrote. The zero message is a session that wrote nothing yet.
type message struct {
	// Time is when the message was written.
	Time time.Time
	// Text holds the text blocks of the message, without its tool calls.
	Text string
	// Tool is the last tool call of the message, the zero value when it has none.
	Tool toolCall
}

// toolCall is a tool call of a session.
type toolCall struct {
	Name  string
	Input json.RawMessage
}

// isQuestion reports whether the message asks the user something in the way workfiles.Contract demands.
func (m *message) isQuestion() bool {
	return questionPattern.MatchString(m.Text)
}

// question returns what the message asks: everything after the marker.
func (m *message) question() string {
	at := questionPattern.FindStringIndex(m.Text)
	if at == nil {
		return ""
	}

	return strings.TrimSpace(m.Text[at[1]:])
}

// lastMessage returns the last message of the session, ignoring those of its subagents. A missing transcript gives
// the zero message.
func (r *Runtime) lastMessage(sessionID string) (message, error) {
	if sessionID == "" {
		return message{}, nil
	}

	paths, err := filepath.Glob(filepath.Join(r.configDir, "projects", "*", sessionID+".jsonl"))
	if err != nil {
		return message{}, fmt.Errorf("failed to find the transcript of session %s: %w", sessionID, err)
	}

	if len(paths) == 0 {
		return message{}, nil
	}

	m, err := readLastMessage(paths[0], tailSize)
	if err != nil {
		return message{}, fmt.Errorf("failed to read the transcript of session %s: %w", sessionID, err)
	}

	return m, nil
}

// readLastMessage returns the last message in the transcript at path. It looks at the last window bytes first and at
// ever more of the file until it finds one or reaches the start.
func readLastMessage(path string, window int64) (message, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return message{}, nil
	}

	if err != nil {
		return message{}, fmt.Errorf("failed to open the transcript: %w", err)
	}

	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return message{}, fmt.Errorf("failed to read the size of the transcript: %w", err)
	}

	for size := info.Size(); ; window *= 4 {
		start := max(0, size-window)

		tail, err := io.ReadAll(io.NewSectionReader(f, start, size-start))
		if err != nil {
			return message{}, fmt.Errorf("failed to read the end of the transcript: %w", err)
		}

		if m, ok := lastMessageIn(tail); ok || start == 0 {
			return m, nil
		}
	}
}

// lastMessageIn returns the last message in the lines of data. Lines that are not JSON, such as a first line that was
// cut or a last one still being written, are skipped.
func lastMessageIn(data []byte) (message, bool) {
	for len(data) > 0 {
		var line []byte

		if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
			data, line = data[:i], data[i+1:]
		} else {
			data, line = nil, data
		}

		if m, ok := parseMessage(line); ok {
			return m, true
		}
	}

	return message{}, false
}

// parseMessage returns the message in one line of a transcript, or false when the line is something else.
func parseMessage(line []byte) (message, bool) {
	// Most lines are of other types, and decoding them all would be slow.
	if !bytes.Contains(line, []byte(`"assistant"`)) {
		return message{}, false
	}

	var entry struct {
		Timestamp time.Time `json:"timestamp"`
		Type      string    `json:"type"`
		Message   struct {
			Content []struct {
				Type  string          `json:"type"`
				Text  string          `json:"text"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content"`
		} `json:"message"`
		IsSidechain bool `json:"isSidechain"`
	}

	if err := json.Unmarshal(line, &entry); err != nil || entry.Type != "assistant" || entry.IsSidechain {
		return message{}, false
	}

	var (
		texts []string
		tool  toolCall
	)

	for _, block := range entry.Message.Content {
		switch block.Type {
		case "text":
			texts = append(texts, block.Text)
		case "tool_use":
			tool = toolCall{Name: block.Name, Input: block.Input}
		}
	}

	return message{Time: entry.Timestamp, Text: strings.Join(texts, "\n"), Tool: tool}, true
}
