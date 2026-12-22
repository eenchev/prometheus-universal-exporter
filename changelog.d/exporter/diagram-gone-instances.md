### New

- The Target Allocator's diagram goes on drawing exporters and allocator
  instances that went, with when they were last heard from: grey for those
  that stopped, red for those that stopped answering, as after a crash.
  `--web.show-gone` says for how long, `1h` by default, at most `24h`, `0` for
  not at all ([Status page](docs/ALLOCATOR.md#status-page)). One that is
  shutting down is now grey too, no longer red.
