package decode

import "strings"

// The sse decoder reads server-sent events (text/event-stream), as the HTML
// standard has them. Its document is the list of the events, in the order
// they came, each an object of:
//   - event: the event's type, "message" when the server names none;
//   - id: the last id the server gave, "" for none;
//   - data: the event's data lines, joined with a line feed;
//   - json: the data as JSON, null when it is no JSON.
//
// A comment, an event without data and one the body ends inside are no
// events.
func decodeSSE(body []byte, maxNodes int) ([]any, error) {
	text := strings.TrimPrefix(string(body), "\ufeff")
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	events := []any{}
	var event, id string
	var data []string
	for {
		line, rest, whole := strings.Cut(text, "\n")
		if !whole {
			return events, nil
		}
		text = rest
		if line == "" {
			if data != nil {
				if event == "" {
					event = "message"
				}
				joined := strings.Join(data, "\n")
				value, isJSON, err := sniffJSON([]byte(joined), maxNodes)
				if err != nil {
					return nil, err
				}
				if !isJSON {
					value = nil
				}
				events = append(events, map[string]any{"event": event, "id": id, "data": joined, "json": value})
			}
			event, data = "", nil
			continue
		}
		name, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch name {
		case "event":
			event = value
		case "data":
			data = append(data, value)
		case "id":
			if !strings.Contains(value, "\x00") {
				id = value
			}
		}
	}
}
