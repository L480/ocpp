package store

import (
	"database/sql"
	"fmt"
)

// schemaVersion lives in PRAGMA user_version. There are no migrations: a database of another version is refused.
const schemaVersion = 9

func createSchema(db *sql.DB) error {
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	switch v {
	case schemaVersion:
		return nil
	case 0:
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(schema + fmt.Sprintf("PRAGMA user_version=%d;", schemaVersion)); err != nil {
			return err
		}
		return tx.Commit()
	}
	return fmt.Errorf("the database has schema %d, this version needs schema %d", v, schemaVersion)
}

const schema = `
CREATE TABLE people(
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE COLLATE NOCASE,
  note TEXT NOT NULL DEFAULT '',
  active INTEGER NOT NULL DEFAULT 1,
  monthly_limit_wh INTEGER CHECK(monthly_limit_wh IS NULL OR monthly_limit_wh>0),
  email TEXT NOT NULL DEFAULT '',
  monthly_email INTEGER NOT NULL DEFAULT 0,
  record_only INTEGER NOT NULL DEFAULT 0, -- statements ask for no payment
  statement_details TEXT NOT NULL DEFAULT '', -- printed below the name on new statements
  archived_at TEXT,
  created_at TEXT NOT NULL);
CREATE TABLE cards(
  id INTEGER PRIMARY KEY,
  uid TEXT NOT NULL UNIQUE COLLATE NOCASE CHECK(length(uid) BETWEEN 1 AND 20),
  label TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL CHECK(kind IN ('rfid','digital')),
  person_id INTEGER NOT NULL REFERENCES people(id),
  status TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active','blocked')),
  valid_until TEXT,
  archived_at TEXT,
  max_a INTEGER,
  default_a INTEGER,
  schedule_from TEXT, schedule_to TEXT,
  schedule_days TEXT, -- comma list of mon..sun, the days a window starts on; NULL = every day
  schedule_enforced INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL);
CREATE TABLE prices(
  id INTEGER PRIMARY KEY,
  scope TEXT NOT NULL CHECK(scope IN ('default','person','card')),
  ref_id INTEGER NOT NULL DEFAULT 0,
  price_e4 INTEGER CHECK(price_e4 IS NULL OR price_e4>=0),
  valid_from TEXT NOT NULL,
  label TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL);
CREATE INDEX prices_ref ON prices(scope,ref_id,valid_from);
-- prices of a dynamic tariff, sent by another system; spans never overlap
CREATE TABLE tariff(
  start_at TEXT PRIMARY KEY,
  end_at TEXT NOT NULL,
  price_e4 INTEGER NOT NULL) WITHOUT ROWID;
CREATE TABLE charge_points(
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  password_hash BLOB,
  password_salt BLOB,
  vendor TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', serial TEXT NOT NULL DEFAULT '',
  firmware TEXT NOT NULL DEFAULT '', meter_type TEXT NOT NULL DEFAULT '', meter_serial TEXT NOT NULL DEFAULT '',
  booted_at TEXT, connected_at TEXT, last_seen_at TEXT, remote_addr TEXT NOT NULL DEFAULT '',
  config_json TEXT NOT NULL DEFAULT '[]', config_at TEXT,
  list_version INTEGER NOT NULL DEFAULT 0,
  list_hash TEXT NOT NULL DEFAULT '',
  list_status TEXT NOT NULL DEFAULT 'pending',
  offline_notified INTEGER NOT NULL DEFAULT 0,
  max_a INTEGER,
  -- default_sent: the charger may hold the TxDefaultProfile of max_a; out_of_service: what was last asked of it
  default_sent INTEGER NOT NULL DEFAULT 0,
  out_of_service INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL);
CREATE TABLE connectors(
  cp_id TEXT NOT NULL REFERENCES charge_points(id),
  connector_id INTEGER NOT NULL,
  status TEXT NOT NULL DEFAULT '', error_code TEXT NOT NULL DEFAULT '', info TEXT NOT NULL DEFAULT '',
  vendor_error_code TEXT NOT NULL DEFAULT '',
  ts TEXT, since TEXT,
  PRIMARY KEY(cp_id,connector_id));
-- the latest reading without a transaction id: only shown for the one running session, never a fact
CREATE TABLE live(
  cp_id TEXT NOT NULL,
  connector_id INTEGER NOT NULL,
  session_id INTEGER NOT NULL,
  wh INTEGER, w INTEGER,
  at TEXT NOT NULL,
  PRIMARY KEY(cp_id,connector_id)) WITHOUT ROWID;
CREATE TABLE statements(
  id INTEGER PRIMARY KEY,
  number TEXT NOT NULL UNIQUE,
  person_id INTEGER NOT NULL REFERENCES people(id),
  person_name TEXT NOT NULL,
  person_details TEXT NOT NULL DEFAULT '',
  period_end TEXT NOT NULL,
  created_at TEXT NOT NULL,
  paid_at TEXT,
  cancelled_at TEXT,
  total_wh INTEGER NOT NULL,
  total_cents INTEGER NOT NULL,
  item_count INTEGER NOT NULL);
-- Facts are written by the charger's messages only and never change; everything else on a session is a cache that
-- rederive() recomputes from the facts and the corrections.
CREATE TABLE sessions(
  id INTEGER PRIMARY KEY,
  cp_id TEXT NOT NULL REFERENCES charge_points(id),
  connector_id INTEGER NOT NULL,
  uid TEXT NOT NULL DEFAULT '',
  start_at TEXT NOT NULL,
  start_bad INTEGER NOT NULL DEFAULT 0,
  meter_start_rep INTEGER,
  start_key TEXT NOT NULL DEFAULT '',
  orphan_key TEXT NOT NULL DEFAULT '',
  received_at TEXT NOT NULL,
  start_log_id INTEGER NOT NULL DEFAULT 0,
  lost_at TEXT,
  late INTEGER NOT NULL DEFAULT 0,
  limit_stop_sent INTEGER NOT NULL DEFAULT 0,
  limit_stop_at TEXT,
  statement_id INTEGER REFERENCES statements(id),
  state TEXT NOT NULL DEFAULT 'active' CHECK(state IN ('active','completed','estimated')),
  started_at TEXT NOT NULL,
  stopped_at TEXT,
  meter_start_wh INTEGER,
  meter_stop_wh INTEGER,
  last_meter_wh INTEGER,
  last_meter_at TEXT,
  power_w INTEGER,
  stop_reason TEXT NOT NULL DEFAULT '',
  stop_uid TEXT NOT NULL DEFAULT '',
  review TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  energy_wh INTEGER NOT NULL DEFAULT 0,
  raw_wh INTEGER NOT NULL DEFAULT 0,
  person_id INTEGER REFERENCES people(id),
  owner_id INTEGER REFERENCES card_owners(id),
  ignored INTEGER NOT NULL DEFAULT 0,
  changed_at TEXT NOT NULL,
  ev_end TEXT,
  ev_energy INTEGER,
  ev_review TEXT NOT NULL DEFAULT '',
  ev_late TEXT NOT NULL DEFAULT '',
  -- cache of a dynamic price: energy that flowed during known rates, its cost (Wh × price_e4), the rate at the start
  tariff_wh INTEGER NOT NULL DEFAULT 0,
  tariff_cost INTEGER NOT NULL DEFAULT 0,
  tariff_start_e4 INTEGER);
CREATE UNIQUE INDEX sessions_start_uq ON sessions(start_key) WHERE start_key<>'';
CREATE UNIQUE INDEX sessions_orphan_uq ON sessions(orphan_key) WHERE orphan_key<>'';
CREATE INDEX sessions_conn ON sessions(cp_id,connector_id,start_at);
CREATE INDEX sessions_started ON sessions(started_at);
CREATE INDEX sessions_conn_started ON sessions(cp_id,connector_id,started_at,id);
CREATE INDEX sessions_person ON sessions(person_id,started_at);
CREATE INDEX sessions_billed ON sessions(cp_id) WHERE statement_id IS NOT NULL;
CREATE INDEX sessions_stmt ON sessions(statement_id);
CREATE TABLE session_stops(
  id INTEGER PRIMARY KEY,
  session_id INTEGER NOT NULL REFERENCES sessions(id),
  at TEXT NOT NULL,
  reported TEXT NOT NULL DEFAULT '',
  bad INTEGER NOT NULL DEFAULT 0,
  meter_wh INTEGER,
  reason TEXT NOT NULL DEFAULT '',
  uid TEXT NOT NULL DEFAULT '',
  received_at TEXT NOT NULL,
  log_id INTEGER NOT NULL DEFAULT 0,
  report_key TEXT NOT NULL);
-- the reported stop (charger, id, time, meter, uid, reason) is one fact, whichever session it was resolved to
CREATE UNIQUE INDEX session_stops_uq ON session_stops(report_key);
CREATE TABLE corrections(
  session_id INTEGER PRIMARY KEY REFERENCES sessions(id),
  set_person INTEGER NOT NULL DEFAULT 0,
  person_id INTEGER,
  owner_id INTEGER REFERENCES card_owners(id), -- the assignment that also took this earlier session: its card name
  note TEXT NOT NULL DEFAULT '',
  start_at TEXT, end_at TEXT,
  meter_start INTEGER CHECK(meter_start IS NULL OR meter_start>=0),
  meter_stop INTEGER CHECK(meter_stop IS NULL OR meter_stop>=0),
  ignored INTEGER NOT NULL DEFAULT 0,
  reviewed_fp TEXT NOT NULL DEFAULT '');
CREATE TABLE card_owners(
  id INTEGER PRIMARY KEY,
  uid TEXT NOT NULL COLLATE NOCASE,
  person_id INTEGER NOT NULL REFERENCES people(id),
  label TEXT NOT NULL DEFAULT '',
  from_at TEXT NOT NULL,
  until_at TEXT);
CREATE UNIQUE INDEX card_owners_open ON card_owners(uid) WHERE until_at IS NULL;
CREATE INDEX card_owners_uid ON card_owners(uid,from_at);
-- one owner at any time: a billed session can never move to another person by a later assignment
CREATE TRIGGER card_owners_no_overlap_i BEFORE INSERT ON card_owners
WHEN EXISTS(SELECT 1 FROM card_owners o WHERE o.uid=NEW.uid AND (NEW.until_at IS NULL OR o.from_at<NEW.until_at) AND (o.until_at IS NULL OR o.until_at>NEW.from_at))
BEGIN SELECT RAISE(ABORT,'card ownership overlaps'); END;
CREATE TRIGGER card_owners_no_overlap_u BEFORE UPDATE ON card_owners
WHEN EXISTS(SELECT 1 FROM card_owners o WHERE o.id<>NEW.id AND o.uid=NEW.uid AND (NEW.until_at IS NULL OR o.from_at<NEW.until_at) AND (o.until_at IS NULL OR o.until_at>NEW.from_at))
BEGIN SELECT RAISE(ABORT,'card ownership overlaps'); END;
CREATE TABLE meter_values(
  session_id INTEGER NOT NULL REFERENCES sessions(id),
  ts TEXT NOT NULL,
  energy_wh INTEGER,
  power_w INTEGER,
  received_at TEXT NOT NULL DEFAULT '',
  i1 INTEGER, i2 INTEGER, i3 INTEGER, -- mA per phase
  u1 INTEGER, u2 INTEGER, u3 INTEGER, -- mV per phase
  PRIMARY KEY(session_id,ts)) WITHOUT ROWID;
CREATE TABLE statement_items(
  id INTEGER PRIMARY KEY,
  statement_id INTEGER NOT NULL REFERENCES statements(id),
  session_id INTEGER NOT NULL,
  started_at TEXT NOT NULL,
  stopped_at TEXT,
  meter_start_wh INTEGER,
  meter_stop_wh INTEGER,
  energy_wh INTEGER NOT NULL,
  raw_wh INTEGER NOT NULL DEFAULT 0,
  price_e4 INTEGER NOT NULL,
  amount_cents INTEGER NOT NULL,
  card_label TEXT NOT NULL DEFAULT '',
  cp_name TEXT NOT NULL DEFAULT '');
CREATE INDEX statement_items_stmt ON statement_items(statement_id,session_id);
CREATE TABLE ocpp_log(
  id INTEGER PRIMARY KEY,
  ts TEXT NOT NULL,
  cp_id TEXT NOT NULL,
  dir TEXT NOT NULL CHECK(dir IN ('in','out')),
  action TEXT NOT NULL DEFAULT '',
  message_id TEXT NOT NULL DEFAULT '',
  payload TEXT NOT NULL DEFAULT '',
  keep INTEGER NOT NULL DEFAULT 0);
CREATE INDEX ocpp_log_cp ON ocpp_log(cp_id,id);
CREATE INDEX ocpp_log_ts ON ocpp_log(ts);
CREATE TABLE changes(
  id INTEGER PRIMARY KEY,
  ts TEXT NOT NULL,
  actor TEXT NOT NULL DEFAULT '',
  entity TEXT NOT NULL,
  entity_id TEXT NOT NULL DEFAULT '',
  action TEXT NOT NULL,
  detail TEXT NOT NULL DEFAULT 'null');
CREATE INDEX changes_entity ON changes(entity,entity_id);
CREATE TABLE rejected_tags(
  uid TEXT PRIMARY KEY COLLATE NOCASE,
  cp_id TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  last_seen TEXT NOT NULL,
  count INTEGER NOT NULL DEFAULT 1);
CREATE TABLE unknown_charge_points(
  id TEXT PRIMARY KEY,
  remote_addr TEXT NOT NULL DEFAULT '',
  last_seen TEXT NOT NULL,
  count INTEGER NOT NULL DEFAULT 1);

CREATE TABLE settings(key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE announced(key TEXT PRIMARY KEY, at TEXT NOT NULL);
CREATE TABLE events(
  seq INTEGER PRIMARY KEY,
  id TEXT NOT NULL UNIQUE,
  type TEXT NOT NULL,
  occurred_at TEXT NOT NULL,
  recorded_at TEXT NOT NULL,
  cp_id TEXT NOT NULL DEFAULT '',
  person_id INTEGER NOT NULL DEFAULT 0,
  key TEXT NOT NULL DEFAULT '',
  data TEXT NOT NULL,
  dispatched INTEGER NOT NULL DEFAULT 0);
CREATE INDEX events_key ON events(key) WHERE key<>'';
CREATE INDEX events_open ON events(dispatched) WHERE dispatched=0;
CREATE INDEX events_time ON events(recorded_at);
CREATE TABLE channels(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL COLLATE NOCASE,
  deleted_at TEXT,
  enabled INTEGER NOT NULL DEFAULT 1,
  type TEXT NOT NULL CHECK(type IN ('email','webhook')),
  events TEXT NOT NULL DEFAULT '[]',
  person_ids TEXT NOT NULL DEFAULT '[]',
  cp_ids TEXT NOT NULL DEFAULT '[]',
  config TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL);
CREATE UNIQUE INDEX channels_name ON channels(name) WHERE deleted_at IS NULL;
CREATE TABLE deliveries(
  id INTEGER PRIMARY KEY,
  ext_id TEXT NOT NULL UNIQUE,
  purpose TEXT NOT NULL CHECK(purpose IN ('statement','notification','test')),
  type TEXT NOT NULL CHECK(type IN ('email','webhook')),
  trigger TEXT NOT NULL DEFAULT '',
  channel_id INTEGER,
  channel_name TEXT NOT NULL DEFAULT '',
  event_id TEXT NOT NULL DEFAULT '',
  event_type TEXT NOT NULL DEFAULT '',
  statement_id INTEGER,
  person_id INTEGER,
  period TEXT NOT NULL DEFAULT '',
  recipient TEXT NOT NULL DEFAULT '',
  bcc TEXT NOT NULL DEFAULT '[]',
  subject TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL DEFAULT '',
  content_type TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL CHECK(state IN ('pending','sending','sent','failed','unknown','dismissed','expired')),
  attempts INTEGER NOT NULL DEFAULT 0,
  next_attempt_at TEXT NOT NULL,
  created_at TEXT NOT NULL,
  sent_at TEXT,
  last_error TEXT NOT NULL DEFAULT '',
  http_status INTEGER NOT NULL DEFAULT 0,
  warning TEXT NOT NULL DEFAULT '',
  attach_pdf INTEGER NOT NULL DEFAULT 0, -- the statement's PDF goes with the email, made when it is sent
  stale INTEGER NOT NULL DEFAULT 0); -- the statement's payment state changed while it was being sent: a failed attempt renders again
CREATE UNIQUE INDEX deliveries_scheduled_uq ON deliveries(person_id,period) WHERE purpose='statement' AND trigger='scheduled';
CREATE INDEX deliveries_due ON deliveries(state,next_attempt_at);
CREATE INDEX deliveries_channel ON deliveries(channel_id,id);
CREATE TABLE delivery_stats(key TEXT PRIMARY KEY, n INTEGER NOT NULL DEFAULT 0);
CREATE TABLE start_hooks(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL UNIQUE COLLATE NOCASE,
  cp_id TEXT NOT NULL REFERENCES charge_points(id),
  connector_id INTEGER NOT NULL CHECK(connector_id>0),
  card_id INTEGER NOT NULL REFERENCES cards(id),
  token_hash BLOB NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL,
  last_used_at TEXT,
  last_result TEXT NOT NULL DEFAULT '');
CREATE INDEX start_hooks_cp ON start_hooks(cp_id);
CREATE TABLE card_links(
  card_id INTEGER PRIMARY KEY REFERENCES cards(id),
  cp_id TEXT NOT NULL REFERENCES charge_points(id),
  token_hash BLOB NOT NULL UNIQUE,
  created_at TEXT NOT NULL,
  last_used_at TEXT);
-- sent: the charger may hold a profile of this session, so removing the limit has to clear it, also after a restart
CREATE TABLE session_current(
  session_id INTEGER PRIMARY KEY REFERENCES sessions(id),
  chosen_a INTEGER,
  ignore_schedule INTEGER NOT NULL DEFAULT 0,
  sent INTEGER NOT NULL DEFAULT 0,
  stop_after_wh INTEGER);
`
