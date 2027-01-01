-- Cross-type precrack precheck (largelist follow-up).
--
-- For UNSALTED hash types whose stored digest is a pure function of the
-- password alone, cracked_digests caches, for every password in the global
-- cracked corpus (hashes.password, which the potfile mirrors),
--
--     cracked_digests(hash_type_id, digest) -> password
--
-- computed by the Go digest registry (backend/internal/precheck). At upload,
-- a hashlist of such a type joins its uncracked stored original_hash values
-- (which ARE digests in stored form) against this lookup and inherits the
-- password — catching "same password, different hash type" matches that the
-- byte-identical original_hash inheritance misses. Salted/slow/engine-only
-- types are never auto-checked (the user runs their own potfile job).
--
-- precheck_state tracks the chunked, resumable corpus->digest population
-- (keyset over distinct cracked passwords), mirroring schema_backfill_state.

CREATE TABLE cracked_digests (
    hash_type_id INT NOT NULL REFERENCES hash_types(id) ON DELETE CASCADE,
    digest       TEXT NOT NULL,
    password     TEXT NOT NULL,
    PRIMARY KEY (hash_type_id, digest)
);

COMMENT ON TABLE cracked_digests IS 'Precheck lookup: digest of every corpus password per precheckable unsalted hash type; populated/maintained by backend/internal/precheck';

CREATE TABLE precheck_state (
    name         TEXT PRIMARY KEY,
    last_position TEXT,
    completed    BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

COMMENT ON TABLE precheck_state IS 'Resume cursor for the precheck corpus->digest population (keyset over passwords)';
