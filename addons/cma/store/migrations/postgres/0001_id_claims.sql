-- The SQLite migration of the same number, in Postgres types. Times are Unix nanoseconds in a bigint, as on SQLite,
-- so that both stores run the same SQL.
CREATE TABLE id_claims (
	id         text NOT NULL,
	kind       text NOT NULL,
	namespace  text NOT NULL,
	first_seen bigint NOT NULL,
	last_seen  bigint NOT NULL,
	PRIMARY KEY (id, kind)
);
