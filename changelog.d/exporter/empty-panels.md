### What changed for you

- A panel of the Grafana dashboards without data says why, in place of *No
  data*: the feature no collector picked uses, the self-metric group that is
  off and what turns it on, or that there is nothing to show.

### Fixed

- `http_exporter_jmx_unread_attributes_total` counts the attributes that
  Jolokia 2.1 answers as `Unsupported`. Before, it stayed at 0 with it, and
  the text was taken for the attribute's value.
- `http_exporter_sql_keepalive_failures_total` counts the idle connections
  that the driver finds broken as the keepalive takes them, as PostgreSQL's
  and MySQL's do. Before, a connection the server had closed was often made
  again without being counted.
