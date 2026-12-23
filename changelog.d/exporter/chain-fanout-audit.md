### What changed for you

- A fan-out item whose entry has no value for a placeholder the step sends
  (`{{each.id}}` of an entry without `id`), or an empty one in the `path`,
  fails with an error that names the placeholder. It was sent as empty text,
  so `/jobs/{{each.id}}` asked for `/jobs/` and read its answer as the
  entry's ([Values and placeholders](docs/REQUESTS-PAGINATION.md#values-and-placeholders)).

### Fixed

- A number that jq computes, such as `{json: .id + 1}` or `{json: .jobs | length}`,
  can be read by a chain's `extract` and a `steps` login. It was refused with
  "gave a number; it must give text, a number or a list".
- Fan-out items refused one expired token at the same time share the trip's
  one new login and are all sent again. All but the first failed.
- A fan-out under `answer: all` stops once its answers pass
  `max_response_bytes` together. They were all kept in memory first, up to
  1000 answers of that size.
- The values a fan-out reads over an empty list are empty lists. A later step
  sent them as empty text, which broke a JSON body.
- A value marked `secret` is masked where it was still shown in a debug
  report: `{{each.<field>}}` of a secret list, a secret that begins with
  another one, and the start of an answer whose step failed on another value
  or that was cut within the secret.
- A step's `query` beside `url` leaves the rest of the link's query as it is
  written. Pairs with a `;` or an odd `%` were dropped.
- An answer that starts with a UTF-8 byte order mark is read as JSON by a
  chain's steps.
- The workflow diagram and the text report count the items cancelled when
  another failed apart from those that went through, always show the item
  that failed, and no longer say "and -4 more".
- A fan-out cut short because the client went away says so, not that the
  deadline came.
