-- +goose Up
-- KYC drafts, submitted versions and account opening. A submitted version never
-- changes. A correction is a new version, so a late answer about an older one
-- has nothing left to change. All personal details are sealed.
CREATE TABLE kyc_drafts (
    entity_id text NOT NULL,
    application_id text NOT NULL CHECK (application_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    uid text NOT NULL,
    applicant_type text NOT NULL CHECK (applicant_type IN ('INDIVIDUAL', 'BUSINESS')),
    -- The version of the shared field matrix that the customer filled in.
    schema_version integer NOT NULL CHECK (schema_version > 0),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    payload_cipher bytea NOT NULL CHECK (octet_length(payload_cipher) BETWEEN 29 AND 327680),
    payload_key_version integer NOT NULL CHECK (payload_key_version > 0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, application_id),
    CONSTRAINT kyc_one_draft UNIQUE (entity_id, uid),
    UNIQUE (entity_id, uid, application_id),
    FOREIGN KEY (entity_id, uid) REFERENCES wallet_users (entity_id, uid)
);
CREATE TRIGGER kyc_drafts_clock BEFORE INSERT OR UPDATE ON kyc_drafts
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', '+updated_at');
CREATE TRIGGER kyc_drafts_columns BEFORE UPDATE OR DELETE ON kyc_drafts
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('applicant_type', 'schema_version', 'revision', 'payload_cipher', 'payload_key_version', 'updated_at');
CREATE TRIGGER kyc_drafts_revision BEFORE UPDATE ON kyc_drafts
    FOR EACH ROW EXECUTE FUNCTION wallet_next_revision('revision');

CREATE TABLE kyc_applications (
    entity_id text NOT NULL,
    application_id text NOT NULL,
    version bigint NOT NULL CHECK (version > 0),
    uid text NOT NULL,
    applicant_type text NOT NULL CHECK (applicant_type IN ('INDIVIDUAL', 'BUSINESS')),
    schema_version integer NOT NULL CHECK (schema_version > 0),
    client_submission_id text NOT NULL CHECK (client_submission_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- Keyed digest of the submitted content.
    content_hmac bytea NOT NULL CHECK (octet_length(content_hmac) = 32),
    content_hmac_key_version integer NOT NULL CHECK (content_hmac_key_version > 0),
    draft_revision bigint NOT NULL,
    payload_cipher bytea NOT NULL CHECK (octet_length(payload_cipher) BETWEEN 29 AND 327680),
    payload_key_version integer NOT NULL CHECK (payload_key_version > 0),
    -- Owners and documents arrive in the same transaction, exactly this many.
    owner_count integer NOT NULL CHECK (owner_count BETWEEN 0 AND 100),
    attachment_count integer NOT NULL CHECK (attachment_count BETWEEN 1 AND 500),
    -- To open the account, or to review a customer again who has one.
    purpose text NOT NULL DEFAULT 'OPENING' CHECK (purpose IN ('OPENING', 'RENEWAL')),
    -- Every change is the next revision and has the event with that number.
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    status text NOT NULL DEFAULT 'PENDING_INTERNAL' CHECK (status IN (
        'PENDING_INTERNAL', 'APPROVED_INTERNAL', 'REJECTED_INTERNAL', 'PENDING_KYC_VENDOR', 'APPROVED_KYC_VENDOR',
        'REJECTED_KYC_VENDOR', 'PENDING_VA_PROVIDER', 'REJECTED_VA_PROVIDER', 'VA_OPENED', 'ALLOCATING_ADDRESSES',
        'PROVISIONING_REVIEW', 'ACTIVE', 'SUSPENDED', 'CLOSED', 'RENEWED')),
    -- The provider takes no other attempt of this person. Until somebody releases
    -- it, the version counts as under way.
    refusal_final boolean NOT NULL DEFAULT false,
    released_by text CHECK (released_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    release_reference text CHECK (release_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    released_at timestamptz,
    submitted_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, application_id, version),
    UNIQUE (entity_id, uid, application_id, version),
    CONSTRAINT kyc_one_submission UNIQUE (entity_id, uid, client_submission_id),
    FOREIGN KEY (entity_id, uid, application_id) REFERENCES kyc_drafts (entity_id, uid, application_id),
    CONSTRAINT kyc_owners_for_business CHECK ((applicant_type = 'BUSINESS') = (owner_count > 0)),
    -- A renewal ends with the answer of the provider and never opens anything.
    CONSTRAINT kyc_purpose_path CHECK (CASE purpose WHEN 'OPENING' THEN status <> 'RENEWED'
        ELSE status IN ('PENDING_INTERNAL', 'APPROVED_INTERNAL', 'REJECTED_INTERNAL', 'PENDING_KYC_VENDOR', 'APPROVED_KYC_VENDOR',
            'REJECTED_KYC_VENDOR', 'CLOSED', 'RENEWED') END),
    CONSTRAINT kyc_final_refusal CHECK (NOT refusal_final OR status = 'REJECTED_KYC_VENDOR'),
    CONSTRAINT kyc_release CHECK (num_nonnulls(released_by, release_reference, released_at) = CASE WHEN refusal_final AND released_at IS NOT NULL THEN 3 ELSE 0 END)
);

-- A user has one version under way for each purpose. An open account also counts,
-- and so does a final refusal that nobody has released. The query KycUnderWay
-- says the same.
CREATE UNIQUE INDEX kyc_one_in_flight ON kyc_applications (entity_id, uid, purpose)
    WHERE status NOT IN ('REJECTED_INTERNAL', 'REJECTED_KYC_VENDOR', 'REJECTED_VA_PROVIDER', 'CLOSED', 'RENEWED')
       OR refusal_final AND released_at IS NULL;
-- Submit exactly the draft the customer last saw, from a verified address. Whoever
-- stops the user meanwhile waits for this, or is seen here.
-- +goose StatementBegin
CREATE FUNCTION kyc_submission() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    who wallet_users;
BEGIN
    SELECT * INTO who FROM wallet_users u WHERE u.entity_id = NEW.entity_id AND u.uid = NEW.uid FOR SHARE;
    IF who.email_verified_at IS NULL THEN
        RAISE EXCEPTION 'the address is not verified' USING ERRCODE = 'LP013';
    END IF;
    IF who.status <> 'ACTIVE' THEN
        RAISE EXCEPTION 'the user is stopped' USING ERRCODE = 'LP013';
    END IF;
    PERFORM FROM kyc_drafts d WHERE d.entity_id = NEW.entity_id AND d.application_id = NEW.application_id
        AND d.revision = NEW.draft_revision AND d.applicant_type = NEW.applicant_type
        AND d.schema_version = NEW.schema_version FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'the draft has changed since' USING ERRCODE = 'LP013';
    END IF;
    -- An account that was opened stays open or suspended, so nothing is locked.
    IF NEW.purpose = 'RENEWAL' AND NOT EXISTS (SELECT FROM kyc_applications a WHERE a.entity_id = NEW.entity_id AND a.uid = NEW.uid
        AND a.purpose = 'OPENING' AND a.status IN ('ACTIVE', 'SUSPENDED')) THEN
        RAISE EXCEPTION 'only an open account can be renewed' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER kyc_applications_clock BEFORE INSERT OR UPDATE ON kyc_applications
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('submitted_at', 'released_at', '+status_at');
CREATE TRIGGER kyc_applications_columns BEFORE UPDATE OR DELETE ON kyc_applications
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('revision', 'status', 'refusal_final', 'released_by', 'release_reference', 'released_at', 'status_at');
CREATE TRIGGER kyc_applications_revision BEFORE UPDATE ON kyc_applications
    FOR EACH ROW EXECUTE FUNCTION wallet_next_revision('revision');
CREATE TRIGGER kyc_applications_once_refused BEFORE UPDATE ON kyc_applications
    FOR EACH ROW WHEN (OLD.status = 'REJECTED_KYC_VENDOR' AND NEW.refusal_final <> OLD.refusal_final) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER kyc_applications_once_released BEFORE UPDATE OF released_by, release_reference, released_at ON kyc_applications
    FOR EACH ROW WHEN (OLD.released_at IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER kyc_applications_version BEFORE INSERT ON kyc_applications
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('version', 'entity_id', 'application_id');
CREATE TRIGGER kyc_applications_draft BEFORE INSERT ON kyc_applications
    FOR EACH ROW EXECUTE FUNCTION kyc_submission();
CREATE TRIGGER kyc_applications_state BEFORE INSERT OR UPDATE ON kyc_applications
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'PENDING_INTERNAL',
        'PENDING_INTERNAL>APPROVED_INTERNAL', 'PENDING_INTERNAL>REJECTED_INTERNAL', 'APPROVED_INTERNAL>PENDING_KYC_VENDOR',
        'PENDING_KYC_VENDOR>APPROVED_KYC_VENDOR', 'PENDING_KYC_VENDOR>REJECTED_KYC_VENDOR', 'APPROVED_KYC_VENDOR>PENDING_VA_PROVIDER', 'PENDING_VA_PROVIDER>VA_OPENED',
        'PENDING_VA_PROVIDER>REJECTED_VA_PROVIDER', 'VA_OPENED>ALLOCATING_ADDRESSES', 'ALLOCATING_ADDRESSES>PROVISIONING_REVIEW',
        'ALLOCATING_ADDRESSES>ACTIVE', 'ACTIVE>SUSPENDED', 'SUSPENDED>ACTIVE', 'VA_OPENED>PROVISIONING_REVIEW', 'APPROVED_KYC_VENDOR>RENEWED',
        'APPROVED_INTERNAL>CLOSED', 'PENDING_KYC_VENDOR>CLOSED', 'APPROVED_KYC_VENDOR>CLOSED', 'VA_OPENED>CLOSED', 'PROVISIONING_REVIEW>CLOSED');

-- Nobody can go on from PROVISIONING_REVIEW yet, because that also resets the
-- steps of the addresses. It can be closed.

-- Whoever closes an application has to know what became of every request. The
-- one who claims a step holds the application, so neither can miss the other.
-- +goose StatementBegin
CREATE FUNCTION kyc_nothing_sent() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT FROM wallet_provisioning_steps s WHERE s.entity_id = NEW.entity_id AND s.application_id = NEW.application_id
        AND s.version = NEW.version AND s.status IN ('SENDING', 'UNKNOWN')) THEN
        RAISE EXCEPTION 'a request to a provider is still open' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER kyc_applications_nothing_sent BEFORE UPDATE OF status ON kyc_applications
    FOR EACH ROW WHEN (NEW.status = 'CLOSED') EXECUTE FUNCTION kyc_nothing_sent();
-- Two answers of the provider contradict each other. Until a person has looked,
-- the application neither ends with one of them nor goes on, and a suspended
-- customer stays suspended, whichever of his versions it is about.
-- +goose StatementBegin
CREATE FUNCTION kyc_undisputed() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    known text;
BEGIN
    -- Whoever marks it right now is waited for, so the mark is read after that.
    SELECT s.error_code INTO known FROM wallet_provisioning_steps s WHERE s.entity_id = NEW.entity_id AND s.application_id = NEW.application_id
        AND s.version = NEW.version AND s.step = 'KYC_SUBMIT' FOR SHARE;
    IF known = 'DIVERGENT' OR NEW.status = 'ACTIVE' AND EXISTS (SELECT FROM wallet_provisioning_steps s JOIN kyc_applications a USING (entity_id, application_id, version)
        WHERE a.entity_id = NEW.entity_id AND a.uid = NEW.uid AND a.status <> 'CLOSED' AND s.step = 'KYC_SUBMIT' AND s.error_code = 'DIVERGENT') THEN
        RAISE EXCEPTION 'the answers of the provider contradict each other' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER kyc_applications_undisputed BEFORE UPDATE OF status ON kyc_applications
    FOR EACH ROW WHEN (NEW.status <> OLD.status AND (NEW.status IN ('APPROVED_KYC_VENDOR', 'REJECTED_KYC_VENDOR', 'RENEWED', 'PENDING_VA_PROVIDER', 'ALLOCATING_ADDRESSES')
        OR NEW.status = 'ACTIVE')) EXECUTE FUNCTION kyc_undisputed();

CREATE TABLE kyc_beneficial_owners (
    entity_id text NOT NULL,
    application_id text NOT NULL,
    version bigint NOT NULL,
    owner_id text NOT NULL CHECK (owner_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
    details_cipher bytea NOT NULL CHECK (octet_length(details_cipher) BETWEEN 29 AND 65536),
    details_key_version integer NOT NULL CHECK (details_key_version > 0),
    -- The person directly responsible for the business.
    principal boolean NOT NULL,
    ownership_percent numeric CHECK (ownership_percent BETWEEN 25 AND 100 AND scale(ownership_percent) <= 2),
    controls boolean NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, application_id, version, owner_id),
    FOREIGN KEY (entity_id, application_id, version) REFERENCES kyc_applications (entity_id, application_id, version),
    CONSTRAINT kyc_owner_reason CHECK (principal OR controls OR ownership_percent IS NOT NULL)
);

-- The customer chooses the numbers of documents and owners, and they appear in
-- addresses and logs. Only a UUID is accepted, or somebody would use the number
-- of a passport. Two customers may choose the same one without learning of it.
CREATE TABLE kyc_attachments (
    entity_id text NOT NULL,
    uid text NOT NULL,
    attachment_id text NOT NULL CHECK (attachment_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
    slot text NOT NULL CHECK (slot ~ '^[a-z][A-Za-z0-9]{0,63}$'),
    -- The owner this document describes, or nothing for the applicant.
    owner_id text CHECK (owner_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
    media_type text NOT NULL CHECK (media_type IN ('image/jpeg', 'image/png', 'application/pdf')),
    size_bytes integer NOT NULL CHECK (size_bytes BETWEEN 1 AND 5242880),
    -- Of the file as the customer sent it. The store keeps its own digest of
    -- the sealed object.
    content_sha256 bytea NOT NULL CHECK (octet_length(content_sha256) = 32),
    object_key text NOT NULL CHECK (object_key ~ '^[a-zA-Z0-9][a-zA-Z0-9_./-]{0,255}$' AND object_key !~ '[.][.]'),
    -- The key of this one object, sealed. Another wallet key replaces only this.
    dek_cipher bytea NOT NULL CHECK (octet_length(dek_cipher) BETWEEN 60 AND 128),
    dek_key_version integer NOT NULL CHECK (dek_key_version > 0),
    scan_status text NOT NULL DEFAULT 'QUARANTINED' CHECK (scan_status IN ('QUARANTINED', 'CLEAN', 'REJECTED')),
    -- Which engine decided, and with which signatures.
    scan_report text CHECK (scan_report ~ '^[a-zA-Z0-9][a-zA-Z0-9 _.:/-]{0,255}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    scanned_at timestamptz,
    -- Replaced or taken back by the customer. A submitted version keeps it.
    detached_at timestamptz,
    deleted_at timestamptz,
    -- The object itself is gone from the store.
    purged_at timestamptz,
    PRIMARY KEY (entity_id, uid, attachment_id),
    CONSTRAINT kyc_one_object UNIQUE (object_key),
    FOREIGN KEY (entity_id, uid) REFERENCES wallet_users (entity_id, uid),
    CONSTRAINT kyc_attachment_scanned CHECK ((scan_status = 'QUARANTINED') = (scanned_at IS NULL) AND (scanned_at IS NULL) = (scan_report IS NULL)),
    CONSTRAINT kyc_attachment_owner CHECK ((slot = 'ownerId') = (owner_id IS NOT NULL)),
    CONSTRAINT kyc_attachment_gone CHECK ((deleted_at IS NULL OR detached_at IS NOT NULL)
        AND (purged_at IS NULL OR deleted_at IS NOT NULL OR scan_status = 'REJECTED'))
);
-- One document at a time for each purpose. The next one replaces it.
CREATE UNIQUE INDEX kyc_one_current_document ON kyc_attachments (entity_id, uid, slot, coalesce(owner_id, '')) WHERE detached_at IS NULL;

ALTER TABLE wallet_recoveries ADD CONSTRAINT wallet_recovery_document FOREIGN KEY (entity_id, uid, attachment_id)
    REFERENCES kyc_attachments (entity_id, uid, attachment_id),
    ADD CONSTRAINT wallet_recovery_version FOREIGN KEY (entity_id, uid, review_application, review_version)
    REFERENCES kyc_applications (entity_id, uid, application_id, version);
CREATE TABLE kyc_application_attachments (
    entity_id text NOT NULL,
    application_id text NOT NULL,
    version bigint NOT NULL,
    uid text NOT NULL,
    attachment_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, application_id, version, attachment_id),
    -- Both references carry the user, so nobody can submit another
    -- customer's document.
    CONSTRAINT kyc_binding_application FOREIGN KEY (entity_id, uid, application_id, version)
        REFERENCES kyc_applications (entity_id, uid, application_id, version),
    CONSTRAINT kyc_binding_attachment FOREIGN KEY (entity_id, uid, attachment_id)
        REFERENCES kyc_attachments (entity_id, uid, attachment_id)
);

-- Lock the document, so that it cannot be deleted while it is being submitted.
-- +goose StatementBegin
CREATE FUNCTION kyc_bind_attachment() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    doc kyc_attachments;
BEGIN
    SELECT * INTO doc FROM kyc_attachments
    WHERE entity_id = NEW.entity_id AND uid = NEW.uid AND attachment_id = NEW.attachment_id FOR SHARE;
    IF doc.scan_status <> 'CLEAN' OR doc.detached_at IS NOT NULL OR doc.slot = 'recoveryIdentity' THEN
        RAISE EXCEPTION 'this document cannot be submitted' USING ERRCODE = 'LP013';
    END IF;
    IF doc.owner_id IS NOT NULL AND NOT EXISTS (
        SELECT FROM kyc_beneficial_owners o WHERE o.entity_id = NEW.entity_id AND o.application_id = NEW.application_id
          AND o.version = NEW.version AND o.owner_id = doc.owner_id
    ) THEN
        RAISE EXCEPTION 'this document belongs to an unlisted owner' USING ERRCODE = 'LP014';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION kyc_keep_attachment() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT FROM kyc_application_attachments b WHERE b.entity_id = NEW.entity_id AND b.uid = NEW.uid AND b.attachment_id = NEW.attachment_id)
       OR EXISTS (SELECT FROM wallet_recoveries r WHERE r.entity_id = NEW.entity_id AND r.uid = NEW.uid AND r.attachment_id = NEW.attachment_id) THEN
        RAISE EXCEPTION 'a submitted document must be kept' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- Whoever releases an account has read the document, and nobody may read one that
-- has not passed the scanner. The result of a scan is final.
-- +goose StatementBegin
CREATE FUNCTION wallet_recovery_checked() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT FROM kyc_attachments a WHERE a.entity_id = NEW.entity_id AND a.uid = NEW.uid
        AND a.attachment_id = NEW.attachment_id AND a.scan_status = 'CLEAN') THEN
        RAISE EXCEPTION 'the document of this recovery is not checked' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_recoveries_checked BEFORE UPDATE OF status ON wallet_recoveries
    FOR EACH ROW WHEN (NEW.status = 'APPROVED' AND NEW.attachment_id IS NOT NULL) EXECUTE FUNCTION wallet_recovery_checked();

-- The parts are counted when the version is committed. One more part later
-- would exceed the count.
-- +goose StatementBegin
CREATE FUNCTION kyc_sealed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (
        SELECT FROM kyc_applications a WHERE a.entity_id = NEW.entity_id AND a.application_id = NEW.application_id AND a.version = NEW.version
          AND a.owner_count = (SELECT count(*) FROM kyc_beneficial_owners o
              WHERE o.entity_id = a.entity_id AND o.application_id = a.application_id AND o.version = a.version)
          AND a.attachment_count = (SELECT count(*) FROM kyc_application_attachments b
              WHERE b.entity_id = a.entity_id AND b.application_id = a.application_id AND b.version = a.version)
    ) THEN
        RAISE EXCEPTION 'the submitted version is incomplete or already closed' USING ERRCODE = 'LP016';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE CONSTRAINT TRIGGER kyc_applications_sealed AFTER INSERT ON kyc_applications
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION kyc_sealed();
CREATE CONSTRAINT TRIGGER kyc_beneficial_owners_sealed AFTER INSERT ON kyc_beneficial_owners
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION kyc_sealed();
CREATE CONSTRAINT TRIGGER kyc_application_attachments_sealed AFTER INSERT ON kyc_application_attachments
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION kyc_sealed();
CREATE TRIGGER kyc_beneficial_owners_clock BEFORE INSERT ON kyc_beneficial_owners
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
-- Nothing of an owner ever changes but the key of the sealed details.
CREATE TRIGGER kyc_beneficial_owners_columns BEFORE UPDATE OR DELETE ON kyc_beneficial_owners
    FOR EACH ROW EXECUTE FUNCTION wallet_columns();
CREATE TRIGGER kyc_application_attachments_clock BEFORE INSERT ON kyc_application_attachments
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER kyc_application_attachments_bind BEFORE INSERT ON kyc_application_attachments
    FOR EACH ROW EXECUTE FUNCTION kyc_bind_attachment();
CREATE TRIGGER kyc_application_attachments_facts BEFORE UPDATE OR DELETE ON kyc_application_attachments
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER kyc_attachments_clock BEFORE INSERT OR UPDATE ON kyc_attachments
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', 'scanned_at', 'detached_at', 'deleted_at', 'purged_at');
CREATE TRIGGER kyc_attachments_columns BEFORE UPDATE OR DELETE ON kyc_attachments
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('scan_status', 'scan_report', 'scanned_at', 'detached_at', 'deleted_at', 'purged_at');
CREATE TRIGGER kyc_attachments_state BEFORE INSERT OR UPDATE ON kyc_attachments
    FOR EACH ROW EXECUTE FUNCTION wallet_state('scan_status', 'QUARANTINED',
        'QUARANTINED>CLEAN', 'QUARANTINED>REJECTED');
CREATE TRIGGER kyc_attachments_once_scan_report BEFORE UPDATE OF scan_report ON kyc_attachments
    FOR EACH ROW WHEN (OLD.scan_report IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER kyc_attachments_once_detached_at BEFORE UPDATE OF detached_at ON kyc_attachments
    FOR EACH ROW WHEN (OLD.detached_at IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER kyc_attachments_once_purged_at BEFORE UPDATE OF purged_at ON kyc_attachments
    FOR EACH ROW WHEN (OLD.purged_at IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER kyc_attachments_once_deleted_at BEFORE UPDATE OF deleted_at ON kyc_attachments
    FOR EACH ROW WHEN (OLD.deleted_at IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER kyc_attachments_keep BEFORE UPDATE OF deleted_at ON kyc_attachments
    FOR EACH ROW EXECUTE FUNCTION kyc_keep_attachment();

-- An event continues the state that the one before it left. Arguments: the state
-- before the first event, or nothing for none, then the columns that name the
-- record. The events of a record are numbered by the column revision.
-- +goose StatementBegin
CREATE FUNCTION wallet_event_chain() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    last text;
    same text := (SELECT string_agg(format('v.%1$I = ($1).%1$I', k), ' AND ') FROM unnest(TG_ARGV[1:]) k);
BEGIN
    EXECUTE format('SELECT v.to_status FROM %s v WHERE v.entity_id = ($1).entity_id AND v.revision = ($1).revision - 1 AND %s', TG_RELID::regclass, same)
        INTO last USING NEW;
    IF NEW.from_status IS DISTINCT FROM coalesce(last, nullif(TG_ARGV[0], '')) THEN
        RAISE EXCEPTION 'the event does not continue the last state' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- Lifting a suspension and releasing a final refusal loosen what protects others,
-- so two people agree. The first one opens this review and changes nothing else.
-- Each keeps a number and a sealed reason. Whether these are the right actions for
-- two still has to be confirmed by the compliance officer.
CREATE TABLE kyc_paired_reviews (
    entity_id text NOT NULL,
    -- The number of the request that has opened it.
    review_id text NOT NULL CHECK (review_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    application_id text NOT NULL,
    version bigint NOT NULL,
    kind text NOT NULL CHECK (kind IN ('RESUME', 'RELEASE')),
    -- Of the application, as both of them have seen it.
    revision bigint NOT NULL CHECK (revision > 0),
    status text NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'APPROVED', 'REJECTED')),
    -- Permanent numbers of the staff, in one spelling only.
    proposed_by text NOT NULL CHECK (proposed_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    reason_code text NOT NULL CHECK (reason_code ~ '^[A-Z][A-Z0-9_]{0,63}$'),
    reference text NOT NULL CHECK (reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- Never empty: nothing at all seals to 28 bytes.
    reason_cipher bytea NOT NULL CHECK (octet_length(reason_cipher) BETWEEN 29 AND 8192),
    reason_key_version integer NOT NULL CHECK (reason_key_version > 0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    -- A review that ends by itself was decided by the system.
    decided_by text CHECK (decided_by ~ '^(system:)?[a-z0-9][a-z0-9_.-]{0,119}$'),
    decision_request text CHECK (decision_request ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    decision_code text CHECK (decision_code ~ '^[A-Z][A-Z0-9_]{0,63}$'),
    decision_reference text CHECK (decision_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    decision_cipher bytea CHECK (octet_length(decision_cipher) BETWEEN 29 AND 8192),
    decision_key_version integer CHECK (decision_key_version > 0),
    decided_at timestamptz,
    PRIMARY KEY (entity_id, review_id),
    FOREIGN KEY (entity_id, application_id, version) REFERENCES kyc_applications (entity_id, application_id, version),
    CONSTRAINT kyc_pair_request UNIQUE (entity_id, decision_request),
    -- Two people agree. One is enough to refuse, also the first one.
    CONSTRAINT kyc_pair_two_people CHECK (status <> 'APPROVED' OR coalesce(decided_by <> proposed_by, false)),
    CONSTRAINT kyc_pair_decision CHECK (CASE
        WHEN status = 'PENDING' THEN num_nonnulls(decided_by, decision_request, decision_code, decision_reference, decision_cipher, decision_key_version, decided_at) = 0
        WHEN left(decided_by, 7) = 'system:' THEN status = 'REJECTED' AND decided_at IS NOT NULL AND num_nonnulls(decision_code, decision_reference, decision_cipher, decision_key_version) = 0
        ELSE num_nonnulls(decided_by, decision_request, decision_code, decision_reference, decision_cipher, decision_key_version, decided_at) = 7 END),
    -- What was agreed a week ago may not hold any more. The system ends nothing earlier.
    CONSTRAINT kyc_pair_in_time CHECK (CASE WHEN status = 'APPROVED' THEN decided_at < created_at + interval '168 hours'
        WHEN left(decided_by, 7) = 'system:' THEN decided_at >= created_at + interval '168 hours' ELSE true END)
);
CREATE UNIQUE INDEX kyc_pair_pending ON kyc_paired_reviews (entity_id, application_id, version, kind) WHERE status = 'PENDING';

-- Whoever opens it holds the version, which has to be where the action applies.
-- +goose StatementBegin
CREATE FUNCTION kyc_pair_opened() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM FROM kyc_applications a WHERE a.entity_id = NEW.entity_id AND a.application_id = NEW.application_id AND a.version = NEW.version AND a.revision = NEW.revision
        AND CASE NEW.kind WHEN 'RESUME' THEN a.status = 'SUSPENDED' ELSE a.refusal_final AND a.released_at IS NULL END FOR SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'there is nothing to agree on' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER kyc_paired_reviews_clock BEFORE INSERT OR UPDATE ON kyc_paired_reviews
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', 'decided_at');
CREATE TRIGGER kyc_paired_reviews_columns BEFORE UPDATE OR DELETE ON kyc_paired_reviews
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('status', 'decided_by', 'decision_request', 'decision_code', 'decision_reference', 'decision_cipher', 'decision_key_version', 'decided_at');
CREATE TRIGGER kyc_paired_reviews_once BEFORE UPDATE ON kyc_paired_reviews
    FOR EACH ROW WHEN (OLD.status <> 'PENDING' AND NOT wallet_rotates(to_jsonb(OLD), to_jsonb(NEW))) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER kyc_paired_reviews_state BEFORE INSERT OR UPDATE ON kyc_paired_reviews
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'PENDING', 'PENDING>APPROVED', 'PENDING>REJECTED');
CREATE TRIGGER kyc_paired_reviews_opened BEFORE INSERT ON kyc_paired_reviews
    FOR EACH ROW EXECUTE FUNCTION kyc_pair_opened();

CREATE TABLE kyc_review_events (
    event_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    application_id text NOT NULL,
    version bigint NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    actor text NOT NULL CHECK (actor ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    source text NOT NULL CHECK (source IN ('CUSTOMER', 'OPERATOR', 'KYC_VENDOR', 'VA_PROVIDER', 'SYSTEM')),
    from_status text NOT NULL CHECK (from_status ~ '^[A-Z][A-Z_]{0,63}$'),
    to_status text NOT NULL CHECK (to_status ~ '^[A-Z][A-Z_]{0,63}$'),
    -- The retired word is what approvals had while nobody could look at the documents.
    reason_code text NOT NULL DEFAULT '' CHECK (reason_code ~ '^([A-Z][A-Z0-9_]{0,63})?$') CONSTRAINT kyc_review_viewed CHECK (reason_code <> 'ATTACHMENTS_NOT_VIEWED'),
    -- What the customer reads. Personal remarks belong in the sealed note.
    customer_reason text NOT NULL DEFAULT '' CHECK (length(customer_reason) <= 500),
    -- What a person decided with: the number of the request, so that a repeated
    -- one is known, and the case that says why.
    request_id text CHECK (request_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    reference text CHECK (reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    note_cipher bytea CHECK (octet_length(note_cipher) BETWEEN 29 AND 8192),
    note_key_version integer CHECK (note_key_version > 0),
    -- The agreement of two people, for what one alone may not do.
    paired_review text,
    -- What somebody has confirmed before an approval, and by which list.
    checklist_version bigint CHECK (checklist_version > 0),
    checklist_items text CHECK (checklist_items ~ '^[a-z][a-zA-Z0-9]{0,39}(,[a-z][a-zA-Z0-9]{0,39}){0,29}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT kyc_review_checklist CHECK (num_nonnulls(checklist_version, checklist_items) = CASE to_status WHEN 'APPROVED_INTERNAL' THEN 2 ELSE 0 END),
    FOREIGN KEY (entity_id, application_id, version) REFERENCES kyc_applications (entity_id, application_id, version),
    FOREIGN KEY (entity_id, paired_review) REFERENCES kyc_paired_reviews (entity_id, review_id),
    CONSTRAINT kyc_review_paired CHECK ((paired_review IS NOT NULL) = (source = 'OPERATOR'
        AND from_status || '>' || to_status IN ('SUSPENDED>ACTIVE', 'REJECTED_KYC_VENDOR>REJECTED_KYC_VENDOR'))),
    CONSTRAINT kyc_review_once UNIQUE (entity_id, application_id, version, revision),
    CONSTRAINT kyc_review_request UNIQUE (entity_id, request_id),
    CONSTRAINT kyc_review_person CHECK (source <> 'OPERATOR' OR actor ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    CONSTRAINT kyc_rejection_reason CHECK (left(to_status, 8) <> 'REJECTED' OR from_status = to_status OR btrim(customer_reason) <> ''),
    -- Who may do what. An event is one move, or it would hide the states between.
    -- An operator also releases a final refusal and lets a failed request go
    -- again. Neither changes the status.
    CONSTRAINT kyc_review_move CHECK (from_status || '>' || to_status = ANY (CASE source
        WHEN 'CUSTOMER' THEN ARRAY['UNSUBMITTED>PENDING_INTERNAL']
        WHEN 'KYC_VENDOR' THEN ARRAY['PENDING_KYC_VENDOR>APPROVED_KYC_VENDOR', 'PENDING_KYC_VENDOR>REJECTED_KYC_VENDOR']
        WHEN 'VA_PROVIDER' THEN ARRAY['PENDING_VA_PROVIDER>VA_OPENED', 'PENDING_VA_PROVIDER>REJECTED_VA_PROVIDER']
        WHEN 'OPERATOR' THEN ARRAY['PENDING_INTERNAL>APPROVED_INTERNAL', 'PENDING_INTERNAL>REJECTED_INTERNAL', 'ACTIVE>SUSPENDED', 'SUSPENDED>ACTIVE',
            'VA_OPENED>PROVISIONING_REVIEW', 'APPROVED_INTERNAL>CLOSED', 'PENDING_KYC_VENDOR>CLOSED', 'APPROVED_KYC_VENDOR>CLOSED',
            'VA_OPENED>CLOSED', 'PROVISIONING_REVIEW>CLOSED', 'REJECTED_KYC_VENDOR>REJECTED_KYC_VENDOR', 'PENDING_KYC_VENDOR>PENDING_KYC_VENDOR']
        WHEN 'SYSTEM' THEN ARRAY['APPROVED_INTERNAL>PENDING_KYC_VENDOR', 'APPROVED_KYC_VENDOR>PENDING_VA_PROVIDER', 'APPROVED_KYC_VENDOR>RENEWED',
            'VA_OPENED>ALLOCATING_ADDRESSES', 'ALLOCATING_ADDRESSES>PROVISIONING_REVIEW', 'ALLOCATING_ADDRESSES>ACTIVE']
        END)),
    -- An approval needs no reason of its own. Everything else does.
    CONSTRAINT kyc_review_basis CHECK (num_nonnulls(request_id, reference) = CASE source WHEN 'OPERATOR' THEN 2 ELSE 0 END
        AND (source <> 'OPERATOR' OR to_status = 'APPROVED_INTERNAL' OR reason_code <> '')),
    CONSTRAINT kyc_note_key CHECK ((note_cipher IS NULL) = (note_key_version IS NULL))
);
CREATE TRIGGER kyc_review_events_clock BEFORE INSERT ON kyc_review_events
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER kyc_review_events_version BEFORE INSERT ON kyc_review_events
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('revision', 'entity_id', 'application_id', 'version');
CREATE TRIGGER kyc_review_events_chain BEFORE INSERT ON kyc_review_events
    FOR EACH ROW EXECUTE FUNCTION wallet_event_chain('UNSUBMITTED', 'application_id', 'version');
CREATE TRIGGER kyc_review_events_columns BEFORE UPDATE OR DELETE ON kyc_review_events
    FOR EACH ROW EXECUTE FUNCTION wallet_columns();

-- The event is what the second person has agreed to, by the same request.
-- +goose StatementBegin
CREATE FUNCTION kyc_review_agreed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM FROM kyc_paired_reviews p WHERE p.entity_id = NEW.entity_id AND p.review_id = NEW.paired_review AND p.status = 'APPROVED'
        AND (p.application_id, p.version, p.revision + 1) = (NEW.application_id, NEW.version, NEW.revision)
        AND p.kind = CASE NEW.from_status WHEN 'SUSPENDED' THEN 'RESUME' ELSE 'RELEASE' END
        AND (p.decided_by, p.decision_request, p.decision_code, p.decision_reference) = (NEW.actor, NEW.request_id, NEW.reason_code, NEW.reference);
    IF NOT FOUND THEN
        RAISE EXCEPTION 'two people have not agreed on this' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER kyc_review_events_agreed BEFORE INSERT ON kyc_review_events
    FOR EACH ROW WHEN (NEW.paired_review IS NOT NULL) EXECUTE FUNCTION kyc_review_agreed();

-- Nor does an agreement stand alone. Runs at commit.
-- +goose StatementBegin
CREATE FUNCTION kyc_pair_carried() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT FROM kyc_review_events e WHERE e.entity_id = NEW.entity_id AND e.application_id = NEW.application_id AND e.version = NEW.version
        AND e.revision = NEW.revision + 1 AND e.paired_review = NEW.review_id) THEN
        RAISE EXCEPTION 'an agreement needs its event' USING ERRCODE = 'LP016';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER kyc_paired_reviews_carried AFTER UPDATE ON kyc_paired_reviews
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.status = 'APPROVED' AND OLD.status = 'PENDING') EXECUTE FUNCTION kyc_pair_carried();

-- Runs at commit for the version and its events. The provider has judged nothing
-- that it was never sent.
-- +goose StatementBegin
CREATE FUNCTION kyc_history() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    head kyc_applications;
BEGIN
    SELECT * INTO STRICT head FROM kyc_applications
    WHERE entity_id = NEW.entity_id AND application_id = NEW.application_id AND version = NEW.version;
    IF TG_TABLE_NAME = 'kyc_applications' THEN
        -- A final refusal is released by the person and for the case of the event.
        PERFORM FROM kyc_review_events e WHERE e.entity_id = NEW.entity_id AND e.application_id = NEW.application_id AND e.version = NEW.version
            AND e.revision = NEW.revision AND e.to_status = NEW.status AND CASE e.from_status WHEN 'REJECTED_KYC_VENDOR'
                THEN (e.actor, e.reference) IS NOT DISTINCT FROM (NEW.released_by, NEW.release_reference) ELSE NEW.released_by IS NULL END;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'every change of an application needs its event' USING ERRCODE = 'LP016';
        END IF;
    END IF;
    IF (SELECT max(e.revision) FROM kyc_review_events e
        WHERE e.entity_id = head.entity_id AND e.application_id = head.application_id AND e.version = head.version) > head.revision THEN
        RAISE EXCEPTION 'an event of an application needs its change' USING ERRCODE = 'LP016';
    END IF;
    IF head.status NOT IN ('PENDING_INTERNAL', 'REJECTED_INTERNAL') AND NOT EXISTS (
        SELECT FROM wallet_provisioning_steps s WHERE s.entity_id = head.entity_id AND s.application_id = head.application_id AND s.version = head.version
          AND s.step = 'KYC_SUBMIT' AND (s.status = 'DONE' OR head.status IN ('APPROVED_INTERNAL', 'PENDING_KYC_VENDOR', 'CLOSED'))
    ) THEN
        RAISE EXCEPTION 'the application is ahead of its request to the provider' USING ERRCODE = 'LP016';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER kyc_applications_history AFTER INSERT OR UPDATE ON kyc_applications
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION kyc_history();
CREATE CONSTRAINT TRIGGER kyc_review_events_history AFTER INSERT ON kyc_review_events
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION kyc_history();

-- Everybody who has opened a document of a customer, and for what. A worker hands
-- it to the provider under the number of its request. A person names the case, and
-- the common records keep the command with this number.
CREATE TABLE kyc_attachment_views (
    view_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    uid text NOT NULL,
    attachment_id text NOT NULL,
    -- The version that it was opened with. The document of a recovery belongs to none.
    application_id text CHECK (application_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    version bigint CHECK (version > 0),
    recovery_id text CHECK (recovery_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    viewer text NOT NULL CHECK (viewer ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    purpose text NOT NULL CHECK (purpose IN ('KYC_SUBMIT', 'INITIAL_REVIEW', 'RECHECK', 'RECOVERY_REVIEW')),
    request_id text NOT NULL CHECK (request_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    reference text CHECK (reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    page integer CHECK (page > 0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    -- How many pages there are, once this one was drawn. Until then nobody has seen it.
    pages integer CHECK (pages > 0),
    shown_at timestamptz,
    operation_id text GENERATED ALWAYS AS (CASE WHEN purpose <> 'KYC_SUBMIT' THEN request_id END) STORED,
    FOREIGN KEY (entity_id, uid, attachment_id) REFERENCES kyc_attachments (entity_id, uid, attachment_id),
    CONSTRAINT kyc_view_version FOREIGN KEY (entity_id, application_id, version, attachment_id) REFERENCES kyc_application_attachments (entity_id, application_id, version, attachment_id),
    CONSTRAINT kyc_view_recovery FOREIGN KEY (entity_id, recovery_id) REFERENCES wallet_recoveries (entity_id, recovery_id),
    CONSTRAINT kyc_view_command FOREIGN KEY (entity_id, operation_id) REFERENCES ops_commands (entity_id, operation_id),
    CONSTRAINT kyc_view_once UNIQUE (entity_id, operation_id),
    CONSTRAINT kyc_view_of CHECK ((recovery_id IS NOT NULL) = (purpose = 'RECOVERY_REVIEW') AND (application_id IS NULL) = (version IS NULL) AND num_nonnulls(application_id, recovery_id) > 0),
    CONSTRAINT kyc_view_person CHECK (num_nonnulls(reference, page) = CASE purpose WHEN 'KYC_SUBMIT' THEN 0 ELSE 2 END),
    CONSTRAINT kyc_view_shown CHECK ((pages IS NULL) = (shown_at IS NULL) AND (pages IS NULL OR page IS NOT NULL AND page <= pages))
);
CREATE INDEX kyc_attachment_views_document ON kyc_attachment_views (entity_id, uid, attachment_id, view_id DESC);
CREATE INDEX kyc_attachment_views_person ON kyc_attachment_views (entity_id, viewer, created_at) WHERE operation_id IS NOT NULL;
CREATE TRIGGER kyc_attachment_views_clock BEFORE INSERT OR UPDATE ON kyc_attachment_views
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', 'shown_at');
-- The last one is computed after the triggers, so here it always looks different.
CREATE TRIGGER kyc_attachment_views_columns BEFORE UPDATE OR DELETE ON kyc_attachment_views
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('pages', 'shown_at', 'operation_id');
CREATE TRIGGER kyc_attachment_views_once_shown_at BEFORE UPDATE ON kyc_attachment_views
    FOR EACH ROW WHEN (OLD.shown_at IS NOT NULL) EXECUTE FUNCTION wallet_once();

-- Nobody opens what the scanner has not passed, or what is gone. The document of a
-- recovery is its own one, or one of the application that it is compared with.
-- +goose StatementBegin
CREATE FUNCTION kyc_view_allowed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM FROM kyc_attachments a WHERE a.entity_id = NEW.entity_id AND a.uid = NEW.uid AND a.attachment_id = NEW.attachment_id
        AND a.scan_status = 'CLEAN' AND a.purged_at IS NULL FOR SHARE;
    IF NOT FOUND OR NEW.shown_at IS NOT NULL THEN
        RAISE EXCEPTION 'this document cannot be opened' USING ERRCODE = 'LP013';
    END IF;
    IF NEW.recovery_id IS NOT NULL AND NOT EXISTS (SELECT FROM wallet_recoveries r WHERE r.entity_id = NEW.entity_id AND r.recovery_id = NEW.recovery_id
        AND r.uid = NEW.uid AND r.status = 'PENDING_REVIEW' AND (NEW.application_id IS NOT NULL OR r.attachment_id = NEW.attachment_id)) THEN
        RAISE EXCEPTION 'this document is not part of the recovery' USING ERRCODE = 'LP014';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER kyc_attachment_views_allowed BEFORE INSERT ON kyc_attachment_views
    FOR EACH ROW EXECUTE FUNCTION kyc_view_allowed();

-- Everybody who has seen a part of an application in full. Which part, not what it says.
CREATE TABLE kyc_field_views (
    view_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    application_id text NOT NULL,
    version bigint NOT NULL,
    -- One owner of a business, or nothing for the applicant.
    owner_id text,
    section text NOT NULL CHECK (section ~ '^[A-Z]{1,40}$'),
    viewer text NOT NULL CHECK (viewer ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    purpose text NOT NULL CHECK (purpose IN ('INITIAL_REVIEW', 'RECHECK')),
    request_id text NOT NULL CHECK (request_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    reference text NOT NULL CHECK (reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (entity_id, application_id, version) REFERENCES kyc_applications (entity_id, application_id, version),
    CONSTRAINT kyc_field_view_owner FOREIGN KEY (entity_id, application_id, version, owner_id) REFERENCES kyc_beneficial_owners (entity_id, application_id, version, owner_id),
    CONSTRAINT kyc_field_view_command FOREIGN KEY (entity_id, request_id) REFERENCES ops_commands (entity_id, operation_id),
    CONSTRAINT kyc_field_view_once UNIQUE (entity_id, request_id)
);
CREATE INDEX kyc_field_views_person ON kyc_field_views (entity_id, viewer, created_at);
CREATE TRIGGER kyc_field_views_clock BEFORE INSERT ON kyc_field_views
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER kyc_field_views_facts BEFORE UPDATE OR DELETE ON kyc_field_views
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- The wallet account is its own business account. The legal party may also have
-- an institutional account, but the two are never looked up through each other.
CREATE TABLE wallet_accounts (
    entity_id text NOT NULL,
    wallet_account_id text NOT NULL CHECK (wallet_account_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    uid text NOT NULL,
    legal_party_id text NOT NULL CHECK (legal_party_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    status text NOT NULL DEFAULT 'PROVISIONING' CHECK (status IN ('PROVISIONING', 'ACTIVE', 'SUSPENDED')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, wallet_account_id),
    CONSTRAINT wallet_one_account UNIQUE (entity_id, uid),
    FOREIGN KEY (entity_id, uid) REFERENCES wallet_users (entity_id, uid),
    -- The ledger owner of money that nobody has claimed yet.
    CONSTRAINT wallet_account_reserved CHECK (wallet_account_id <> 'unmatched')
);
CREATE TRIGGER wallet_accounts_clock BEFORE INSERT OR UPDATE ON wallet_accounts
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', '+status_at');
CREATE TRIGGER wallet_accounts_columns BEFORE UPDATE OR DELETE ON wallet_accounts
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('status', 'status_at');
CREATE TRIGGER wallet_accounts_state BEFORE INSERT OR UPDATE ON wallet_accounts
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'PROVISIONING',
        'PROVISIONING>ACTIVE', 'ACTIVE>SUSPENDED', 'SUSPENDED>ACTIVE');

-- One external request per step. After a timeout the answer is unknown and can
-- only be looked up. Going back to PENDING would open a second account. A
-- refusal by the provider is final knowledge, so the same request may go again.
-- A review moves no money, so it alone may go again after a search that found
-- nothing.
CREATE TABLE wallet_provisioning_steps (
    entity_id text NOT NULL,
    application_id text NOT NULL,
    version bigint NOT NULL,
    step text NOT NULL CHECK (step IN ('KYC_SUBMIT', 'VA_OPEN', 'ADDRESS:ERC20', 'ADDRESS:TRC20', 'ADDRESS:SOL')),
    request_id text NOT NULL CHECK (request_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    status text NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'SENDING', 'UNKNOWN', 'DONE', 'FAILED')),
    -- Where the first request went. A process for another one leaves it alone.
    provider text CHECK (provider ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    environment text CHECK (environment IN ('sandbox', 'production')),
    -- What a review has to verify, as the first request named it. Only an answer at
    -- this level counts, whatever the settings say by then.
    level text CHECK (length(level) BETWEEN 1 AND 512 AND level !~ '[[:cntrl:]]'),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    -- The attempts that no longer count, because a person asked for more.
    forgiven integer NOT NULL DEFAULT 0 CHECK (forgiven >= 0),
    -- Who is sending it, or looking it up. The attempt or the search tells two
    -- claims of one process apart. A time never does, because others may move it.
    lease_owner text CHECK (lease_owner ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    lease_until timestamptz,
    searches integer NOT NULL DEFAULT 0 CHECK (searches >= 0),
    searched_at timestamptz,
    -- When a process has to send it or look it up. Once it is done, channel_lookups
    -- says when the provider is asked for its decision. Nothing means a person, or nobody.
    due_at timestamptz DEFAULT clock_timestamp(),
    -- The provider has sent a message about it that nobody has looked into. Then it
    -- does not go out again before a search.
    heard_at timestamptz,
    -- The last moment at which something may have been sent.
    sent_at timestamptz,
    external_reference text CHECK (external_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    error_code text NOT NULL DEFAULT '' CHECK (error_code ~ '^([A-Z][A-Z0-9_]{0,63})?$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, application_id, version, step),
    CONSTRAINT wallet_step_request UNIQUE (entity_id, request_id),
    FOREIGN KEY (entity_id, application_id, version) REFERENCES kyc_applications (entity_id, application_id, version),
    CONSTRAINT wallet_step_lease CHECK (num_nonnulls(lease_owner, lease_until) = CASE WHEN status = 'SENDING' OR status = 'UNKNOWN' AND lease_owner IS NOT NULL THEN 2 ELSE 0 END),
    CONSTRAINT wallet_step_searched CHECK ((searches = 0) = (searched_at IS NULL)),
    CONSTRAINT wallet_step_result CHECK (status <> 'DONE' OR external_reference IS NOT NULL),
    CONSTRAINT wallet_step_failure CHECK (status <> 'FAILED' OR error_code <> ''),
    CONSTRAINT wallet_step_sent CHECK (num_nonnulls(provider, environment, sent_at) = CASE attempts WHEN 0 THEN 0 ELSE 3 END AND forgiven <= attempts),
    CONSTRAINT wallet_step_level CHECK ((level IS NOT NULL) = (step = 'KYC_SUBMIT' AND attempts > 0)),
    -- What has not gone out and is contradicted already waits for a person.
    CONSTRAINT wallet_step_due CHECK (CASE WHEN status = 'DONE' OR status = 'PENDING' AND error_code = 'DIVERGENT' THEN due_at IS NULL
        ELSE due_at IS NOT NULL OR status = 'FAILED' END)
);
CREATE INDEX wallet_steps_due ON wallet_provisioning_steps (entity_id, step, due_at) WHERE due_at IS NOT NULL;

-- A step is claimed only while its application waits for it. NOT_FOUND is a
-- request that never arrived, and REFERENCE_LOST one that had arrived: the
-- provider has given it a number and does not know it any more. That one never
-- goes again. DIVERGENT stays for the person who looks into it.
-- +goose StatementBegin
CREATE FUNCTION wallet_step_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    stands text;
BEGIN
    IF NEW.status = 'SENDING' AND OLD.status <> 'SENDING' THEN
        SELECT a.status INTO stands FROM kyc_applications a
        WHERE a.entity_id = NEW.entity_id AND a.application_id = NEW.application_id AND a.version = NEW.version FOR SHARE;
        IF stands <> (CASE NEW.step WHEN 'KYC_SUBMIT' THEN 'PENDING_KYC_VENDOR' WHEN 'VA_OPEN' THEN 'PENDING_VA_PROVIDER' ELSE 'ALLOCATING_ADDRESSES' END) THEN
            RAISE EXCEPTION 'the application does not wait for this step' USING ERRCODE = 'LP013';
        END IF;
    END IF;
    -- The provider may have it after all.
    IF OLD.status = 'PENDING' AND NEW.status <> 'PENDING' AND (NEW.status = 'UNKNOWN') <> (OLD.heard_at IS NOT NULL) THEN
        RAISE EXCEPTION 'a request goes out, unless the provider speaks of it: then it is looked up' USING ERRCODE = 'LP013';
    END IF;
    -- The provider refuses a signature that is older than a minute.
    IF NEW.status = 'FAILED' AND OLD.status <> 'FAILED' AND NEW.error_code IN ('NOT_FOUND', 'REFERENCE_LOST')
       AND (OLD.sent_at > clock_timestamp() - interval '3 minutes' OR (NEW.error_code = 'NOT_FOUND') <> (NEW.external_reference IS NULL)) THEN
        RAISE EXCEPTION 'the request may still arrive, or has arrived' USING ERRCODE = 'LP013';
    END IF;
    IF OLD.status = 'FAILED' AND (NEW.status = 'FAILED' AND NEW.error_code NOT IN (OLD.error_code, 'DIVERGENT') OR NEW.status = 'PENDING'
        AND (OLD.error_code = 'REFERENCE_LOST' OR OLD.step <> 'KYC_SUBMIT' AND OLD.error_code IN ('NOT_FOUND', 'NOT_SUBMITTED'))) THEN
        RAISE EXCEPTION 'this request may not go again' USING ERRCODE = 'LP013';
    END IF;
    IF OLD.error_code = 'DIVERGENT' AND (NEW.error_code <> 'DIVERGENT' OR NEW.status = 'SENDING' AND OLD.status <> 'SENDING') THEN
        RAISE EXCEPTION 'the contradiction is not settled' USING ERRCODE = 'LP013';
    END IF;
    IF NEW.searches <> OLD.searches THEN
        IF NEW.status <> 'UNKNOWN' OR NEW.lease_owner IS NULL OR NEW.searches <> OLD.searches + 1 OR OLD.lease_until > clock_timestamp() THEN
            RAISE EXCEPTION 'somebody else is looking for it' USING ERRCODE = 'LP013';
        END IF;
        NEW.searched_at := clock_timestamp();
    ELSIF NEW.status = 'UNKNOWN' AND NEW.lease_owner IS NOT NULL AND (NEW.status, NEW.lease_owner) IS DISTINCT FROM (OLD.status, OLD.lease_owner) THEN
        RAISE EXCEPTION 'every search is counted' USING ERRCODE = 'LP013';
    END IF;
    IF 'SENDING' IN (OLD.status, NEW.status) THEN
        NEW.sent_at := clock_timestamp();
    END IF;
    -- Nobody else gets it before that, whatever happens in the meantime.
    IF NEW.lease_until IS NOT NULL THEN
        NEW.due_at := NEW.lease_until;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_provisioning_steps_guard BEFORE UPDATE ON wallet_provisioning_steps
    FOR EACH ROW EXECUTE FUNCTION wallet_step_guard();
CREATE TRIGGER wallet_provisioning_steps_once_provider BEFORE UPDATE OF provider, environment, level ON wallet_provisioning_steps
    FOR EACH ROW WHEN (OLD.provider IS NOT NULL AND (NEW.provider, NEW.environment, NEW.level) IS DISTINCT FROM (OLD.provider, OLD.environment, OLD.level)) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_provisioning_steps_clock BEFORE INSERT OR UPDATE ON wallet_provisioning_steps
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', '+status_at');
CREATE TRIGGER wallet_provisioning_steps_columns BEFORE UPDATE OR DELETE ON wallet_provisioning_steps
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('status', 'provider', 'environment', 'level', 'attempts', 'forgiven', 'lease_owner', 'lease_until', 'searches', 'due_at', 'heard_at',
        'external_reference', 'error_code', 'status_at');
CREATE TRIGGER wallet_provisioning_steps_once_external_reference BEFORE UPDATE OF external_reference ON wallet_provisioning_steps
    FOR EACH ROW WHEN (OLD.external_reference IS NOT NULL AND NEW.external_reference IS DISTINCT FROM OLD.external_reference) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_provisioning_steps_state BEFORE INSERT OR UPDATE ON wallet_provisioning_steps
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'PENDING',
        'PENDING>SENDING', 'PENDING>UNKNOWN', 'SENDING>UNKNOWN', 'SENDING>DONE', 'SENDING>FAILED', 'UNKNOWN>DONE', 'UNKNOWN>FAILED', 'FAILED>PENDING');
CREATE TRIGGER wallet_provisioning_steps_lease BEFORE UPDATE ON wallet_provisioning_steps
    FOR EACH ROW EXECUTE FUNCTION wallet_lease('once');

-- Names in these functions mean the tables here, never a temporary one of the
-- caller. Trigger functions are not for direct use.
-- +goose StatementBegin
DO $$
DECLARE
    f record;
BEGIN
    FOR f IN SELECT p.oid::regprocedure AS name, p.prorettype = 'trigger'::regtype AS fires FROM pg_proc p
        WHERE p.pronamespace = current_schema()::regnamespace AND p.proname ~ '^(wallet|kyc|channel|withdraw)_' AND p.proconfig IS NULL LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path = pg_catalog, %I, pg_temp', f.name, current_schema());
        IF f.fires THEN
            EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM PUBLIC', f.name);
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- The older schema has no place for these facts.
LOCK TABLE kyc_drafts, kyc_applications, kyc_beneficial_owners, kyc_attachments, kyc_application_attachments, kyc_paired_reviews, kyc_review_events, kyc_attachment_views, kyc_field_views, wallet_accounts, wallet_provisioning_steps IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
DECLARE
    kept text;
    live boolean;
BEGIN
    FOREACH kept IN ARRAY ARRAY['kyc_drafts', 'kyc_applications', 'kyc_beneficial_owners', 'kyc_attachments', 'kyc_application_attachments', 'kyc_paired_reviews', 'kyc_review_events', 'kyc_attachment_views', 'kyc_field_views', 'wallet_accounts', 'wallet_provisioning_steps'] LOOP
        EXECUTE format('SELECT EXISTS (SELECT FROM %I)', kept) INTO live;
        IF live THEN
            RAISE EXCEPTION 'refusing to drop live KYC facts in %', kept USING ERRCODE = 'LP007';
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER wallet_recoveries_checked ON wallet_recoveries;
ALTER TABLE wallet_recoveries DROP CONSTRAINT wallet_recovery_document, DROP CONSTRAINT wallet_recovery_version;
DROP TABLE wallet_provisioning_steps, wallet_accounts, kyc_attachment_views, kyc_field_views, kyc_review_events, kyc_paired_reviews, kyc_application_attachments,
    kyc_attachments, kyc_beneficial_owners, kyc_applications, kyc_drafts;
DROP FUNCTION wallet_recovery_checked(), kyc_submission(), kyc_bind_attachment(), kyc_keep_attachment(), kyc_sealed(), kyc_pair_opened(), kyc_review_agreed(), kyc_pair_carried(), kyc_history(), kyc_nothing_sent(), kyc_undisputed(), kyc_view_allowed(),
    wallet_event_chain(), wallet_step_guard();
