### Fixed

- Discovery rules see both endpoints of a Kubernetes port that is served over
  TCP and UDP under one number, such as DNS's 53 or HTTP/3's 443. Only the one
  declared first was seen, so a rule that matched the other by its `port_name`
  or `protocol` found nothing.
