-- Populate the per-hash-type John the Ripper mapping on hash_types.
--
-- Builds on 20261117120000_add_john_columns_to_hash_types (which added the
-- john_format / john_opencl_format / hashcat_supported / john_input_kind
-- columns). This migration carries DATA only.
--
-- Every mapping below was cross-referenced from Name-That-Hash
-- (HashPals/Name-That-Hash hashes.py, used only as a factual hashcat-mode <->
-- john-format reference, not copied) and then VALIDATED against a real John
-- binary: each hash type's stored example was run through the backend
-- converter (internal/john.Ciphertext) and confirmed to LOAD under its mapped
-- --format (internal/john.TestJohnHashTypeMappingsLoad). A type whose example
-- did not load is deliberately left hashcat-only (no john_format) and tracked
-- as future converter work.
--
-- john_opencl_format is intentionally left NULL for every row: John OpenCL
-- formats are a later GPU phase and are validated separately.
--
-- Both-engine types keep hashcat_supported = TRUE and their hashcat -m id;
-- John-only types (no hashcat mode) take ids >= 1000000
-- (models.JohnOnlyHashTypeIDBase) with hashcat_supported = FALSE. Hashcat
-- behaviour is unchanged: only John columns are written here.

-- Both-engine hash types: hashcat already supports these; add the validated
-- John format and the converter kind that reshapes the stored value for John.

