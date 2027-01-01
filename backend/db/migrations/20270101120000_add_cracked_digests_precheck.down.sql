-- Reverse of 20270101120000_add_cracked_digests_precheck.up.sql.
-- Dropping the lookup loses no source data: it is derivable at any time from
-- the corpus (hashes.password) via the digest registry.

DROP TABLE IF EXISTS precheck_state;
DROP TABLE IF EXISTS cracked_digests;
