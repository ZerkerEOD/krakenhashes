-- Reverse of 20270101120100_fix_precheck_salt_flags.up.sql: restore the
-- (incorrect but historical) blanket salted flags.

UPDATE hash_types SET is_salted = TRUE WHERE id IN (200, 300, 2400) AND is_salted = FALSE;
