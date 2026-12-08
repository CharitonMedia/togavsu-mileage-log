-- One row per trip a person logs. Miles are kept in hundredths of a mile. Once a trip
-- becomes a core expense, the row keeps that expense's id and the rate and amount used.
-- The expense itself lives in the core; this table never holds a second copy of it.
CREATE TABLE trips (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES core.users (id) ON DELETE RESTRICT,
  matter_id TEXT NOT NULL REFERENCES core.matters (id) ON DELETE RESTRICT,
  trip_date DATE NOT NULL,
  from_place TEXT NOT NULL CHECK (from_place <> ''),
  to_place TEXT NOT NULL CHECK (to_place <> ''),
  miles_hundredths BIGINT NOT NULL CHECK (miles_hundredths > 0),
  purpose TEXT NOT NULL CHECK (purpose <> ''),
  created_at BIGINT NOT NULL,
  expense_id TEXT NULL,
  expense_rate_mills BIGINT NULL,
  expense_cost_cents BIGINT NULL,
  expensed_by TEXT NULL REFERENCES core.users (id) ON DELETE RESTRICT,
  expensed_at BIGINT NULL
);

CREATE INDEX trips_user_date ON trips (user_id, trip_date DESC, created_at DESC);
CREATE INDEX trips_matter ON trips (matter_id);