UPDATE hash_types SET john_format='raw-md5', john_input_kind='verbatim' WHERE id=0; -- MD5
UPDATE hash_types SET john_format='raw-sha1', john_input_kind='verbatim' WHERE id=100; -- SHA1
UPDATE hash_types SET john_format='mssql', john_input_kind='verbatim' WHERE id=131; -- MSSQL (2000)
UPDATE hash_types SET john_format='mssql05', john_input_kind='verbatim' WHERE id=132; -- MSSQL (2005)
UPDATE hash_types SET john_format='episerver', john_input_kind='verbatim' WHERE id=141; -- Episerver 6.x < .NET 4
UPDATE hash_types SET john_format='mysql', john_input_kind='verbatim' WHERE id=200; -- MySQL323
UPDATE hash_types SET john_format='phpass', john_input_kind='verbatim' WHERE id=400; -- phpass, WordPress (MD5),Joomla (MD5)
UPDATE hash_types SET john_format='md5crypt', john_input_kind='verbatim' WHERE id=500; -- md5crypt, MD5 (Unix), Cisco-IOS $1$ (MD5)2
UPDATE hash_types SET john_format='raw-blake2', john_input_kind='verbatim' WHERE id=600; -- BLAKE2b-512
UPDATE hash_types SET john_format='raw-md4', john_input_kind='verbatim' WHERE id=900; -- MD4
UPDATE hash_types SET john_format='nt', john_input_kind='verbatim' WHERE id=1000; -- NTLM
UPDATE hash_types SET john_format='raw-sha224', john_input_kind='verbatim' WHERE id=1300; -- SHA2-224
UPDATE hash_types SET john_format='raw-sha256', john_input_kind='verbatim' WHERE id=1400; -- SHA2-256
UPDATE hash_types SET john_format='hmailserver', john_input_kind='verbatim' WHERE id=1421; -- hMailServer
UPDATE hash_types SET john_format='episerver', john_input_kind='verbatim' WHERE id=1441; -- Episerver 6.x >= .NET 4
UPDATE hash_types SET john_format='descrypt', john_input_kind='verbatim' WHERE id=1500; -- descrypt, DES (Unix), Traditional DES
UPDATE hash_types SET john_format='raw-sha512', john_input_kind='verbatim' WHERE id=1700; -- SHA2-512
UPDATE hash_types SET john_format='ssha512', john_input_kind='verbatim' WHERE id=1711; -- SSHA-512(Base64), LDAP {SSHA512}
UPDATE hash_types SET john_format='xsha512', john_input_kind='verbatim' WHERE id=1722; -- macOS v10.7
UPDATE hash_types SET john_format='mssql12', john_input_kind='verbatim' WHERE id=1731; -- MSSQL (2012, 2014)
UPDATE hash_types SET john_format='sha512crypt', john_input_kind='verbatim' WHERE id=1800; -- sha512crypt $6$, SHA512 (Unix)2
UPDATE hash_types SET john_format='mscash2', john_input_kind='verbatim' WHERE id=2100; -- Domain Cached Credentials 2 (DCC2), MS Cache 2
UPDATE hash_types SET john_format='pix-md5', john_input_kind='verbatim' WHERE id=2400; -- Cisco-PIX MD5
UPDATE hash_types SET john_format='bcrypt', john_input_kind='verbatim' WHERE id=3200; -- bcrypt $2*$, Blowfish (Unix)
UPDATE hash_types SET john_format='mediawiki', john_input_kind='verbatim' WHERE id=3711; -- MediaWiki B type
UPDATE hash_types SET john_format='netntlm', john_input_kind='netntlm' WHERE id=5500; -- NetNTLMv1 / NetNTLMv1+ESS
UPDATE hash_types SET john_format='netntlmv2', john_input_kind='netntlm' WHERE id=5600; -- NetNTLMv2
UPDATE hash_types SET john_format='ripemd-160', john_input_kind='verbatim' WHERE id=6000; -- RIPEMD-160
UPDATE hash_types SET john_format='whirlpool', john_input_kind='verbatim' WHERE id=6100; -- Whirlpool
UPDATE hash_types SET john_format='aix-ssha256', john_input_kind='verbatim' WHERE id=6400; -- AIX {ssha256}
UPDATE hash_types SET john_format='aix-ssha512', john_input_kind='verbatim' WHERE id=6500; -- AIX {ssha512}
UPDATE hash_types SET john_format='aix-ssha1', john_input_kind='verbatim' WHERE id=6700; -- AIX {ssha1}
UPDATE hash_types SET john_format='gost', john_input_kind='verbatim' WHERE id=6900; -- GOST R 34.11-94
UPDATE hash_types SET john_format='fortigate', john_input_kind='verbatim' WHERE id=7000; -- FortiGate (FortiOS)
UPDATE hash_types SET john_format='pbkdf2-hmac-sha512', john_input_kind='verbatim' WHERE id=7100; -- macOS v10.8+ (PBKDF2-SHA512)
UPDATE hash_types SET john_format='sha256crypt', john_input_kind='verbatim' WHERE id=7400; -- sha256crypt $5$, SHA256 (Unix)2
UPDATE hash_types SET john_format='krb5pa-md5', john_input_kind='verbatim' WHERE id=7500; -- Kerberos 5, etype 23, AS-REQ Pre-Auth
UPDATE hash_types SET john_format='sapb', john_input_kind='verbatim' WHERE id=7700; -- SAP CODVN B (BCODE)
UPDATE hash_types SET john_format='sapg', john_input_kind='verbatim' WHERE id=7800; -- SAP CODVN F/G (PASSCODE)
UPDATE hash_types SET john_format='drupal7', john_input_kind='verbatim' WHERE id=7900; -- Drupal7
UPDATE hash_types SET john_format='sybasease', john_input_kind='verbatim' WHERE id=8000; -- Sybase ASE
UPDATE hash_types SET john_format='citrix_ns10', john_input_kind='verbatim' WHERE id=8100; -- Citrix NetScaler (SHA1)
UPDATE hash_types SET john_format='racf', john_input_kind='verbatim' WHERE id=8500; -- RACF
UPDATE hash_types SET john_format='dominosec', john_input_kind='verbatim' WHERE id=8700; -- Lotus Notes/Domino 6
UPDATE hash_types SET john_format='office', john_input_kind='verbatim' WHERE id=9400; -- MS Office 2007
UPDATE hash_types SET john_format='office', john_input_kind='verbatim' WHERE id=9500; -- MS Office 2010
UPDATE hash_types SET john_format='office', john_input_kind='verbatim' WHERE id=9600; -- MS Office 2013
UPDATE hash_types SET john_format='oldoffice', john_input_kind='verbatim' WHERE id=9700; -- MS Office ⇐ 2003 MD5 + RC4, oldoffice$0, oldoffice$1
UPDATE hash_types SET john_format='oldoffice', john_input_kind='verbatim' WHERE id=9710; -- MS Office ⇐ 2003 $0/$1, MD5 + RC4, collider #123
UPDATE hash_types SET john_format='oldoffice', john_input_kind='verbatim' WHERE id=9720; -- MS Office ⇐ 2003 $0/$1, MD5 + RC4, collider #2
UPDATE hash_types SET john_format='oldoffice', john_input_kind='verbatim' WHERE id=9800; -- MS Office ⇐ 2003 SHA1 + RC4, oldoffice$3, oldoffice$4
UPDATE hash_types SET john_format='oldoffice', john_input_kind='verbatim' WHERE id=9810; -- MS Office ⇐ 2003 $3, SHA1 + RC4, collider #124
UPDATE hash_types SET john_format='oldoffice', john_input_kind='verbatim' WHERE id=9820; -- MS Office ⇐ 2003 $3, SHA1 + RC4, collider #2
UPDATE hash_types SET john_format='saph', john_input_kind='verbatim' WHERE id=10300; -- SAP CODVN H (PWDSALTEDHASH) iSSHA-1
UPDATE hash_types SET john_format='pdf', john_input_kind='verbatim' WHERE id=10400; -- PDF 1.1 - 1.3 (Acrobat 2 - 4)
UPDATE hash_types SET john_format='pdf', john_input_kind='verbatim' WHERE id=10410; -- PDF 1.1 - 1.3 (Acrobat 2 - 4), collider #125
UPDATE hash_types SET john_format='pdf', john_input_kind='verbatim' WHERE id=10500; -- PDF 1.4 - 1.6 (Acrobat 5 - 8)
UPDATE hash_types SET john_format='pdf', john_input_kind='verbatim' WHERE id=10600; -- PDF 1.7 Level 3 (Acrobat 9)
UPDATE hash_types SET john_format='pdf', john_input_kind='verbatim' WHERE id=10700; -- PDF 1.7 Level 8 (Acrobat 10 - 11)
UPDATE hash_types SET john_format='raw-sha384', john_input_kind='verbatim' WHERE id=10800; -- SHA2-384
UPDATE hash_types SET john_format='postgres', john_input_kind='verbatim' WHERE id=11100; -- PostgreSQL CRAM (MD5)
UPDATE hash_types SET john_format='bitcoin', john_input_kind='verbatim' WHERE id=11300; -- Bitcoin/Litecoin wallet.dat
UPDATE hash_types SET john_format='7z', john_input_kind='verbatim' WHERE id=11600; -- 7-Zip
UPDATE hash_types SET john_format='bsdicrypt', john_input_kind='verbatim' WHERE id=12400; -- BSDi Crypt, Extended DES
UPDATE hash_types SET john_format='rar', john_input_kind='verbatim' WHERE id=12500; -- RAR3-hp
UPDATE hash_types SET john_format='rar5', john_input_kind='verbatim' WHERE id=13000; -- RAR5
UPDATE hash_types SET john_format='krb5tgs', john_input_kind='verbatim' WHERE id=13100; -- Kerberos 5, etype 23, TGS-REP
UPDATE hash_types SET john_format='KeePass', john_input_kind='verbatim' WHERE id=13400; -- KeePass 1 AES / without keyfile
UPDATE hash_types SET john_format='zip', john_input_kind='verbatim' WHERE id=13600; -- WinZip
UPDATE hash_types SET john_format='itunes-backup', john_input_kind='verbatim' WHERE id=14700; -- iTunes backup < 10.011
UPDATE hash_types SET john_format='itunes-backup', john_input_kind='verbatim' WHERE id=14800; -- iTunes backup >= 10.011
UPDATE hash_types SET john_format='sha1crypt', john_input_kind='verbatim' WHERE id=15100; -- Juniper/NetBSD sha1crypt
UPDATE hash_types SET john_format='ethereum', john_input_kind='verbatim' WHERE id=15600; -- Ethereum Wallet, PBKDF2-HMAC-SHA256
UPDATE hash_types SET john_format='ethereum', john_input_kind='verbatim' WHERE id=16300; -- Ethereum Pre-Sale Wallet, PBKDF2-HMAC-SHA256
UPDATE hash_types SET john_format='electrum', john_input_kind='verbatim' WHERE id=16600; -- Electrum Wallet (Salt-Type 1-3)
UPDATE hash_types SET john_format='pkzip', john_input_kind='verbatim' WHERE id=17200; -- PKZIP (Compressed)
UPDATE hash_types SET john_format='pkzip', john_input_kind='verbatim' WHERE id=17210; -- PKZIP (Uncompressed)
UPDATE hash_types SET john_format='pkzip', john_input_kind='verbatim' WHERE id=17220; -- PKZIP (Compressed Multi-File)
UPDATE hash_types SET john_format='pkzip', john_input_kind='verbatim' WHERE id=17225; -- PKZIP (Mixed Multi-File)
UPDATE hash_types SET john_format='pkzip', john_input_kind='verbatim' WHERE id=17230; -- PKZIP (Mixed Multi-File Checksum-Only)
UPDATE hash_types SET john_format='dynamic_380', john_input_kind='verbatim' WHERE id=17400; -- SHA3-256
UPDATE hash_types SET john_format='raw-sha3', john_input_kind='verbatim' WHERE id=17600; -- SHA3-512
UPDATE hash_types SET john_format='androidbackup', john_input_kind='verbatim' WHERE id=18900; -- Android Backup
UPDATE hash_types SET john_format='pbkdf2-hmac-sha256', john_input_kind='verbatim' WHERE id=20300; -- Python passlib pbkdf2-sha256
UPDATE hash_types SET john_format='electrum', john_input_kind='verbatim' WHERE id=21700; -- Electrum Wallet (Salt-Type 4)
UPDATE hash_types SET john_format='electrum', john_input_kind='verbatim' WHERE id=21800; -- Electrum Wallet (Salt-Type 5)
UPDATE hash_types SET john_format='bitlocker', john_input_kind='verbatim' WHERE id=22100; -- BitLocker
UPDATE hash_types SET john_format='securezip', john_input_kind='verbatim' WHERE id=23001; -- SecureZIP AES-128
UPDATE hash_types SET john_format='securezip', john_input_kind='verbatim' WHERE id=23002; -- SecureZIP AES-192
UPDATE hash_types SET john_format='securezip', john_input_kind='verbatim' WHERE id=23003; -- SecureZIP AES-256
UPDATE hash_types SET john_format='rar', john_input_kind='verbatim' WHERE id=23700; -- RAR3-p (Uncompressed)
UPDATE hash_types SET john_format='rar', john_input_kind='verbatim' WHERE id=23800; -- RAR3-p (Compressed)
UPDATE hash_types SET john_format='netntlm', john_input_kind='netntlm' WHERE id=27000; -- NetNTLMv1 / NetNTLMv1+ESS (NT)22
UPDATE hash_types SET john_format='netntlmv2', john_input_kind='netntlm' WHERE id=27100; -- NetNTLMv2 (NT)22

