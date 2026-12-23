### Fixed

- A release whose name begins with a digit, such as `123`, installs: its
  objects are named `pue-123-prometheus-universal-exporter`, as Kubernetes
  refuses a Service whose name begins with a digit. A `fullnameOverride` that
  begins with one fails rendering and says why, instead of failing halfway
  through the install.
