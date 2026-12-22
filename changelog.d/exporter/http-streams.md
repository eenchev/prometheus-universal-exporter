### New

- `request.stream` on an `http` collector reads an answer that never ends,
  such as server-sent events or a watch API, for a `window` or until a number
  of `messages` has come, and makes metrics of what came
  ([Answers that never end](docs/REQUESTS.md#answers-that-never-end)). Such an
  answer failed the scrape at its timeout before.
- The `sse` decoder reads server-sent events into a list for `jq`, `yq` and
  Python, and is chosen for `Content-Type: text/event-stream`
  ([Server-sent events](docs/DECODERS.md#server-sent-events)).
