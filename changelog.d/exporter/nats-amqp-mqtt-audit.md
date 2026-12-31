### What changed for you

- `amqp`: a queue whose node is down has an `error`, as `404 NOT_FOUND - queue
  'orders' in vhost '/' process is stopped by supervisor`, and one of a node
  just lost `no answer within the scrape's time`. A rule that says whether the
  broker has a queue should leave out those with an `error`, as in the
  [example](docs/AMQP.md#a-collector), and one that asks for a RabbitMQ
  cluster's queues should alert on `error` too. Both count in
  `http_exporter_amqp_queue_errors_total`.
- `nats`: a stream or consumer that is not answered about in time, or that the
  account may not ask about, has `found: false` and an `error`, where it failed
  the scrape.

### Fixed

- `amqp`: a queue whose RabbitMQ node was down read as one the broker does not
  have.
- `amqp`: for about a minute after a node of a RabbitMQ cluster was lost,
  every scrape of the others failed at its deadline when it named one classic
  queue of that node. The other queues are answered about now.
- `nats`: a stream or consumer whose servers were down took a scrape half a
  second each, so 20 of them took 10 seconds. All are asked about at once.
- `nats`: a stream or consumer the account has no permission to ask about
  failed the scrape, with every other one's answer.
- `mqtt`: with `persistent_session`, a scrape that ended at `max_messages`
  could lose its last acknowledgements, so the broker sent up to all of its
  messages again to the next scrape, which counted them twice.
