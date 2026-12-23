### Fixed

- The documented `request.stream` collector for Prometheus's notifications
  always reported 0. It now counts the active ones, and fails when Prometheus
  has no subscriber slot free instead of reporting 0
  ([Answers that never end](docs/REQUESTS.md#answers-that-never-end)).
