-- Reverse 20261117120600_add_john_version_and_formats.

ALTER TABLE hash_types DROP COLUMN IF EXISTS john_min_version;

ALTER TABLE agents DROP COLUMN IF EXISTS john_formats;
ALTER TABLE agents DROP COLUMN IF EXISTS john_version;
