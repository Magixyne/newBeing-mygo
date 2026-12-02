CREATE TABLE IF NOT EXISTS desktop_arb_datasets (
	id TEXT PRIMARY KEY, created_at TEXT NOT NULL, metadata BLOB NOT NULL, events BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS desktop_arb_rules (
	hash TEXT PRIMARY KEY, instrument TEXT NOT NULL, version INTEGER NOT NULL, payload BLOB NOT NULL,
	UNIQUE(instrument,version)
);
CREATE TABLE IF NOT EXISTS desktop_arb_specs (
	id TEXT PRIMARY KEY, parent_id TEXT REFERENCES desktop_arb_specs(id),
	dataset_id TEXT NOT NULL REFERENCES desktop_arb_datasets(id), created_at TEXT NOT NULL, payload BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS desktop_arb_runs (
	spec_id TEXT PRIMARY KEY REFERENCES desktop_arb_specs(id), revision INTEGER NOT NULL,
	status TEXT NOT NULL, payload BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS desktop_arb_fills (
	spec_id TEXT NOT NULL REFERENCES desktop_arb_runs(spec_id), sequence INTEGER NOT NULL,
	payload BLOB NOT NULL, PRIMARY KEY(spec_id,sequence)
);
