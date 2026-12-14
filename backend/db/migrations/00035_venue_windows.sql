-- +goose Up
-- Only the local Binance fixture can use these tables. Quotas do not
-- represent funds. Neither expiration nor retirement refunds a debit.
CREATE TABLE venue_egresses (
 venue text NOT NULL CHECK(venue='binance-fixture'),
 egress text NOT NULL CHECK(egress ~ '^[A-Za-z0-9_-]{1,32}$'),
 revision bigint NOT NULL CHECK(revision>0 AND revision<9223372036854775807),
 PRIMARY KEY(venue,egress)
);

CREATE TABLE venue_batches (
 venue text NOT NULL,
 batch text NOT NULL CHECK(batch ~ '^[A-Za-z0-9_-]{1,32}$'),
 egress text NOT NULL,
 retired boolean NOT NULL DEFAULT false,
 PRIMARY KEY(venue,batch),
 UNIQUE(venue,egress,batch),
 FOREIGN KEY(venue,egress) REFERENCES venue_egresses
);
CREATE UNIQUE INDEX venue_active_batch ON venue_batches(venue,egress) WHERE NOT retired;

CREATE TABLE venue_windows (
 venue text NOT NULL,
 egress text NOT NULL,
 revision bigint NOT NULL CHECK(revision>0 AND revision<9223372036854775807),
 batch text NOT NULL,
 from_us bigint NOT NULL CHECK(from_us>0),
 until_us bigint NOT NULL CHECK(until_us>from_us AND until_us<=253402300799999999),
 raw_total bigint NOT NULL CHECK(raw_total BETWEEN 1 AND 1000000000),
 weight_total bigint NOT NULL CHECK(weight_total BETWEEN 1 AND 1000000000),
 reserve_raw bigint NOT NULL CHECK(reserve_raw BETWEEN 1 AND raw_total),
 reserve_weight bigint NOT NULL CHECK(reserve_weight BETWEEN 1 AND weight_total),
 raw_left bigint NOT NULL CHECK(raw_left BETWEEN 0 AND raw_total),
 weight_left bigint NOT NULL CHECK(weight_left BETWEEN 0 AND weight_total),
 observed_us bigint NOT NULL CHECK(observed_us>0),
 blocked_until_us bigint NOT NULL DEFAULT 0 CHECK(blocked_until_us>=0),
 live_ticket bigint NOT NULL DEFAULT 0 CHECK(live_ticket>=0),
 PRIMARY KEY(venue,egress,revision),
 UNIQUE(venue,egress,revision,batch),
 FOREIGN KEY(venue,egress,batch) REFERENCES venue_batches(venue,egress,batch)
);
-- The stable row serializes both first import and all later window changes.
ALTER TABLE venue_egresses ADD CONSTRAINT venue_current_window
 FOREIGN KEY(venue,egress,revision) REFERENCES venue_windows DEFERRABLE INITIALLY DEFERRED;

-- A UID can never migrate to a new alias. The alias remains bound to
-- one entity and egress even if a retired test identity is replaced.
CREATE TABLE venue_uids (
 venue text NOT NULL CHECK(venue='binance-fixture'),
 uid bigint NOT NULL CHECK(uid>0),
 account text NOT NULL CHECK(account ~ '^[A-Za-z0-9_-]{1,32}$'),
 PRIMARY KEY(venue,uid),
 UNIQUE(venue,uid,account)
);
CREATE TRIGGER venue_uid_immutable BEFORE UPDATE OR DELETE ON venue_uids FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE venue_aliases (
 venue text NOT NULL,
 account text NOT NULL,
 egress text NOT NULL,
 batch text NOT NULL,
 uid bigint NOT NULL,
 CHECK(length(batch)+length(account)<=54),
 entity_id text NOT NULL CHECK(entity_id ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$'),
 PRIMARY KEY(venue,account),
 FOREIGN KEY(venue,uid,account) REFERENCES venue_uids(venue,uid,account),
 FOREIGN KEY(venue,egress,batch) REFERENCES venue_batches(venue,egress,batch)
);

CREATE TABLE venue_window_accounts (
 venue text NOT NULL,
 egress text NOT NULL,
 revision bigint NOT NULL,
 account text NOT NULL,
 uid bigint NOT NULL,
 orders_total bigint NOT NULL CHECK(orders_total BETWEEN 0 AND 1000000000),
 orders_left bigint NOT NULL CHECK(orders_left BETWEEN 0 AND orders_total),
 gap_us bigint NOT NULL CHECK(gap_us BETWEEN 1 AND 86400000000),
 PRIMARY KEY(venue,egress,revision,account),
 UNIQUE(venue,egress,revision,account,uid),
 FOREIGN KEY(venue,egress,revision) REFERENCES venue_windows,
 FOREIGN KEY(venue,uid,account) REFERENCES venue_uids(venue,uid,account)
);

CREATE TABLE venue_rest_calls (
 ticket bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 venue text NOT NULL,
 egress text NOT NULL,
 revision bigint NOT NULL,
 batch text NOT NULL,
 account text NOT NULL,
 uid bigint NOT NULL,
 kind text NOT NULL,
 reference text NOT NULL,
 raw_cost bigint NOT NULL CHECK(raw_cost>0),
 weight_cost bigint NOT NULL CHECK(weight_cost>0),
 orders_cost bigint NOT NULL CHECK(orders_cost>=0),
 claimed_us bigint NOT NULL CHECK(claimed_us>0),
 next_us bigint NOT NULL CHECK(next_us=0 OR next_us>claimed_us),
 CHECK((kind='NEW' AND reference ~ '^[A-Za-z0-9_-]{1,36}$' AND orders_cost=1 AND next_us>0)
    OR (kind='TRIAL' AND reference ~ '^[A-Za-z0-9_-]{1,32}$' AND orders_cost=2 AND next_us>0)
    OR (kind IN ('LOOKUP','CANCEL','FILLS','BALANCE') AND reference='' AND orders_cost=0 AND next_us=0)),
 FOREIGN KEY(venue,egress,revision,batch) REFERENCES venue_windows(venue,egress,revision,batch),
 FOREIGN KEY(venue,egress,revision,account,uid) REFERENCES venue_window_accounts(venue,egress,revision,account,uid)
);
CREATE UNIQUE INDEX venue_once_per_uid ON venue_rest_calls(venue,uid,reference) WHERE reference<>'';
CREATE INDEX venue_last_send ON venue_rest_calls(venue,uid,ticket DESC) WHERE next_us>0;
CREATE TRIGGER venue_call_immutable BEFORE UPDATE OR DELETE ON venue_rest_calls FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- +goose StatementBegin
CREATE FUNCTION venue_window_now() RETURNS bigint LANGUAGE sql VOLATILE AS $$
 SELECT (extract(epoch FROM clock_timestamp())*1000000)::bigint
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE venue_egresses,venue_batches,venue_windows,venue_uids,venue_aliases,venue_window_accounts,venue_rest_calls IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM venue_egresses) OR EXISTS(SELECT FROM venue_uids) THEN
    RAISE EXCEPTION 'venue quota or batch evidence exists' USING ERRCODE='LP007';
 END IF;
END $$;
-- +goose StatementEnd
DROP FUNCTION venue_window_now();
ALTER TABLE venue_egresses DROP CONSTRAINT venue_current_window;
DROP TABLE venue_rest_calls,venue_window_accounts,venue_aliases,venue_uids,venue_windows,venue_batches,venue_egresses;
