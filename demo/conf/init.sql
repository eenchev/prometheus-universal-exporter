-- The demo's database (docs/DEMO.md). It holds the shop's regions and
-- countries, and computes their orders from the same clock and rates as the
-- fake shop (demo/feed/world.go), so what pg_orders reads by country adds
-- up to what shop_json reads by region. The job queues move with the same
-- clock.
CREATE TABLE regions (region text PRIMARY KEY, rate float8, basket float8);
INSERT INTO regions VALUES ('eu', 0.06, 118.40), ('us', 0.035, 142.10), ('apac', 0.025, 97.30);
CREATE TABLE countries (region text REFERENCES regions, country text, share float8, position int);
INSERT INTO countries VALUES
  ('eu', 'BG', 0.2, 1), ('eu', 'DE', 0.5, 2), ('eu', 'FR', 0.3, 3),
  ('us', 'US', 1, 1),
  ('apac', 'JP', 0.6, 1), ('apac', 'SG', 0.4, 2);

-- The seconds since the demo's world began, 2026-12-01 UTC.
CREATE FUNCTION world_seconds() RETURNS float8 LANGUAGE sql STABLE AS
  $$ SELECT extract(epoch FROM now() - timestamptz '2026-12-01 00:00:00+00')::float8 $$;
CREATE FUNCTION wave(period float8, phase float8) RETURNS float8 LANGUAGE sql STABLE AS
  $$ SELECT 0.5 + 0.5 * sin(2 * pi() * world_seconds() / period + phase) $$;

-- Each country in turn takes its share of what the ones before it left of its
-- region's orders, rounded down, and the last the rest, as the shop splits
-- them (split in demo/feed/fulfilment.go): they add up, and no country's
-- orders ever go down.
CREATE VIEW order_totals AS
  WITH RECURSIVE parts AS (
    SELECT region, basket, 0 AS position, NULL::text AS country, 0::bigint AS orders,
      floor(rate * world_seconds())::bigint AS rest, 1::float8 AS shares
    FROM regions
    UNION ALL
    SELECT p.region, p.basket, c.position, c.country, n.orders, p.rest - n.orders, p.shares - c.share
    FROM parts p
      JOIN countries c ON c.region = p.region AND c.position = p.position + 1
      CROSS JOIN LATERAL (SELECT CASE
        WHEN EXISTS (SELECT 1 FROM countries l WHERE l.region = c.region AND l.position > c.position)
        THEN floor(p.rest * (c.share / p.shares))::bigint ELSE p.rest END AS orders) n
  )
  SELECT region, country, orders, basket FROM parts WHERE position > 0;
CREATE VIEW order_revenue AS
  SELECT region, country, orders, round((orders * basket)::numeric, 2)::float8 AS revenue FROM order_totals;

CREATE VIEW job_counts AS
  SELECT q.queue, s.state,
    CASE s.state
      WHEN 'queued' THEN floor(q.size * wave(240, q.phase))::int
      WHEN 'running' THEN 1 + floor(3 * wave(97, q.phase + 1))::int
      ELSE floor(world_seconds() / 7200)::int % 4
    END AS jobs
  FROM (VALUES ('mail', 20, 0.0), ('invoices', 8, 2.0)) q(queue, size, phase),
    (VALUES ('queued'), ('running'), ('failed')) s(state);

CREATE ROLE metrics LOGIN;
GRANT SELECT ON regions, countries, order_totals, order_revenue, job_counts TO metrics;
GRANT EXECUTE ON FUNCTION world_seconds(), wave(float8, float8) TO metrics;
