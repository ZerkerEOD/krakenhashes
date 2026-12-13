-- John the Ripper as a second cracking engine: per-hash-type John mapping.
--
-- hash_types.id stays the hashcat -m mode number for every existing row. Types
-- that John can crack but hashcat cannot take ids from a reserved range
-- (>= 1000000, see models.JohnOnlyHashTypeIDBase) with hashcat_supported = false.
--
-- Schema only: no seed data here. Every existing row keeps hashcat_supported =
-- true, john_input_kind = 'verbatim' and NULL John formats, so hashcat
-- behaviour is unchanged.

ALTER TABLE hash_types
    ADD COLUMN IF NOT EXISTS john_format TEXT NULL;
ALTER TABLE hash_types
    ADD COLUMN IF NOT EXISTS john_opencl_format TEXT NULL;
ALTER TABLE hash_types
    ADD COLUMN IF NOT EXISTS hashcat_supported BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE hash_types
    ADD COLUMN IF NOT EXISTS john_input_kind TEXT NOT NULL DEFAULT 'verbatim';

COMMENT ON COLUMN hash_types.john_format IS
    'John the Ripper CPU format name for this hash type (e.g. nt, raw-md5). NULL when John cannot crack the type.';
COMMENT ON COLUMN hash_types.john_opencl_format IS
    'John the Ripper OpenCL format name for this hash type (e.g. nt-opencl). NULL when John has no OpenCL format for the type.';
COMMENT ON COLUMN hash_types.hashcat_supported IS
    'FALSE for John-only hash types, which have no hashcat mode and take ids >= 1000000. TRUE for every hashcat mode.';
COMMENT ON COLUMN hash_types.john_input_kind IS
    'Identifier of the converter that turns the stored hash value into John input. verbatim passes the hash through unchanged.';
