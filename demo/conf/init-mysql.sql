-- The demo's fulfilment database, on MySQL (docs/DEMO.md). It computes each
-- warehouse's orders, packed and shipped parcels from the same clock, rates
-- and shares as the fake backends (demo/feed/world.go, fulfilment.go) and
-- the Postgres (init.sql): a warehouse's share of its region's orders,
-- packed ten minutes after they were placed, and shipped by the dispatch
-- job, which runs every five minutes, an hour after. So the warehouses of a
-- region add up to the shop's orders, the packing lines' parcels are the
-- packed ones, and the carriers of a warehouse add up to its shipped
-- parcels, as the dispatch job's textfiles have them.
CREATE TABLE regions (region varchar(8) PRIMARY KEY, rate double);
INSERT INTO regions VALUES ('eu', 0.06), ('us', 0.035), ('apac', 0.025);
CREATE TABLE warehouses (warehouse varchar(16) PRIMARY KEY, region varchar(8), share double, position int);
INSERT INTO warehouses VALUES ('sofia', 'eu', 0.4, 1), ('berlin', 'eu', 0.6, 2), ('newark', 'us', 1, 1), ('singapore', 'apac', 1, 1);
CREATE TABLE carriers (carrier varchar(16) PRIMARY KEY, share double, position int);
INSERT INTO carriers VALUES ('dhl', 0.5, 1), ('ups', 0.3, 2), ('local', 0.2, 3);

-- The seconds since the demo's world began, 2026-12-01 UTC.
CREATE VIEW world AS
  SELECT TIMESTAMPDIFF(MICROSECOND, TIMESTAMP '2026-12-01 00:00:00', UTC_TIMESTAMP(6)) / 1e6 AS t;

-- Each region's orders placed, packed (placed ten minutes ago) and shipped
-- (placed an hour before the dispatch job's last run).
CREATE VIEW region_totals AS
  SELECT r.region,
    FLOOR(r.rate * w.t) AS ordered,
    FLOOR(r.rate * GREATEST(w.t - 600, 0)) AS packed,
    FLOOR(r.rate * GREATEST(FLOOR(w.t / 300) * 300 - 3600, 0)) AS shipped
  FROM regions r CROSS JOIN world w;

-- Each warehouse its share of its region's, rounded down, and the last
-- warehouse of a region the rest, as the shop splits them.
CREATE VIEW warehouse_parts AS
  SELECT h.warehouse, h.region, h.position, t.ordered, t.packed, t.shipped,
    FLOOR(t.ordered * h.share) AS ordered_part,
    FLOOR(t.packed * h.share) AS packed_part,
    FLOOR(t.shipped * h.share) AS shipped_part,
    MAX(h.position) OVER (PARTITION BY h.region) AS last
  FROM warehouses h JOIN region_totals t USING (region);
CREATE VIEW fulfilment AS
  SELECT warehouse, region,
    CASE WHEN position = last THEN ordered - COALESCE(SUM(ordered_part) OVER earlier, 0) ELSE ordered_part END AS ordered,
    CASE WHEN position = last THEN packed - COALESCE(SUM(packed_part) OVER earlier, 0) ELSE packed_part END AS packed,
    CASE WHEN position = last THEN shipped - COALESCE(SUM(shipped_part) OVER earlier, 0) ELSE shipped_part END AS shipped
  FROM warehouse_parts
  WINDOW earlier AS (PARTITION BY region ORDER BY position ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING);

-- Each warehouse's shipped parcels by carrier: each carrier in turn takes its
-- share of what the ones before it left, rounded down, and the last the rest,
-- as the feed splits them (split in demo/feed/fulfilment.go). They add up, and
-- no carrier's parcels ever go down. A region's warehouses are two at most,
-- for which the views above are the same.
CREATE VIEW carrier_parcels AS
  WITH RECURSIVE parts AS (
    SELECT warehouse, 0 AS position, CAST('' AS CHAR(16)) AS carrier,
      CAST(0 AS DOUBLE) AS parcels, CAST(shipped AS DOUBLE) AS rest, CAST(1 AS DOUBLE) AS shares
    FROM fulfilment
    UNION ALL
    SELECT p.warehouse, c.position, c.carrier,
      IF(c.position = 3, p.rest, FLOOR(p.rest * (c.share / p.shares))),
      p.rest - IF(c.position = 3, p.rest, FLOOR(p.rest * (c.share / p.shares))),
      p.shares - c.share
    FROM parts p JOIN carriers c ON c.position = p.position + 1
  )
  SELECT warehouse, carrier, parcels FROM parts WHERE position > 0;

-- The exporter's account reads, from anywhere: the database's container
-- sees the runner's connections come from its gateway.
CREATE USER 'metrics'@'%' IDENTIFIED BY '';
GRANT SELECT ON fulfilment.* TO 'metrics'@'%';
