-- The claims of Claude Managed Agents IDs: each ID of a kind (an agent's, an environment's) is held by the namespace
-- in which the adapter first saw it as a Ready managed resource's external name. first_seen is when the claim was
-- made, last_seen when the holder's namespace was last seen carrying the ID; a claim not seen for long enough lapses.
-- Times are Unix nanoseconds. Only the leader writes it.
CREATE TABLE id_claims (
	id         TEXT NOT NULL,
	kind       TEXT NOT NULL,
	namespace  TEXT NOT NULL,
	first_seen INTEGER NOT NULL,
	last_seen  INTEGER NOT NULL,
	PRIMARY KEY (id, kind)
);