-- John-only hash types: John can crack these but hashcat has no mode for them.
-- ids >= 1000000, hashcat_supported = FALSE, example is John's own (verbatim).
-- ON CONFLICT keeps the migration safe to re-run.

INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000000, 'Argon2i', NULL, '$argon2d$v=19$m=4096,t=3,p=1$ZGFtYWdlX2RvbmU$w9w3s5/zV8+PcAZlJhnTCOE+vBkZssmZf6jOq3dKv50', FALSE, TRUE, FALSE, FALSE, 'argon2', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000001, 'Eggdrop IRC Bot', NULL, '+9F93o1OxwgK1', FALSE, TRUE, FALSE, FALSE, 'bfegg', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000002, 'Dahua', NULL, '$dahua$4WzwxXxM', FALSE, TRUE, FALSE, FALSE, 'dahua', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000003, 'RIPEMD-256', NULL, '$dynamic_140$1419109aa0de60e6ba0b6d2b2f602c13b07e97b5ffc85b6be2297badc699262f', FALSE, TRUE, FALSE, FALSE, 'dynamic_140', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000004, 'RIPEMD-320', NULL, '$dynamic_150$303aa1dcb731cd4e4bff2a60971eb7376c6c47cb59947c804776d115470183c8cc2e487337b45412', FALSE, TRUE, FALSE, FALSE, 'dynamic_150', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000005, 'md5(utf16($pass))', NULL, '$dynamic_29$16c47151c18ac087cd12b3a70746c790', FALSE, TRUE, FALSE, FALSE, 'dynamic_29', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000006, 'Haval-256 (4 rounds)', NULL, '$dynamic_290$8f409f1bb6b30c5016fdce55f652642261575bedca0b9533f32f5455459142b5', FALSE, TRUE, FALSE, FALSE, 'dynamic_290', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000007, 'Haval-256 (5 rounds)', NULL, '$dynamic_300$976cd6254c337969e5913b158392a2921af16fca51f5601d486e0a9de01156e7', FALSE, TRUE, FALSE, FALSE, 'dynamic_300', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000008, 'md4($salt.$pass)', NULL, '$dynamic_31$5f4de0716cc8e0c8ebbd20f5adbdc09f$fHyMBLzW', FALSE, TRUE, FALSE, FALSE, 'dynamic_31', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000009, 'md4($pass.$salt)', NULL, '$dynamic_32$7587e30d68ce5d7e2d4e7d98a8f69ff5$RAkUuD88', FALSE, TRUE, FALSE, FALSE, 'dynamic_32', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000010, 'PANAMA', NULL, '$dynamic_320$a2a70386b81fb918be17f00ff3e3b376a0462c4dc2eec7f2c63202c8874c037d', FALSE, TRUE, FALSE, FALSE, 'dynamic_320', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000011, 'md4(utf16($pass))', NULL, '$dynamic_33$aacd12d27c87cac8fc0b8538aed6f058', FALSE, TRUE, FALSE, FALSE, 'dynamic_33', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000012, 'Skein-224', NULL, '$dynamic_330$0c71f7dda7e1fb752544c93e821c2a0a1f991a694db5f60fd48de904', FALSE, TRUE, FALSE, FALSE, 'dynamic_330', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000013, 'md5(md4($pass))', NULL, '$dynamic_34$70bd0343fde5c0ce439b8eaed1c5930d', FALSE, TRUE, FALSE, FALSE, 'dynamic_34', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000014, 'Skein-384', NULL, '$dynamic_350$b4329745321c8f6b788a04526dad856b4a87f510ee496b743f61b048209fc3261c1ebbb8a35040a7ff58c34378c4536c', FALSE, TRUE, FALSE, FALSE, 'dynamic_350', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000015, 'net-md5', NULL, '$dynamic_39$7d53f3e19b84242657361938a144536a$8WCoX6IuLNNs8VGgxCwubdW5IQgNffRn93DlpDVck29B1PY8Jr7KrIWdBA9p', FALSE, TRUE, FALSE, FALSE, 'dynamic_39', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000016, 'SHA3-384', NULL, '$dynamic_390$ec01498288516fc926459f58e2c6ad8df9b473cb0fc08c2596da7cf0e49be4b298d88cea927ac7f539f1edf228376d25', FALSE, TRUE, FALSE, FALSE, 'dynamic_390', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000017, 'sha224($salt.$pass)', NULL, '$dynamic_51$0b6ab0ba2c3dd88e825c465183d855322dc389396115a2b8b942552d$Zg', FALSE, TRUE, FALSE, FALSE, 'dynamic_51', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000018, 'sha224($pass.$salt))', NULL, '$dynamic_52$c02cea6414abbb26b353ffa55380b4da38b56f93f550167460f2b2e8$d495DQCK', FALSE, TRUE, FALSE, FALSE, 'dynamic_52', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000019, 'sha224(sha224($pass))', NULL, '$dynamic_53$9045f340c4c6cb4c9d2175d5a966cf06d1dcbbfbb59a352156a4b7c4', FALSE, TRUE, FALSE, FALSE, 'dynamic_53', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000020, 'sha224(sha224_raw($pass))', NULL, '$dynamic_54$dd5585fdb1252a3efa02bf9f922afabe9597ddcfe57f229e0ecd4c02', FALSE, TRUE, FALSE, FALSE, 'dynamic_54', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000021, 'sha224(sha224($pass).$salt)', NULL, '$dynamic_55$aa76e5957376e31952715529cd72ec81d3c076d2152d8b5c8d0efb16$cVfR3OJX', FALSE, TRUE, FALSE, FALSE, 'dynamic_55', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000022, 'sha224($salt.sha224($pass))', NULL, '$dynamic_56$0c8b6bb4c29742f326aab75dacde2cba0c924f541ac8af44b7c448cb$WFJsOVXq', FALSE, TRUE, FALSE, FALSE, 'dynamic_56', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000023, 'sha224(sha224($salt).sha224($pass))', NULL, '$dynamic_57$fb133d9adb3d7cd284311ec909b0168a020554e184adcaac4f018e18$w21ElJCa', FALSE, TRUE, FALSE, FALSE, 'dynamic_57', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000024, 'sha224(sha224($pass).sha224($pass))', NULL, '$dynamic_58$960f782c001ed315755b7f42a6e36166b7cb580006633ef4bd6fcd10', FALSE, TRUE, FALSE, FALSE, 'dynamic_58', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000025, 'sha384($salt.$pass)', NULL, '$dynamic_71$2cc3894a72439a47e4558ff278076ef8f432454e18dc94f9f972c05f4c28259adaa3906551e1b30b3459c8e4c67b939d$EH', FALSE, TRUE, FALSE, FALSE, 'dynamic_71', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000026, 'sha384($pass.$salt)', NULL, '$dynamic_72$3bced5eee31c2ba9493bcd07e56536cc1c6f9f7709520b425a759a54fcec0d7a53680812716407a6e0b6e757631996d5$b9WL2vC8', FALSE, TRUE, FALSE, FALSE, 'dynamic_72', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000027, 'sha384(sha384($pass))', NULL, '$dynamic_73$d1c7baa840529e4f64dd82de1ffa6f1912b028ccab35d9cca431d50388711a65cdadb3920dc34baf696ccd972a4c7ef9', FALSE, TRUE, FALSE, FALSE, 'dynamic_73', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000028, 'sha384(sha384_raw($pass))', NULL, '$dynamic_74$dbc81fc4a583f0a9e29381cc61fbc38fb1beac9057c4256a0700601f8980bb9da1856e31af5fb36d4aef3f91605ff57e', FALSE, TRUE, FALSE, FALSE, 'dynamic_74', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000029, 'sha384(sha384($pass).$salt)', NULL, '$dynamic_75$f14c57288d45d58bb0ab24ed03209cb0b5ac57963d4a454536b4415d8e7e11753208c52ac923d54726cfd197af956fd0$W1QG1oNr', FALSE, TRUE, FALSE, FALSE, 'dynamic_75', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000030, 'sha384($salt.sha384($pass))', NULL, '$dynamic_76$b2ae724870d28da5111060fda398c9516f04f556fccb22d819de9801a26120eaf85fe9e209fe618d6a2a8f89e30ffc5e$4uS21WR2', FALSE, TRUE, FALSE, FALSE, 'dynamic_76', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000031, 'sha384(sha384($salt).sha384($pass))', NULL, '$dynamic_77$a5c0d19086b33e8751c4ed51e16b8809938d9587fbb86c21faf17acd652dd2dfb1602f0a9a92ae15dc058e6e09a69b23$6fe9QLsN', FALSE, TRUE, FALSE, FALSE, 'dynamic_77', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000032, 'sha384(sha384($pass).sha384($pass))', NULL, '$dynamic_78$bcc4c9d333738be9668acee9859c53e137fd513185167df88eecf5cf91060a62164ea3570940a4ef4381300fcf232eba', FALSE, TRUE, FALSE, FALSE, 'dynamic_78', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000033, 'Haval-128', NULL, 'EE6BBF4D6A46A679B3A856C88538BB98', FALSE, TRUE, FALSE, FALSE, 'haval-128-4', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000034, 'MD2', NULL, '$md2$ab4f496bfb2a530b219ff33031fe06b0', FALSE, TRUE, FALSE, FALSE, 'md2', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000035, 'RIPEMD-128', NULL, 'cdf26213a150dc3ecb610f18f6b38b46', FALSE, TRUE, FALSE, FALSE, 'ripemd-128', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000036, 'Siemens-S7', NULL, '$siemens-s7$1$599fe00cdb61f76cc6e949162f22c95943468acb$002e45951f62602b2f5d15df217f49da2f5379cb', FALSE, TRUE, FALSE, FALSE, 'siemens-s7', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000037, 'Skein-256', NULL, '39CCC4554A8B31853B9DE7A1FE638A24CCE6B35A55F2431009E18780335D2621', FALSE, TRUE, FALSE, FALSE, 'skein-256', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000038, 'Skein-512', NULL, '71b7bce6fe6452227b9ced6014249e5bf9a9754c3ad618ccc4e0aae16b316cc8ca698d864307ed3e80b6ef1570812ac5272dc409b5a012df2a579102f340617a', FALSE, TRUE, FALSE, FALSE, 'skein-512', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000039, 'Snefru-128', NULL, '53b8a9b1c9ed00174d88d705fb7bae30', FALSE, TRUE, FALSE, FALSE, 'snefru-128', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000040, 'Snefru-256', NULL, '$snefru$4170e04e900e6221562ceb5ff6ea27fa9b9b0d9587add44a4379a02619c5a106', FALSE, TRUE, FALSE, FALSE, 'snefru-256', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000041, 'Tiger-192', NULL, '3293AC630C13F0245F92BBB1766E16167A4E58492DDE73F3', FALSE, TRUE, FALSE, FALSE, 'tiger', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
INSERT INTO hash_types (id, name, description, example, needs_processing, is_enabled, slow, hashcat_supported, john_format, john_input_kind)
VALUES (1000042, 'VNC', NULL, '$vnc$*2F7532B3EFD17EEA5DD3A0949FFDF1D8*0EB42D4D9AC1EF1B6EF6647B9594A621', FALSE, TRUE, FALSE, FALSE, 'vnc', 'verbatim')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, example=EXCLUDED.example, hashcat_supported=EXCLUDED.hashcat_supported, john_format=EXCLUDED.john_format, john_input_kind=EXCLUDED.john_input_kind;
