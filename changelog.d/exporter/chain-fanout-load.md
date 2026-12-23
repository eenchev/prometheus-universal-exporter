### What changed for you

- A chain's step whose `path` sends an `optional` value that was not found
  fails with an error that names the placeholder. It was sent as empty text, so
  `/jobs/{{chain.id}}` asked for `/jobs/` and read its answer as the job's
  ([Values and placeholders](docs/REQUESTS-PAGINATION.md#values-and-placeholders)).
- The values a chain reads are held to `max_response_bytes` together, under
  `answer: last` too. A fan-out could hold up to 1000 values of that size each.
  A chain that reads more than the limit fails and says so; raise the limit for
  it ([Time, retries and the response limit](docs/REQUESTS-PAGINATION.md#time-retries-and-the-response-limit)).

### Fixed

- A fan-out holds no more of an answer than what it reads. A value read with
  `form`, a part jq cut from a longer text, and an answer with much white space
  around it each kept the whole answer in memory until the trip ended.
- The headers of a fan-out's answers are held to 16 MiB together. They were
  bounded only one by one, at 1 MiB each.
- A fan-out renders the values it sends once, not again for each item. Over
  1000 entries of 1 KB this took 1 GB of allocations and half a second.
- A fan-out over a large list marked `secret` no longer spends its time masking
  it: 1000 entries took 30 seconds of CPU, and now take a quarter of a second.
- A trip of a chain whose new login fails makes no other. Under
  `on_item_error: skip`, the items left each logged in again with the same
  password, for which a server may lock the account.
- The status page's record of a chain's last trip keeps the start of each value
  and entry. It kept them whole, whatever their size.
