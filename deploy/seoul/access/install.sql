-- Seoul synthetic deployment only. Requires the original five test identities.
BEGIN;
CREATE ROLE octologin LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT;
CREATE SCHEMA seoul_login;
REVOKE ALL ON SCHEMA seoul_login FROM PUBLIC;
CREATE TABLE seoul_login.accounts (
  entity_id text NOT NULL CHECK(entity_id='issuer'), principal text NOT NULL,
  mode text NOT NULL CHECK(mode IN ('optional','required','legacy','bound')),
  temporary_until timestamptz,
  PRIMARY KEY(entity_id,principal),
  FOREIGN KEY(entity_id,principal) REFERENCES public.access_users
);
INSERT INTO seoul_login.accounts(entity_id,principal,mode)
 SELECT entity_id, principal, CASE WHEN principal IN ('buyer','viewer') THEN 'optional' ELSE 'legacy' END
 FROM public.access_users WHERE entity_id='issuer' AND principal IN ('buyer','viewer','finance','dealer','observer');
DO $$ BEGIN
 IF (SELECT count(*) FROM seoul_login.accounts)<>5 THEN RAISE EXCEPTION 'not the Seoul test seed'; END IF;
END $$;
GRANT CONNECT ON DATABASE postgres TO octologin;
GRANT USAGE ON SCHEMA seoul_login,public TO octologin;
GRANT SELECT,INSERT,UPDATE ON seoul_login.accounts,access_users,access_limits TO octologin;
GRANT SELECT,INSERT,UPDATE,DELETE ON access_sessions TO octologin;
GRANT INSERT ON access_events,access_revisions TO octologin;
GRANT USAGE ON SEQUENCE access_events_id_seq TO octologin;
COMMIT;
