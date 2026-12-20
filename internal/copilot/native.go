package copilot

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
)

// Native APIs are relayed in their own format, without translation, for
// clients that speak them (Codex: Responses; Claude Code: Messages).
const (
	PathResponses   = "/responses"
	PathMessages    = "/v1/messages"
	PathCountTokens = "/v1/messages/count_tokens"
)

// Forward sends a request body in the upstream API's own format to path and
// returns Copilot's response, whatever its status, for the caller to relay.
// header carries extra request headers to forward (e.g. anthropic-beta).
func (c *Client) Forward(ctx context.Context, path string, body []byte, stream bool, header http.Header, initiator string) (*http.Response, error) {
	accept := "application/json"
	if stream {
		accept = "text/event-stream"
	}
	return c.doWith(ctx, http.MethodPost, path, body, accept, initiator, header)
}

var dateSuffix = regexp.MustCompile(`-\d{8}$`)

// modelKey reduces a model ID to a comparable form: Anthropic-style IDs use
// dashes for dots ("claude-opus-5-5") and may carry a date or a context
// suffix ("claude-opus-5-5-20261201", "claude-opus-5-5[1m]").
func modelKey(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	if i := strings.IndexByte(id, '['); i > 0 {
		id = id[:i]
	}
	return strings.ReplaceAll(dateSuffix.ReplaceAllString(id, ""), ".", "-")
}

// ResolveModelID finds the catalog model for id, also when a client spells
// it the Anthropic way. Like lookupModel, it refreshes a stale catalog only
// when neither spelling matches. listed is false when nothing matches.
func (c *Client) ResolveModelID(ctx context.Context, id string) (m Model, listed bool, err error) {
	key := modelKey(id)
	for _, refresh := range []bool{false, true} {
		models, err := c.models(ctx, refresh)
		if err != nil {
			return Model{}, false, err
		}
		for _, m := range models {
			if m.ID == id {
				return m, true, nil
			}
		}
		for _, m := range models {
			if modelKey(m.ID) == key {
				return m, true, nil
			}
		}
	}
	return Model{}, false, nil
}

// EventReader reads a Server-Sent Events stream event by event, keeping each
// event's raw bytes for relaying.
type EventReader struct{ r *bufio.Reader }

// NewEventReader reads events from r.
func NewEventReader(r io.Reader) *EventReader {
	return &EventReader{r: bufio.NewReaderSize(r, 64<<10)}
}

// Next returns the next event: its raw lines, ending with the blank line
// that terminates it, and its data (nil for comment-only events). At the end
// of the stream it returns io.EOF; an unterminated last event is returned
// first.
func (e *EventReader) Next() (raw, data []byte, err error) {
	var buf bytes.Buffer
	has := false
	for {
		line, err := e.r.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, nil, err
		}
		if line == "" && err != nil {
			if buf.Len() > 0 {
				buf.WriteString("\n")
				return buf.Bytes(), dataOrNil(data, has), nil
			}
			return nil, nil, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			if buf.Len() == 0 {
				continue
			}
			buf.WriteString("\n")
			return buf.Bytes(), dataOrNil(data, has), nil
		}
		buf.WriteString(trimmed)
		buf.WriteByte('\n')
		if v, ok := strings.CutPrefix(trimmed, "data:"); ok {
			if has {
				data = append(data, '\n')
			}
			data = append(data, strings.TrimPrefix(v, " ")...)
			has = true
		}
		if err != nil {
			buf.WriteString("\n")
			return buf.Bytes(), dataOrNil(data, has), nil
		}
	}
}

func dataOrNil(data []byte, has bool) []byte {
	if !has {
		return nil
	}
	if data == nil {
		return []byte{}
	}
	return data
}

// Tap watches a relayed response for metering: usage, tool names, output and
// failures. It never changes what is relayed.
type Tap struct {
	decode func([]byte) ([]Chunk, bool, error)
	path   string
	// Usage is the last usage reported (a running total).
	Usage *Usage
	// Done reports whether the stream reached its terminal event.
	Done bool
	// Err is a failure reported in the stream.
	Err error
}

// NewTap returns a tap for responses from path (PathResponses or
// PathMessages).
func NewTap(path string) *Tap {
	t := &Tap{path: path}
	if path == PathMessages {
		t.decode = newMessagesDecoder().decode
	} else {
		t.decode = newResponsesDecoder().decode
	}
	return t
}

// Event decodes one stream event's data and returns its chunks, for
// observers. Undecodable events are ignored: the client gets them as-is.
func (t *Tap) Event(data []byte) []Chunk {
	if t.Done {
		return nil
	}
	chunks, done, err := t.decode(data)
	if err != nil {
		var e *Error
		if errors.As(err, &e) && e.Message == "invalid Copilot stream event" {
			return nil
		}
		t.Err = err
	}
	t.Done = t.Done || done
	for _, c := range chunks {
		if c.Usage != nil {
			t.Usage = c.Usage
		}
	}
	return chunks
}

// JSON reads a non-streaming response body and returns the names of the
// tools the model called.
func (t *Tap) JSON(body []byte) (toolNames []string) {
	t.Done = true
	if t.path == PathMessages {
		var msg struct {
			Content []struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"content"`
			Usage        *messagesUsage `json:"usage"`
			CopilotUsage *copilotUsage  `json:"copilot_usage"`
		}
		if json.Unmarshal(body, &msg) != nil {
			return nil
		}
		if msg.Usage != nil {
			d := newMessagesDecoder()
			d.addUsage(msg.Usage)
			msg.CopilotUsage.apply(&d.usage)
			t.Usage = &d.usage
		}
		for _, b := range msg.Content {
			if b.Type == "tool_use" {
				toolNames = append(toolNames, b.Name)
			}
		}
		return toolNames
	}
	var ev responsesEvent
	var resp struct {
		Output []struct {
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"output"`
		CopilotUsage *copilotUsage `json:"copilot_usage"`
	}
	if json.Unmarshal(body, &ev.Response) != nil || json.Unmarshal(body, &resp) != nil {
		return nil
	}
	ev.CopilotUsage = resp.CopilotUsage
	t.Usage = ev.usage()
	for _, o := range resp.Output {
		if o.Type == "function_call" || o.Type == "custom_tool_call" {
			toolNames = append(toolNames, o.Name)
		}
	}
	return toolNames
}
