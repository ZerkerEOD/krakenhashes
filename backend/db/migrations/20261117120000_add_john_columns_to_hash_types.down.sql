-- Reverse 20261117120000_add_john_columns_to_hash_types.

ALTER TABLE hash_types DROP COLUMN IF EXISTS john_input_kind;
ALTER TABLE hash_types DROP COLUMN IF EXISTS hashcat_supported;
ALTER TABLE hash_types DROP COLUMN IF EXISTS john_opencl_format;
ALTER TABLE hash_types DROP COLUMN IF EXISTS john_format;
