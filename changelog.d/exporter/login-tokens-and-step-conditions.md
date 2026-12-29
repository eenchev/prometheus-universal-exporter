### New

- `keep_file` on an `oauth2` login with `grant_type: refresh_token`, and on the
  mail types' `request.xoauth2`, keeps the refresh token that the service
  answers in place of the one sent, so a restart sends the new one. It is for
  services that take each refresh token once
  ([Rotated refresh tokens](docs/AUTHENTICATION.md#rotated-refresh-tokens)).
- `when` on a step of `request.then` makes the step only when a jq expression
  over the values read so far gives `true`, such as
  `$chain.state == "asleep"`
  ([A step made on a condition](docs/REQUESTS-PAGINATION.md#a-step-made-on-a-condition)).
- `--login.authorize=<collector>` gets a login's first refresh token by a
  sign-in in a browser and writes it to the login's `refresh_token_file`
  ([Signing in in a browser](docs/AUTHENTICATION.md#signing-in-in-a-browser)).
- On a phone, the steps of a chain are cards with text of full size, in place of
  the workflow diagram shrunk to the page. The debug report gives each step's
  `when`.
