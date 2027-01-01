# Hash-Type Precheck Classification

Per-type classification for the cross-type precrack precheck, keyed by `hash_types.id`. Generated from the branch migrations by `backend/tools/gen_precheck_classification.py` (regenerate after seed changes); buckets merged from the reviewed per-range audit. Companion design note: `hash-type-precheck-scaffold.md`.

Buckets: **db_digest** = unsalted, digest is a pure function of the password (precheck applies; `registry` column marks Go coverage) · **potfile_job** = salted/engine-only (user runs their own potfile job) · **none** = slow/exotic/container, no work.

| id | name | engine(s) | bucket | digest_algo | pw_enc | out_enc | stored_form | is_salted | slow | conf | caveats |
|---:|---|---|---|---|---|---|---|---|---|---|---|
| 0 | MD5 | hashcat+john | db_digest (registry(v1)) | md5 | utf8 | lowercase hex | bare 32-hex md5 | F | F | high | - |
| 10 | md5($pass.$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 11 | Joomla < 2.5.18 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 12 | PostgreSQL | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 20 | md5($salt.$pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 21 | osCommerce, xt:Commerce | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 22 | Juniper NetScreen/SSG (ScreenOS) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 23 | Skype | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 24 | SolarWinds Serv-U | hashcat | none | - | - | - | - | T | F | medium | - |
| 30 | md5(utf16le($pass).$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 40 | md5($salt.utf16le($pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 50 | HMAC-MD5 (key = $pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 60 | HMAC-MD5 (key = $salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 70 | md5(utf16le($pass)) | hashcat | db_digest (registry(v1)) | md5 | utf16le | lowercase hex | bare 32-hex md5 over utf16le bytes | F | F | high | - |
| 100 | SHA1 | hashcat+john | db_digest (registry(v1)) | sha1 | utf8 | lowercase hex | bare 40-hex sha1 | F | F | high | - |
| 101 | nsldap, SHA-1(Base64), Netscape LDAP SHA | hashcat | db_digest (registry(v1)) | sha1 | utf8 | std base64 of raw digest | "{SHA}" prefix + 28-char b64 | F | F | high | - |
| 110 | sha1($pass.$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 111 | nsldaps, SSHA-1(Base64), Netscape LDAP SSHA | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 112 | Oracle S: Type (Oracle 11+) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 120 | sha1($salt.$pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 121 | SMF (Simple Machines Forum) > v1.1 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 122 | macOS v10.4, macOS v10.5, macOS v10.6 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 124 | Django (SHA-1) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 125 | ArubaOS | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 130 | sha1(utf16le($pass).$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 131 | MSSQL (2000) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 132 | MSSQL (2005) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 133 | PeopleSoft | hashcat | none | - | - | - | - | F | F | medium | - |
| 140 | sha1($salt.utf16le($pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 141 | Episerver 6.x < .NET 4 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 150 | HMAC-SHA1 (key = $pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 160 | HMAC-SHA1 (key = $salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 170 | sha1(utf16le($pass)) | hashcat | db_digest (registry(v1)) | SEE classification audit (deferred) | - | - | - | F | F | high | - |
| 200 | MySQL323 | hashcat+john | db_digest (registry(v1)) | MySQL323 32-bit mixer | utf8 (skips space/tab) | custom 16-hex | %08x%08x of (nr,nr2) mixed state | F | F | high | - |
| 300 | MySQL4.1/MySQL5 | hashcat | db_digest (registry(v1)) | sha1(sha1_raw_bytes($pass)) | utf8 | lowercase hex | 40-hex; INNER DIGEST IS RAW BYTES (vs 4500 hex-string) | F | F | high | - |
| 400 | phpass, WordPress (MD5),Joomla (MD5) | hashcat+john | potfile_job | - | - | - | - | T | T | high | - |
| 500 | md5crypt, MD5 (Unix), Cisco-IOS $1$ (MD5)2 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 501 | Juniper IVE | hashcat | none | - | - | - | - | T | F | medium | - |
| 600 | BLAKE2b-512 | hashcat+john | db_digest (registry(v1)) | blake2b-512 | utf8 | lowercase hex | "$BLAKE2$" prefix + 128-hex | F | F | high | - |
| 610 | BLAKE2b-512($pass.$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 620 | BLAKE2b-512($salt.$pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 900 | MD4 | hashcat+john | db_digest (registry(v1)) | md4 | utf8 | lowercase hex | bare 32-hex md4 | F | F | high | - |
| 1000 | NTLM | hashcat+john | db_digest (registry(v1)) | md4 | utf16le | lowercase hex | bare 32-hex md4 over utf16le bytes | F | F | high | - |
| 1100 | Domain Cached Credentials (DCC), MS Cache | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1300 | SHA2-224 | hashcat+john | db_digest (registry(v1)) | sha224 | utf8 | lowercase hex | bare 56-hex | F | F | high | - |
| 1310 | sha224($pass.$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1320 | sha224($salt.$pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1400 | SHA2-256 | hashcat+john | db_digest (registry(v1)) | sha256 | utf8 | lowercase hex | bare 64-hex | F | F | high | - |
| 1410 | sha256($pass.$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1411 | SSHA-256(Base64), LDAP {SSHA256} | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1420 | sha256($salt.$pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1421 | hMailServer | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 1430 | sha256(utf16le($pass).$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1440 | sha256($salt.utf16le($pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1441 | Episerver 6.x >= .NET 4 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 1450 | HMAC-SHA256 (key = $pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1460 | HMAC-SHA256 (key = $salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1470 | sha256(utf16le($pass)) | hashcat | db_digest (registry(v1)) | SEE classification audit (deferred) | - | - | - | F | F | high | - |
| 1500 | descrypt, DES (Unix), Traditional DES | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 1600 | Apache $apr1$ MD5, md5apr1, MD5 (APR)2 | hashcat | none | - | - | - | - | T | T | medium | - |
| 1700 | SHA2-512 | hashcat+john | db_digest (registry(v1)) | sha512 | utf8 | lowercase hex | bare 128-hex | F | F | high | - |
| 1710 | sha512($pass.$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1711 | SSHA-512(Base64), LDAP {SSHA512} | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 1720 | sha512($salt.$pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1722 | macOS v10.7 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 1730 | sha512(utf16le($pass).$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1731 | MSSQL (2012, 2014) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 1740 | sha512($salt.utf16le($pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1750 | HMAC-SHA512 (key = $pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1760 | HMAC-SHA512 (key = $salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 1770 | sha512(utf16le($pass)) | hashcat | db_digest (registry(v1)) | SEE classification audit (deferred) | - | - | - | F | F | high | - |
| 1800 | sha512crypt $6$, SHA512 (Unix)2 | hashcat+john | none | - | - | - | - | T | T | medium | - |
| 2000 | STDOUT | hashcat | none | - | - | - | - | F | F | medium | - |
| 2100 | Domain Cached Credentials 2 (DCC2), MS Cache 2 | hashcat+john | none | - | - | - | - | T | T | medium | - |
| 2400 | Cisco-PIX MD5 | hashcat+john | potfile_job (registry(deferred)) | - | - | - | - | F | F | high | - |
| 2410 | Cisco-ASA MD5 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 2500 | WPA-EAPOL-PBKDF21 | hashcat | none | - | - | - | - | T | T | medium | - |
| 2501 | WPA-EAPOL-PMK14 | hashcat | none | - | - | - | - | T | T | medium | - |
| 2600 | md5(md5($pass)) | hashcat | db_digest (registry(v1)) | md5(md5_hex($pass)) | utf8 then hex-string | lowercase hex | 32-hex over hex string | F | F | high | - |
| 2611 | vBulletin < v3.8.5 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 2612 | PHPS | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 2630 | md5(md5($pass.$salt)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 2711 | vBulletin >= v3.8.5 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 2811 | MyBB 1.2+, IPB2+ (Invision Power Board) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 3000 | LM | hashcat | db_digest (registry(v1)) | lan-manager: uppercase->14-byte cap->zero-pad->7+7 split->DES(KGS!@#$%) | ascii/oem | lowercase hex concat | full 32-hex; blank half = aad3b435b51404ee; seed example stores one half | F | F | high | - |
| 3100 | Oracle H: Type (Oracle 7+) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 3200 | bcrypt $2*$, Blowfish (Unix) | hashcat+john | none | - | - | - | - | T | T | medium | - |
| 3500 | md5(md5(md5($pass))) | hashcat | db_digest (registry(v1)) | md5(md5(md5_hex)) | utf8 then hex-strings | lowercase hex | 32-hex; triple chain | F | F | high | - |
| 3610 | md5(md5(md5($pass)).$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 3710 | md5($salt.md5($pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 3711 | MediaWiki B type | hashcat+john | potfile_job | - | - | - | - | F | F | high | - |
| 3730 | Dahua NVR/DVR/HVR (md5($salt1.strtoupper(md5($salt2.$pass)))) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 3800 | md5($salt.$pass.$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 3910 | md5(md5($pass).md5($salt)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 4010 | md5($salt.md5($salt.$pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 4110 | md5($salt.md5($pass.$salt)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 4300 | md5(strtoupper(md5($pass))) | hashcat | db_digest (registry(v1)) | md5(UPPER(md5_hex($pass))) | utf8 then uppercase hex-string | lowercase hex | 32-hex; strtoupper on INTERMEDIATE | F | F | high | - |
| 4400 | md5(sha1($pass)) | hashcat | db_digest (registry(v1)) | md5(sha1_hex($pass)) | utf8 then hex-string | lowercase hex | 32-hex | F | F | high | - |
| 4410 | md5(sha1($pass).$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 4420 | md5(sha1($pass.$salt)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 4430 | md5(sha1($salt.$pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 4500 | sha1(sha1($pass)) | hashcat | db_digest (registry(v1)) | sha1(sha1_hex($pass)) | utf8 then hex-string | lowercase hex | 40-hex (vs 300 raw!) | F | F | high | - |
| 4510 | sha1(sha1($pass).$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 4520 | sha1($salt.sha1($pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 4521 | Redmine | hashcat | potfile_job | - | - | - | - | F | F | high | - |
| 4522 | PunBB | hashcat | potfile_job | - | - | - | - | F | F | high | - |
| 4700 | sha1(md5($pass)) | hashcat | db_digest (registry(v1)) | sha1(md5_hex($pass)) | utf8 then hex-string | lowercase hex | 40-hex | F | F | high | - |
| 4710 | sha1(md5($pass).$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 4711 | Huawei sha1(md5($pass).$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 4800 | iSCSI CHAP authentication, MD5(CHAP)7 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 4900 | sha1($salt.$pass.$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 5000 | sha1(sha1($salt.$pass.$salt)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 5100 | Half MD5 | hashcat | db_digest (registry(v1)) | md5, keep first 16 hex chars | utf8 | lowercase hex (truncated) | bare 16-hex; full digests NEVER match | F | F | high | - |
| 5200 | Password Safe v3 | hashcat | none | - | - | - | - | F | T | medium | - |
| 5300 | IKE-PSK MD5 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 5400 | IKE-PSK SHA1 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 5500 | NetNTLMv1 / NetNTLMv1+ESS | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 5600 | NetNTLMv2 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 5700 | Cisco-IOS type 4 (SHA256) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 5720 | Cisco-ISE Hashed Password (SHA256) | hashcat | none | - | - | - | - | T | T | medium | - |
| 5800 | Samsung Android Password/PIN | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 6000 | RIPEMD-160 | hashcat+john | db_digest (registry(v1)) | ripemd-160 | utf8 | lowercase hex | bare 40-hex | F | F | high | - |
| 6050 | HMAC-RIPEMD160 (key = $pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 6060 | HMAC-RIPEMD160 (key = $salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 6100 | Whirlpool | hashcat+john | db_digest (registry(wave2-dep)) | whirlpool | utf8 | lowercase hex | bare 128-hex | F | F | high | - |
| 6211 | TrueCrypt 5.0+ PBKDF2-HMAC-RIPEMD160 + AES (legacy) | hashcat | none | - | - | - | - | T | T | medium | - |
| 6212 | TrueCrypt 5.0+ PBKDF2-HMAC-RIPEMD160 + AES-Twofish (legacy) | hashcat | none | - | - | - | - | T | T | medium | - |
| 6213 | TrueCrypt 5.0+ PBKDF2-HMAC-RIPEMD160 + AES-Twofish-Serpent (legacy) | hashcat | none | - | - | - | - | T | T | medium | - |
| 6221 | TrueCrypt 5.0+ SHA512 + AES (legacy) | hashcat | none | - | - | - | - | T | T | medium | - |
| 6222 | TrueCrypt 5.0+ SHA512 + AES-Twofish (legacy) | hashcat | none | - | - | - | - | T | T | medium | - |
| 6223 | TrueCrypt 5.0+ SHA512 + AES-Twofish-Serpent (legacy) | hashcat | none | - | - | - | - | T | T | medium | - |
| 6231 | TrueCrypt 5.0+ Whirlpool + AES (legacy) | hashcat | none | - | - | - | - | T | T | medium | - |
| 6232 | TrueCrypt 5.0+ Whirlpool + AES-Twofish (legacy) | hashcat | none | - | - | - | - | T | T | medium | - |
| 6233 | TrueCrypt 5.0+ Whirlpool + AES-Twofish-Serpent (legacy) | hashcat | none | - | - | - | - | T | T | medium | - |
| 6241 | TrueCrypt 5.0+ PBKDF2-HMAC-RIPEMD160 + AES + boot (legacy) | hashcat | none | - | - | - | - | T | T | medium | - |
| 6242 | TrueCrypt 5.0+ PBKDF2-HMAC-RIPEMD160 + AES-Twofish + boot (legacy) | hashcat | none | - | - | - | - | T | T | medium | - |
| 6243 | TrueCrypt 5.0+ PBKDF2-HMAC-RIPEMD160 + AES-Twofish-Serpent + boot (legacy) | hashcat | none | - | - | - | - | T | T | medium | - |
| 6300 | AIX {smd5} | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 6400 | AIX {ssha256} | hashcat+john | potfile_job | - | - | - | - | T | T | high | - |
| 6500 | AIX {ssha512} | hashcat+john | potfile_job | - | - | - | - | T | T | high | - |
| 6600 | 1Password, agilekeychain | hashcat | none | - | - | - | - | T | T | medium | - |
| 6700 | AIX {ssha1} | hashcat+john | potfile_job | - | - | - | - | T | T | high | - |
| 6800 | LastPass + LastPass sniffed4 | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 6900 | GOST R 34.11-94 | hashcat+john | db_digest (registry(wave2-dep)) | gost r34.11-94 | utf8 | lowercase hex | bare 64-hex | F | F | high | - |
| 7000 | FortiGate (FortiOS) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 7100 | macOS v10.8+ (PBKDF2-SHA512) | hashcat+john | potfile_job | - | - | - | - | T | T | high | - |
| 7200 | GRUB 2 | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 7300 | IPMI2 RAKP HMAC-SHA1 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 7350 | IPMI2 RAKP HMAC-MD5 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 7400 | sha256crypt $5$, SHA256 (Unix)2 | hashcat+john | potfile_job | - | - | - | - | T | T | high | - |
| 7401 | MySQL $A$ (sha256crypt)19 | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 7500 | Kerberos 5, etype 23, AS-REQ Pre-Auth | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 7700 | SAP CODVN B (BCODE) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 7701 | SAP CODVN B (BCODE) fromRFC_READ_TABLE | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 7800 | SAP CODVN F/G (PASSCODE) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 7801 | SAP CODVN F/G (PASSCODE) fromRFC_READ_TABLE | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 7900 | Drupal7 | hashcat+john | potfile_job | - | - | - | - | F | T | high | - |
| 8000 | Sybase ASE | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 8100 | Citrix NetScaler (SHA1) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 8200 | 1Password, cloudkeychain | hashcat | none | - | - | - | - | T | T | medium | - |
| 8300 | DNSSEC (NSEC3) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 8400 | WBB3 (Woltlab Burning Board) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 8500 | RACF | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 8501 | AS/400 DES | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 8600 | Lotus Notes/Domino 5 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 8700 | Lotus Notes/Domino 6 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 8800 | Android FDE <= 4.3 | hashcat | none | - | - | - | - | T | T | medium | - |
| 8900 | scrypt | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 9000 | Password Safe v2 | hashcat | none | - | - | - | - | T | T | medium | - |
| 9100 | Lotus Notes/Domino 8 | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 9200 | Cisco-IOS $8$ (PBKDF2-SHA256) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 9300 | Cisco-IOS $9$ (scrypt) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 9400 | MS Office 2007 | hashcat+john | potfile_job | - | - | - | - | T | T | high | - |
| 9500 | MS Office 2010 | hashcat+john | potfile_job | - | - | - | - | T | T | high | - |
| 9600 | MS Office 2013 | hashcat+john | potfile_job | - | - | - | - | T | T | high | - |
| 9700 | MS Office ⇐ 2003 MD5 + RC4, oldoffice$0, oldoffice$1 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 9710 | MS Office ⇐ 2003 $0/$1, MD5 + RC4, collider #123 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 9720 | MS Office ⇐ 2003 $0/$1, MD5 + RC4, collider #2 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 9800 | MS Office ⇐ 2003 SHA1 + RC4, oldoffice$3, oldoffice$4 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 9810 | MS Office ⇐ 2003 $3, SHA1 + RC4, collider #124 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 9820 | MS Office ⇐ 2003 $3, SHA1 + RC4, collider #2 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 9900 | Radmin2 | hashcat | db_digest (registry(wave2)) | md5 with fixed internal prefix (radmin2) | utf8 | lowercase hex | bare 32-hex; verify prefix bytes vs engine before enabling | F | F | high | - |
| 10000 | Django (PBKDF2-SHA256) | hashcat | none | - | - | - | - | T | T | medium | - |
| 10100 | SipHash | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 10200 | CRAM-MD5 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 10300 | SAP CODVN H (PWDSALTEDHASH) iSSHA-1 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 10400 | PDF 1.1 - 1.3 (Acrobat 2 - 4) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 10410 | PDF 1.1 - 1.3 (Acrobat 2 - 4), collider #125 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 10420 | PDF 1.1 - 1.3 (Acrobat 2 - 4), collider #2 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 10500 | PDF 1.4 - 1.6 (Acrobat 5 - 8) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 10510 | PDF 1.3 - 1.6 (Acrobat 4 - 8) w/ RC4-40 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 10600 | PDF 1.7 Level 3 (Acrobat 9) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 10700 | PDF 1.7 Level 8 (Acrobat 10 - 11) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 10800 | SHA2-384 | hashcat+john | db_digest (registry(v1)) | SEE classification audit (deferred) | - | - | - | F | F | high | - |
| 10810 | sha384($pass.$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 10820 | sha384($salt.$pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 10830 | sha384(utf16le($pass).$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 10840 | sha384($salt.utf16le($pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 10870 | sha384(utf16le($pass)) | hashcat | db_digest (registry(v1)) | SEE classification audit (deferred) | - | - | - | F | F | high | - |
| 10900 | PBKDF2-HMAC-SHA256 | hashcat | none | - | - | - | - | T | T | medium | - |
| 10901 | RedHat 389-DS LDAP (PBKDF2-HMAC-SHA256) | hashcat | none | - | - | - | - | T | T | medium | - |
| 11000 | PrestaShop | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 11100 | PostgreSQL CRAM (MD5) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 11200 | MySQL CRAM (SHA1) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 11300 | Bitcoin/Litecoin wallet.dat | hashcat+john | none | - | - | - | - | T | T | medium | - |
| 11400 | SIP digest authentication (MD5) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 11500 | CRC325 | hashcat | none | - | - | - | - | F | F | medium | - |
| 11600 | 7-Zip | hashcat+john | none | - | - | - | - | T | T | medium | - |
| 11700 | GOST R 34.11-2012 (Streebog) 256-bit, big-endian | hashcat | db_digest (registry(wave2-dep)) | streebog-256 big-endian | utf8 | lowercase hex | bare 64-hex | F | F | high | - |
| 11750 | HMAC-Streebog-256 (key = $pass), big-endian | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 11760 | HMAC-Streebog-256 (key = $salt), big-endian | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 11800 | GOST R 34.11-2012 (Streebog) 512-bit, big-endian | hashcat | db_digest (registry(wave2-dep)) | streebog-512 big-endian | utf8 | lowercase hex | bare 128-hex | F | F | high | - |
| 11850 | HMAC-Streebog-512 (key = $pass), big-endian | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 11860 | HMAC-Streebog-512 (key = $salt), big-endian | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 11900 | PBKDF2-HMAC-MD5 | hashcat | none | - | - | - | - | T | T | medium | - |
| 12000 | PBKDF2-HMAC-SHA1 | hashcat | none | - | - | - | - | T | T | medium | - |
| 12001 | Atlassian (PBKDF2-HMAC-SHA1) | hashcat | none | - | - | - | - | T | T | medium | - |
| 12100 | PBKDF2-HMAC-SHA512 | hashcat | none | - | - | - | - | T | T | medium | - |
| 12150 | Apache Shiro 1 SHA-512 | hashcat | none | - | - | - | - | T | T | medium | - |
| 12200 | eCryptfs | hashcat | none | - | - | - | - | T | T | medium | - |
| 12300 | Oracle T: Type (Oracle 12+) | hashcat | none | - | - | - | - | T | T | medium | - |
| 12400 | BSDi Crypt, Extended DES | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 12500 | RAR3-hp | hashcat+john | none | - | - | - | - | T | T | medium | - |
| 12600 | ColdFusion 10+ | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 12700 | Blockchain, My Wallet | hashcat | none | - | - | - | - | F | T | medium | - |
| 12800 | MS-AzureSync PBKDF2-HMAC-SHA256 | hashcat | none | - | - | - | - | T | T | medium | - |
| 12900 | Android FDE (Samsung DEK) | hashcat | none | - | - | - | - | T | T | medium | - |
| 13000 | RAR5 | hashcat+john | none | - | - | - | - | T | T | medium | - |
| 13100 | Kerberos 5, etype 23, TGS-REP | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 13200 | AxCrypt 1 | hashcat | none | - | - | - | - | T | T | medium | - |
| 13300 | AxCrypt 1 in-memory SHA113 | hashcat | none | - | - | - | - | T | F | medium | - |
| 13400 | KeePass 1 AES / without keyfile | hashcat+john | none | - | - | - | - | T | T | medium | - |
| 13500 | PeopleSoft PS_TOKEN | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 13600 | WinZip | hashcat+john | none | - | - | - | - | T | T | medium | - |
| 13711 | VeraCrypt PBKDF2-HMAC-RIPEMD160 + AES (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13712 | VeraCrypt PBKDF2-HMAC-RIPEMD160 + AES-Twofish (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13713 | VeraCrypt PBKDF2-HMAC-RIPEMD160 + Serpent-Twofish-AES (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13721 | VeraCrypt PBKDF2-HMAC-SHA512 + AES (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13722 | VeraCrypt PBKDF2-HMAC-SHA512 + AES-Twofish (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13723 | VeraCrypt PBKDF2-HMAC-SHA512 + Serpent-Twofish-AES (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13731 | VeraCrypt PBKDF2-HMAC-Whirlpool + AES (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13732 | VeraCrypt PBKDF2-HMAC-Whirlpool + AES-Twofish (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13733 | VeraCrypt PBKDF2-HMAC-Whirlpool + Serpent-Twofish-AES (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13741 | VeraCrypt PBKDF2-HMAC-RIPEMD160 + boot-mode + AES (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13742 | VeraCrypt PBKDF2-HMAC-RIPEMD160 + boot-mode + AES-Twofish (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13743 | VeraCrypt PBKDF2-HMAC-RIPEMD160 + boot-mode + AES-Twofish-Serpent (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13751 | VeraCrypt PBKDF2-HMAC-SHA256 + AES (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13752 | VeraCrypt PBKDF2-HMAC-SHA256 + AES-Twofish (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13753 | VeraCrypt PBKDF2-HMAC-SHA256 + Serpent-Twofish-AES (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13761 | VeraCrypt PBKDF2-HMAC-SHA256 + boot-mode + Twofish (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13762 | VeraCrypt PBKDF2-HMAC-SHA256 + boot-mode + Serpent-AES (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13763 | VeraCrypt PBKDF2-HMAC-SHA256 + boot-mode + Serpent-Twofish-AES (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13771 | VeraCrypt Streebog-512 + XTS 512 bit (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13772 | VeraCrypt Streebog-512 + XTS 1024 bit (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13773 | VeraCrypt Streebog-512 + XTS 1536 bit (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13781 | VeraCrypt Streebog-512 + XTS 512 bit + boot-mode (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13782 | VeraCrypt Streebog-512 + XTS 1024 bit + boot-mode (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13783 | VeraCrypt Streebog-512 + XTS 1536 bit + boot-mode (legacy) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 13800 | Windows Phone 8+ PIN/password | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 13900 | OpenCart | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 14000 | DES (PT = $salt, key = $pass)8 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 14100 | 3DES (PT = $salt, key = $pass)9 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 14200 | RACF KDFAES | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 14400 | sha1(CX) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 14500 | Linux Kernel CryptoAPI(2.4) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 14600 | LUKS v1 (legacy)10 | hashcat | none | - | - | - | - | T | T | medium | - |
| 14700 | iTunes backup < 10.011 | hashcat+john | none | - | - | - | - | T | T | medium | - |
| 14800 | iTunes backup >= 10.011 | hashcat+john | none | - | - | - | - | T | T | medium | - |
| 14900 | Skip32 (PT = $salt, key = $pass)12 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 15000 | FileZilla Server >= 0.9.55 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 15100 | Juniper/NetBSD sha1crypt | hashcat+john | none | - | - | - | - | T | T | medium | - |
| 15200 | Blockchain, My Wallet, V2 | hashcat | none | - | - | - | - | T | T | medium | - |
| 15300 | DPAPI masterkey file v1 + local context | hashcat | none | - | - | - | - | T | T | medium | - |
| 15310 | DPAPI masterkey file v1 (context 3) | hashcat | none | - | - | - | - | T | T | medium | - |
| 15400 | ChaCha2020 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 15500 | JKS Java Key Store Private Keys (SHA1) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 15600 | Ethereum Wallet, PBKDF2-HMAC-SHA256 | hashcat+john | none | - | - | - | - | T | T | medium | - |
| 15700 | Ethereum Wallet, SCRYPT | hashcat | none | - | - | - | - | T | T | medium | - |
| 15900 | DPAPI masterkey file v2 + Active Directory domain context | hashcat | none | - | - | - | - | T | T | medium | - |
| 15910 | DPAPI masterkey file v2 (context 3) | hashcat | none | - | - | - | - | T | T | medium | - |
| 16000 | Tripcode | hashcat | none | - | - | - | - | F | F | medium | - |
| 16100 | TACACS+ | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 16200 | Apple Secure Notes | hashcat | none | - | - | - | - | F | T | medium | - |
| 16300 | Ethereum Pre-Sale Wallet, PBKDF2-HMAC-SHA256 | hashcat+john | potfile_job | - | - | - | - | T | T | high | - |
| 16400 | CRAM-MD5 Dovecot | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 16500 | JWT (JSON Web Token) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 16501 | Perl Mojolicious session cookie (HMAC-SHA256, >= v9.19) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 16600 | Electrum Wallet (Salt-Type 1-3) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 16700 | FileVault 2 | hashcat | none | - | - | - | - | T | T | medium | - |
| 16800 | WPA-PMKID-PBKDF21 | hashcat | none | - | - | - | - | T | T | medium | - |
| 16801 | WPA-PMKID-PMK15 | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 16900 | Ansible Vault | hashcat | none | - | - | - | - | T | T | medium | - |
| 17010 | GPG (AES-128/AES-256 (SHA-1($pass))) | hashcat | none | - | - | - | - | T | T | medium | - |
| 17020 | GPG (AES-128/AES-256 (SHA-512($pass))) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 17030 | GPG (AES-128/AES-256 (SHA-256($pass))) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 17040 | GPG (CAST5 (SHA-1($pass))) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 17050 | GPG (AES-OCB-128 (SHA-1($pass))) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 17200 | PKZIP (Compressed) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 17210 | PKZIP (Uncompressed) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 17220 | PKZIP (Compressed Multi-File) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 17225 | PKZIP (Mixed Multi-File) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 17230 | PKZIP (Mixed Multi-File Checksum-Only) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 17300 | SHA3-224 | hashcat | db_digest (registry(v1)) | sha3-224 (FIPS) | utf8 | lowercase hex | bare 56-hex | F | F | high | - |
| 17400 | SHA3-256 | hashcat+john | db_digest (registry(v1)) | sha3-256 (FIPS) | utf8 | lowercase hex | bare 64-hex | F | F | high | - |
| 17500 | SHA3-384 | hashcat | db_digest (registry(v1)) | sha3-384 (FIPS) | utf8 | lowercase hex | bare 96-hex | F | F | high | - |
| 17600 | SHA3-512 | hashcat+john | db_digest (registry(v1)) | sha3-512 (FIPS) | utf8 | lowercase hex | bare 128-hex | F | F | high | - |
| 17700 | Keccak-224 | hashcat | db_digest (registry(v1)) | keccak-224 (legacy 0x01 padding) | utf8 | lowercase hex | bare 56-hex; NOT sha3 | F | F | high | - |
| 17800 | Keccak-256 | hashcat | db_digest (registry(v1)) | keccak-256 (legacy) | utf8 | lowercase hex | bare 64-hex; NOT sha3 | F | F | high | - |
| 17900 | Keccak-384 | hashcat | db_digest (registry(v1)) | keccak-384 (legacy) | utf8 | lowercase hex | bare 96-hex; NOT sha3 | F | F | high | - |
| 18000 | Keccak-512 | hashcat | db_digest (registry(v1)) | keccak-512 (legacy) | utf8 | lowercase hex | bare 128-hex; NOT sha3 | F | F | high | - |
| 18100 | TOTP (HMAC-SHA1) | hashcat | none | - | - | - | - | T | F | medium | - |
| 18200 | Kerberos 5, etype 23, AS-REP | hashcat | none | - | - | - | - | T | T | medium | - |
| 18300 | Apple File System (APFS) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 18400 | Open Document Format (ODF) 1.2 (SHA-256, AES) | hashcat | none | - | - | - | - | T | T | medium | - |
| 18500 | sha1(md5(md5($pass))) | hashcat | db_digest (registry(v1)) | sha1(md5(md5_hex)) | utf8 then hex-strings | lowercase hex | 40-hex | F | F | high | - |
| 18600 | Open Document Format (ODF) 1.1 (SHA-1, Blowfish) | hashcat | none | - | - | - | - | T | T | medium | - |
| 18700 | Java Object hashCode() | hashcat | none | - | - | - | - | F | T | medium | - |
| 18800 | Blockchain, My Wallet, Second Password (SHA256) | hashcat | none | - | - | - | - | T | T | medium | - |
| 18900 | Android Backup | hashcat+john | none | - | - | - | - | T | T | medium | - |
| 19000 | QNX /etc/shadow (MD5) | hashcat | none | - | - | - | - | T | T | medium | - |
| 19100 | QNX /etc/shadow (SHA256) | hashcat | none | - | - | - | - | T | T | medium | - |
| 19200 | QNX /etc/shadow (SHA512) | hashcat | none | - | - | - | - | T | T | medium | - |
| 19210 | QNX 7 /etc/shadow (SHA512) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 19300 | sha1($salt1.$pass.$salt2) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 19500 | Ruby on Rails Restful-Authentication | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 19600 | Kerberos 5, etype 17, TGS-REP (AES128-CTS-HMAC-SHA1-96) | hashcat | none | - | - | - | - | T | T | medium | - |
| 19700 | Kerberos 5, etype 18, TGS-REP (AES256-CTS-HMAC-SHA1-96) | hashcat | none | - | - | - | - | T | T | medium | - |
| 19800 | Kerberos 5, etype 17, Pre-Auth | hashcat | none | - | - | - | - | T | T | medium | - |
| 19900 | Kerberos 5, etype 18, Pre-Auth | hashcat | none | - | - | - | - | T | T | medium | - |
| 20011 | DiskCryptor SHA512 + XTS 512 bit (AES) | hashcat | none | - | - | - | - | T | T | medium | - |
| 20012 | DiskCryptor SHA512 + XTS 1024 bit (AES-Twofish) | hashcat | none | - | - | - | - | T | T | medium | - |
| 20013 | DiskCryptor SHA512 + XTS 1536 bit (AES-Twofish-Serpent) | hashcat | none | - | - | - | - | T | T | medium | - |
| 20200 | Python passlib pbkdf2-sha512 | hashcat | none | - | - | - | - | T | T | medium | - |
| 20300 | Python passlib pbkdf2-sha256 | hashcat+john | none | - | - | - | - | T | T | medium | - |
| 20400 | Python passlib pbkdf2-sha1 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 20500 | PKZIP Master Key | hashcat | none | - | - | - | - | T | F | medium | - |
| 20510 | PKZIP Master Key (6 byte optimization)17 | hashcat | none | - | - | - | - | T | F | medium | - |
| 20600 | Oracle Transportation Management (SHA256) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 20710 | sha256(sha256($pass).$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 20711 | AuthMe sha256 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 20712 | RSA Security Analytics / NetWitness (sha256) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 20720 | sha256($salt.sha256($pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 20730 | sha256(sha256($pass.$salt)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 20800 | sha256(md5($pass)) | hashcat | db_digest (registry(v1)) | sha256(md5_hex($pass)) | utf8 then hex-string | lowercase hex | 64-hex | F | F | high | - |
| 20900 | md5(sha1($pass).md5($pass).sha1($pass)) | hashcat | db_digest (registry(v1)) | md5(sha1_hex . md5_hex . sha1_hex) | utf8 then concat hex-strings | lowercase hex | 32-hex over 100-char concat | F | F | high | - |
| 21000 | BitShares v0.x - sha512(sha512_bin(pass)) | hashcat | db_digest (registry(v1)) | sha512 over RAW sha512 bytes | utf8 then raw digest | lowercase hex | 128-hex; '_bin' = raw chaining | F | F | high | - |
| 21100 | sha1(md5($pass.$salt)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 21200 | md5(sha1($salt).md5($pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 21300 | md5($salt.sha1($salt.$pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 21310 | md5($salt1.sha1($salt2.$pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 21400 | sha256(sha256_bin($pass)) | hashcat | db_digest (registry(v1)) | sha256 over RAW sha256 bytes | utf8 then raw digest | lowercase hex | 64-hex; '_bin' chaining | F | F | high | - |
| 21420 | sha256($salt.sha256_bin($pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 21500 | SolarWinds Orion | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 21501 | SolarWinds Orion v2 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 21600 | Web2py pbkdf2-sha512 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 21700 | Electrum Wallet (Salt-Type 4) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 21800 | Electrum Wallet (Salt-Type 5) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 21900 | md5(md5(md5($pass.$salt1)).$salt2) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 22000 | WPA-PBKDF2-PMKID+EAPOL1 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 22001 | WPA-PMK-PMKID+EAPOL18 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 22100 | BitLocker | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 22200 | Citrix NetScaler (SHA512) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 22300 | sha256($salt.$pass.$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 22301 | Telegram Mobile App Passcode (SHA256) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 22400 | AES Crypt (SHA256) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 22500 | MultiBit Classic .key (MD5) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 22600 | Telegram Desktop < v2.1.14 (PBKDF2-HMAC-SHA1) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 22700 | MultiBit HD (scrypt) | hashcat | none | - | - | - | - | T | T | medium | - |
| 22800 | Simpla CMS - md5($salt.$pass.md5($pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 22911 | RSA/DSA/EC/OpenSSH Private Keys ($0$) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 22921 | RSA/DSA/EC/OpenSSH Private Keys ($6$) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 22931 | RSA/DSA/EC/OpenSSH Private Keys ($1, $3$) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 22941 | RSA/DSA/EC/OpenSSH Private Keys ($4$) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 22951 | RSA/DSA/EC/OpenSSH Private Keys ($5$) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 23001 | SecureZIP AES-128 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 23002 | SecureZIP AES-192 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 23003 | SecureZIP AES-256 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 23100 | Apple Keychain | hashcat | none | - | - | - | - | T | T | medium | - |
| 23200 | XMPP SCRAM PBKDF2-SHA1 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 23300 | Apple iWork | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 23400 | Bitwarden | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 23500 | AxCrypt 2 AES-128 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 23600 | AxCrypt 2 AES-256 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 23700 | RAR3-p (Uncompressed) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 23800 | RAR3-p (Compressed) | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 23900 | BestCrypt v3 Volume Encryption | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 24000 | BestCrypt v4 Volume Encryption | hashcat | none | - | - | - | - | T | T | medium | - |
| 24100 | MongoDB ServerKey SCRAM-SHA-1 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 24200 | MongoDB ServerKey SCRAM-SHA-256 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 24300 | sha1($salt.sha1($pass.$salt)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 24410 | PKCS#8 Private Keys (PBKDF2-HMAC-SHA1 + 3DES/AES) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 24420 | PKCS#8 Private Keys (PBKDF2-HMAC-SHA256 + 3DES/AES) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 24500 | Telegram Desktop >= v2.1.14 (PBKDF2-HMAC-SHA512) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 24600 | SQLCipher | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 24700 | Stuffit5 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 24800 | Umbraco HMAC-SHA1 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 24900 | Dahua Authentication MD5 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 24901 | Besder Authentication MD5 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 25000 | SNMPv3 HMAC-MD5-96/HMAC-SHA1-968 | hashcat | none | - | - | - | - | T | T | medium | - |
| 25100 | SNMPv3 HMAC-MD5-968 | hashcat | none | - | - | - | - | T | T | medium | - |
| 25200 | SNMPv3 HMAC-SHA1-968 | hashcat | none | - | - | - | - | T | T | medium | - |
| 25300 | MS Office 2016 - SheetProtection | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 25400 | PDF 1.4 - 1.6 (Acrobat 5 - 8) - user and owner pass | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 25500 | Stargazer Stellar Wallet XLM | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 25600 | bcrypt(md5($pass)) / bcryptmd5 | hashcat | none | - | - | - | - | T | T | medium | - |
| 25700 | MurmurHash | hashcat | none | - | - | - | - | F | F | medium | - |
| 25800 | bcrypt(sha1($pass)) / bcryptsha1 | hashcat | none | - | - | - | - | T | T | medium | - |
| 25900 | KNX IP Secure - Device Authentication Code | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 26000 | Mozilla key3.db | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 26100 | Mozilla key4.db | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 26200 | OpenEdge Progress Encode | hashcat | potfile_job | - | - | - | - | F | F | high | - |
| 26300 | FortiGate256 (FortiOS256) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 26401 | AES-128-ECB NOKDF (PT = $salt, key = $pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 26402 | AES-192-ECB NOKDF (PT = $salt, key = $pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 26403 | AES-256-ECB NOKDF (PT = $salt, key = $pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 26500 | iPhone passcode (UID key + System Keybag) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 26600 | MetaMask Wallet8 | hashcat | none | - | - | - | - | T | T | medium | - |
| 26610 | MetaMask Wallet (short hash, plaintext check)8 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 26700 | SNMPv3 HMAC-SHA224-1288 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 26800 | SNMPv3 HMAC-SHA256-19288 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 26900 | SNMPv3 HMAC-SHA384-2568 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 27000 | NetNTLMv1 / NetNTLMv1+ESS (NT)22 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 27100 | NetNTLMv2 (NT)22 | hashcat+john | potfile_job | - | - | - | - | T | F | high | - |
| 27200 | Ruby on Rails Restful Auth (one round, no sitekey) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 27300 | SNMPv3 HMAC-SHA512-3848 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 27400 | VMware VMX (PBKDF2-HMAC-SHA1 + AES-256-CBC) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 27500 | VirtualBox (PBKDF2-HMAC-SHA256 & AES-128-XTS) | hashcat | none | - | - | - | - | T | T | medium | - |
| 27600 | VirtualBox (PBKDF2-HMAC-SHA256 & AES-256-XTS) | hashcat | none | - | - | - | - | T | T | medium | - |
| 27700 | MultiBit Classic .wallet (scrypt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 27800 | MurmurHash3 | hashcat | none | - | - | - | - | F | F | medium | - |
| 27900 | CRC32C | hashcat | none | - | - | - | - | F | F | medium | - |
| 28000 | CRC64Jones | hashcat | none | - | - | - | - | F | F | medium | - |
| 28100 | Windows Hello PIN/Password | hashcat | none | - | - | - | - | T | T | medium | - |
| 28200 | Exodus Desktop Wallet (scrypt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 28300 | Teamspeak 3 (channel hash) | hashcat | potfile_job | - | - | - | - | F | F | high | - |
| 28400 | bcrypt(sha512($pass)) / bcryptsha512 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 28501 | Bitcoin WIF private key (P2PKH), compressed26 | hashcat | none | - | - | - | - | T | F | medium | - |
| 28502 | Bitcoin WIF private key (P2PKH), uncompressed27 | hashcat | none | - | - | - | - | T | F | medium | - |
| 28503 | Bitcoin WIF private key (P2WPKH, Bech32), compressed28 | hashcat | none | - | - | - | - | T | F | medium | - |
| 28504 | Bitcoin WIF private key (P2WPKH, Bech32), uncompressed29 | hashcat | none | - | - | - | - | T | F | medium | - |
| 28505 | Bitcoin WIF private key (P2SH(P2WPKH)), compressed30 | hashcat | none | - | - | - | - | T | F | medium | - |
| 28506 | Bitcoin WIF private key (P2SH(P2WPKH)), uncompressed31 | hashcat | none | - | - | - | - | T | F | medium | - |
| 28600 | PostgreSQL SCRAM-SHA-256 | hashcat | none | - | - | - | - | T | T | medium | - |
| 28700 | Amazon AWS4-HMAC-SHA256 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 28800 | Kerberos 5, etype 17, DB | hashcat | none | - | - | - | - | T | T | medium | - |
| 28900 | Kerberos 5, etype 18, DB | hashcat | none | - | - | - | - | T | T | medium | - |
| 29000 | sha1($salt.sha1(utf16le($username).':'.utf16le($pass))) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29100 | Flask Session Cookie ($salt.$salt.$pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29200 | Radmin3 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29311 | TrueCrypt RIPEMD160 + XTS 512 bit | hashcat | none | - | - | - | - | T | F | medium | - |
| 29312 | TrueCrypt RIPEMD160 + XTS 1024 bit | hashcat | none | - | - | - | - | T | F | medium | - |
| 29313 | TrueCrypt RIPEMD160 + XTS 1536 bit | hashcat | none | - | - | - | - | T | F | medium | - |
| 29321 | TrueCrypt SHA512 + XTS 512 bit | hashcat | none | - | - | - | - | T | F | medium | - |
| 29322 | TrueCrypt SHA512 + XTS 1024 bit | hashcat | none | - | - | - | - | T | F | medium | - |
| 29323 | TrueCrypt SHA512 + XTS 1536 bit | hashcat | none | - | - | - | - | T | F | medium | - |
| 29331 | TrueCrypt Whirlpool + XTS 512 bit | hashcat | none | - | - | - | - | T | F | medium | - |
| 29332 | TrueCrypt Whirlpool + XTS 1024 bit | hashcat | none | - | - | - | - | T | F | medium | - |
| 29333 | TrueCrypt Whirlpool + XTS 1536 bit | hashcat | none | - | - | - | - | T | F | medium | - |
| 29341 | TrueCrypt RIPEMD160 + XTS 512 bit + boot-mode | hashcat | none | - | - | - | - | T | F | medium | - |
| 29342 | TrueCrypt RIPEMD160 + XTS 1024 bit + boot-mode | hashcat | none | - | - | - | - | T | F | medium | - |
| 29343 | TrueCrypt RIPEMD160 + XTS 1536 bit + boot-mode | hashcat | none | - | - | - | - | T | F | medium | - |
| 29411 | VeraCrypt RIPEMD160 + XTS 512 bit | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29412 | VeraCrypt RIPEMD160 + XTS 1024 bit | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29413 | VeraCrypt RIPEMD160 + XTS 1536 bit | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29421 | VeraCrypt SHA512 + XTS 512 bit | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29422 | VeraCrypt SHA512 + XTS 1024 bit | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29423 | VeraCrypt SHA512 + XTS 1536 bit | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29431 | VeraCrypt Whirlpool + XTS 512 bit | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29432 | VeraCrypt Whirlpool + XTS 1024 bit | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29433 | VeraCrypt Whirlpool + XTS 1536 bit | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29441 | VeraCrypt RIPEMD160 + XTS 512 bit + boot-mode | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29442 | VeraCrypt RIPEMD160 + XTS 1024 bit + boot-mode | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29443 | VeraCrypt RIPEMD160 + XTS 1536 bit + boot-mode | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29451 | VeraCrypt SHA256 + XTS 512 bit | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29452 | VeraCrypt SHA256 + XTS 1024 bit | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29453 | VeraCrypt SHA256 + XTS 1536 bit | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29461 | VeraCrypt SHA256 + XTS 512 bit + boot-mode | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29462 | VeraCrypt SHA256 + XTS 1024 bit + boot-mode | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29463 | VeraCrypt SHA256 + XTS 1536 bit + boot-mode | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29471 | VeraCrypt Streebog-512 + XTS 512 bit | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29472 | VeraCrypt Streebog-512 + XTS 1024 bit | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29473 | VeraCrypt Streebog-512 + XTS 1536 bit | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29481 | VeraCrypt Streebog-512 + XTS 512 bit + boot-mode | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29482 | VeraCrypt Streebog-512 + XTS 1024 bit + boot-mode | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29483 | VeraCrypt Streebog-512 + XTS 1536 bit + boot-mode | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29511 | LUKS v1 SHA-1 + AES | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 29512 | LUKS v1 SHA-1 + Serpent | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 29513 | LUKS v1 SHA-1 + Twofish | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 29521 | LUKS v1 SHA-256 + AES | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 29522 | LUKS v1 SHA-256 + Serpent | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 29523 | LUKS v1 SHA-256 + Twofish | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 29531 | LUKS v1 SHA-512 + AES | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 29532 | LUKS v1 SHA-512 + Serpent | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 29533 | LUKS v1 SHA-512 + Twofish | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 29541 | LUKS v1 RIPEMD-160 + AES | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 29542 | LUKS v1 RIPEMD-160 + Serpent | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 29543 | LUKS v1 RIPEMD-160 + Twofish | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 29600 | Terra Station Wallet (AES256-CBC(PBKDF2($pass))) | hashcat | none | - | - | - | - | T | T | medium | - |
| 29700 | KeePass 1 (AES/Twofish) and KeePass 2 (AES) - keyfile only mode32 | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 29800 | Bisq .wallet (scrypt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29910 | ENCsecurity Datavault (PBKDF2/no keychain) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29920 | ENCsecurity Datavault (PBKDF2/keychain) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29930 | ENCsecurity Datavault (MD5/no keychain) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 29940 | ENCsecurity Datavault (MD5/keychain) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 30000 | Python Werkzeug MD5 (HMAC-MD5 (key = $salt)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 30120 | Python Werkzeug SHA256 (HMAC-SHA256 (key = $salt)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 30420 | DANE RFC7929/RFC8162 SHA2-256 | hashcat | potfile_job | - | - | - | - | F | F | high | - |
| 30500 | md5(md5($salt).md5(md5($pass))) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 30600 | bcrypt(sha256($pass)) / bcryptsha256 | hashcat | none | - | - | - | - | T | T | medium | - |
| 30601 | bcrypt(HMAC-SHA256($pass)) | hashcat | none | - | - | - | - | T | T | medium | - |
| 30700 | AnopeIRCServices (enc_sha256) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 30901 | Bitcoin raw private key (P2PKH), compressed33 | hashcat | none | - | - | - | - | T | F | medium | - |
| 30902 | Bitcoin raw private key (P2PKH), uncompressed34 | hashcat | none | - | - | - | - | T | F | medium | - |
| 30903 | Bitcoin raw private key (P2WPKH, Bech32), compressed35 | hashcat | none | - | - | - | - | T | F | medium | - |
| 30904 | Bitcoin raw private key (P2WPKH, Bech32), uncompressed36 | hashcat | none | - | - | - | - | T | F | medium | - |
| 30905 | Bitcoin raw private key (P2SH(P2WPKH)), compressed37 | hashcat | none | - | - | - | - | T | F | medium | - |
| 30906 | Bitcoin raw private key (P2SH(P2WPKH)), uncompressed38 | hashcat | none | - | - | - | - | T | F | medium | - |
| 31000 | BLAKE2s-256 | hashcat | db_digest (registry(v1)) | blake2s-256 | utf8 | lowercase hex | "$BLAKE2$" prefix + 64-hex | F | F | high | - |
| 31100 | SM3 | hashcat | db_digest (registry(wave2-dep)) | sm3 | utf8 | lowercase hex | bare 64-hex | F | F | high | - |
| 31200 | Veeam VBK | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 31300 | MS SNTP | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 31400 | SecureCRT MasterPassphrase v2 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 31500 | Domain Cached Credentials (DCC), MS Cache (NT) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 31600 | Domain Cached Credentials 2 (DCC2), MS Cache 2, (NT) | hashcat | none | - | - | - | - | T | T | medium | - |
| 31700 | md5(md5(md5($pass).$salt1).$salt2) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 31800 | 1Password, mobilekeychain (1Password 8) | hashcat | none | - | - | - | - | T | T | medium | - |
| 31900 | MetaMask Mobile Wallet | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 32000 | NetIQ SSPR (MD5) | hashcat | none | - | - | - | - | F | F | medium | - |
| 32010 | NetIQ SSPR (SHA1) | hashcat | none | - | - | - | - | F | F | medium | - |
| 32020 | NetIQ SSPR (SHA-1 with Salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 32030 | NetIQ SSPR (SHA-256 with Salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 32031 | Adobe AEM (SSPR, SHA-256 with Salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 32040 | NetIQ SSPR (SHA-512 with Salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 32041 | Adobe AEM (SSPR, SHA-512 with Salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 32050 | NetIQ SSPR (PBKDF2WithHmacSHA1) | hashcat | none | - | - | - | - | T | T | medium | - |
| 32060 | NetIQ SSPR (PBKDF2WithHmacSHA256) | hashcat | none | - | - | - | - | T | T | medium | - |
| 32070 | NetIQ SSPR (PBKDF2WithHmacSHA512) | hashcat | none | - | - | - | - | T | T | medium | - |
| 32100 | Kerberos 5, etype 17, AS-REP | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 32200 | Kerberos 5, etype 18, AS-REP | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 32300 | Empire CMS (Admin password) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 32410 | sha512(sha512($pass).$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 32420 | sha512(sha512_bin($pass).$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 32500 | Dogechain.info Wallet | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 32600 | CubeCart (whirlpool($salt.$pass.$salt)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 32700 | Kremlin Encrypt 3.0 w/NewDES | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 32800 | md5(sha1(md5($pass))) | hashcat | db_digest (registry(v1)) | md5(sha1_hex(md5_hex($pass))) | utf8 then hex-strings | lowercase hex | 32-hex | F | F | high | - |
| 32900 | PBKDF1-SHA1 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 33000 | md5($salt1.$pass.$salt2) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 33100 | md5($salt.md5($pass).$salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 33300 | HMAC-BLAKE2S (key = $pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 33400 | mega.nz password-protected link (PBKDF2-HMAC-SHA512) | hashcat | none | - | - | - | - | T | T | medium | - |
| 33500 | RC4 40-bit DropN | hashcat | none | - | - | - | - | F | F | medium | - |
| 33501 | RC4 72-bit DropN | hashcat | none | - | - | - | - | F | F | medium | - |
| 33502 | RC4 104-bit DropN | hashcat | none | - | - | - | - | F | F | medium | - |
| 33600 | RIPEMD-320 | hashcat | db_digest (registry(wave2-dep)) | ripemd-320 | utf8 | lowercase hex | bare 80-hex | F | F | high | - |
| 33650 | HMAC-RIPEMD320 (key = $pass) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 33660 | HMAC-RIPEMD320 (key = $salt) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 33700 | Microsoft Online Account (PBKDF2-HMAC-SHA256 + AES256) | hashcat | none | - | - | - | - | T | T | medium | - |
| 33800 | WBB4 (Woltlab Burning Board) [bcrypt(bcrypt($pass))] | hashcat | none | - | - | - | - | T | T | medium | - |
| 33900 | Citrix NetScaler (PBKDF2-HMAC-SHA256) | hashcat | none | - | - | - | - | T | T | medium | - |
| 34000 | Argon2 | hashcat | none | - | - | - | - | T | T | medium | - |
| 34100 | LUKS v2 argon2 + SHA-256 + AES | hashcat | none | - | - | - | - | T | T | medium | - |
| 34200 | MurmurHash64A | hashcat | none | - | - | - | - | F | T | medium | - |
| 34201 | MurmurHash64A (zero seed) | hashcat | none | - | - | - | - | F | T | medium | - |
| 34211 | MurmurHash64A truncated (zero seed) | hashcat | none | - | - | - | - | F | T | medium | - |
| 34300 | KeePass Argon2 (KDBX v4) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 34301 | KeePass AESKDF (KDBX v4) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 34400 | sha224(sha224($pass)) | hashcat | none | - | - | - | - | F | T | medium | - |
| 34500 | sha224(sha1($pass)) | hashcat | none | - | - | - | - | F | T | medium | - |
| 34600 | MD6 (256) | hashcat | none | - | - | - | - | F | T | medium | - |
| 34700 | Blockchain, My Wallet, Legacy Wallets | hashcat | none | - | - | - | - | T | T | medium | - |
| 34800 | BLAKE2b-256 | hashcat | none | - | - | - | - | F | T | medium | - |
| 34810 | BLAKE2b-256($pass.$salt) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 34820 | BLAKE2b-256($salt.$pass) | hashcat | potfile_job | - | - | - | - | T | T | high | - |
| 35000 | SAP CODVN H (PWDSALTEDHASH) isSHA512 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 35100 | sm3crypt $sm3$, SM3 (Unix) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 35200 | AS/400 SSHA1 | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 35300 | Kerberos 5, etype 23, TGS-REP (NT) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 35400 | Kerberos 5, etype 23, AS-REP (NT) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 35500 | Wordpress bcrypt(hmac-sha384($pass)) | hashcat | none | - | - | - | - | T | T | medium | - |
| 35600 | gost12512crypt [$gost12512hash$] (Unix) | hashcat | none | - | - | - | - | T | T | medium | - |
| 35700 | phpass(md5($pass)) | hashcat | potfile_job | - | - | - | - | T | F | high | - |
| 70000 | Argon2id [Bridged: reference implementation + tunings] | hashcat | none | - | - | - | - | T | T | medium | - |
| 70100 | scrypt [Bridged: Scrypt-Jane SMix] | hashcat | none | - | - | - | - | T | T | medium | - |
| 70200 | scrypt [Bridged: Scrypt-Yescrypt] | hashcat | none | - | - | - | - | T | T | medium | - |
| 72000 | Generic Hash [Bridged: Python Interpreter free-threading] | hashcat | none | - | - | - | - | F | F | medium | - |
| 73000 | Generic Hash [Bridged: Python Interpreter with GIL] | hashcat | none | - | - | - | - | F | F | medium | - |
| 74000 | Generic Hash [Bridged: Rust] | hashcat | none | - | - | - | - | F | F | medium | - |
| 99999 | Plaintext | hashcat | db_digest (registry(v1)) | identity | utf8 | none | the password itself; degenerate but valid | F | F | high | - |
| 1000000 | Argon2i | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000001 | Eggdrop IRC Bot | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000002 | Dahua | john | db_digest (registry(wave2)) | md5 (dahua variant) | utf8 | 8 chars over custom [0-9A-Za-z] compressor alphabet (NOT hex) | "$dahua$<digest>"; case-sensitive folding, verify vs john source in wave-2 | F | F | high | - |
| 1000003 | RIPEMD-256 | john | db_digest (registry(wave2)) | ripemd-256 | utf8 | lowercase hex | "$dynamic_140$" prefix + hex | F | F | high | - |
| 1000004 | RIPEMD-320 | john | db_digest (registry(wave2)) | ripemd-320 | utf8 | lowercase hex | "$dynamic_150$" prefix + hex | F | F | high | - |
| 1000005 | md5(utf16($pass)) | john | db_digest (registry(wave2)) | md5 | utf16le | lowercase hex | "$dynamic_29$" prefix + hex | F | F | high | - |
| 1000006 | Haval-256 (4 rounds) | john | db_digest (registry(wave2)) | haval-256 4-round | utf8 | lowercase hex | "$dynamic_290$" prefix + hex | F | F | high | - |
| 1000007 | Haval-256 (5 rounds) | john | db_digest (registry(wave2)) | haval-256 5-round | utf8 | lowercase hex | "$dynamic_300$" prefix + hex | F | F | high | - |
| 1000008 | md4($salt.$pass) | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000009 | md4($pass.$salt) | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000010 | PANAMA | john | db_digest (registry(wave2)) | panama | utf8 | lowercase hex | "$dynamic_320$" prefix + hex | F | F | high | - |
| 1000011 | md4(utf16($pass)) | john | db_digest (registry(wave2)) | md4 | utf16 | lowercase hex | "$dynamic_33$" prefix + hex | F | F | high | - |
| 1000012 | Skein-224 | john | db_digest (registry(wave2)) | skein-224 | utf8 | lowercase hex | "$dynamic_330$" prefix + hex | F | F | high | - |
| 1000013 | md5(md4($pass)) | john | db_digest (registry(wave2)) | md5(md4($pass)) | utf8 then hex-string | lowercase hex | "$dynamic_34$" prefix + hex | F | F | high | - |
| 1000014 | Skein-384 | john | db_digest (registry(wave2)) | skein-384 | utf8 | lowercase hex | "$dynamic_350$" prefix + hex | F | F | high | - |
| 1000015 | net-md5 | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000016 | SHA3-384 | john | db_digest (registry(wave2)) | sha3-384 (dynamic impl) | utf8 | lowercase hex | "$dynamic_390$" prefix + hex | F | F | high | - |
| 1000017 | sha224($salt.$pass) | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000018 | sha224($pass.$salt)) | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000019 | sha224(sha224($pass)) | john | db_digest (registry(wave2)) | sha224(sha224_hex($pass)) | utf8 then hex-string | lowercase hex | "$dynamic_53$" prefix + hex | F | F | high | - |
| 1000020 | sha224(sha224_raw($pass)) | john | db_digest (registry(wave2)) | sha224(sha224_raw($pass)) | utf8 then raw digest | lowercase hex | "$dynamic_54$" prefix + hex; RAW inner | F | F | high | - |
| 1000021 | sha224(sha224($pass).$salt) | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000022 | sha224($salt.sha224($pass)) | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000023 | sha224(sha224($salt).sha224($pass)) | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000024 | sha224(sha224($pass).sha224($pass)) | john | db_digest (registry(wave2)) | sha224(sha224_hex . sha224_hex) | utf8 then hex-strings | lowercase hex | "$dynamic_58$" prefix + hex | F | F | high | - |
| 1000025 | sha384($salt.$pass) | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000026 | sha384($pass.$salt) | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000027 | sha384(sha384($pass)) | john | db_digest (registry(wave2)) | sha384(sha384_hex($pass)) | utf8 then hex-string | lowercase hex | "$dynamic_73$" prefix + hex | F | F | high | - |
| 1000028 | sha384(sha384_raw($pass)) | john | db_digest (registry(wave2)) | sha384(sha384_raw($pass)) | utf8 then raw digest | lowercase hex | "$dynamic_74$" prefix + hex; RAW inner | F | F | high | - |
| 1000029 | sha384(sha384($pass).$salt) | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000030 | sha384($salt.sha384($pass)) | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000031 | sha384(sha384($salt).sha384($pass)) | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000032 | sha384(sha384($pass).sha384($pass)) | john | db_digest (registry(wave2)) | sha384(sha384_hex . sha384_hex) | utf8 then hex-strings | lowercase hex | "$dynamic_78$" prefix + hex | F | F | high | - |
| 1000033 | Haval-128 | john | db_digest (registry(wave2)) | haval-128 4-round | utf8 | UPPERCASE hex in example | bare hex; case-normalize at comparison | F | F | high | - |
| 1000034 | MD2 | john | db_digest (registry(wave2)) | md2 | utf8 | lowercase hex | "$md2$" prefix + hex | F | F | high | - |
| 1000035 | RIPEMD-128 | john | db_digest (registry(wave2)) | ripemd-128 | utf8 | lowercase hex | bare 32-hex | F | F | high | - |
| 1000036 | Siemens-S7 | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000037 | Skein-256 | john | db_digest (registry(wave2)) | skein-256 | utf8 | UPPERCASE hex in example | bare hex; case-normalize | F | F | high | - |
| 1000038 | Skein-512 | john | db_digest (registry(wave2)) | skein-512 | utf8 | lowercase hex | bare 128-hex | F | F | high | - |
| 1000039 | Snefru-128 | john | db_digest (registry(wave2)) | snefru-128 | utf8 | lowercase hex | bare 32-hex | F | F | high | - |
| 1000040 | Snefru-256 | john | potfile_job | - | - | - | - | F | F | high | - |
| 1000041 | Tiger-192 | john | db_digest (registry(wave2)) | tiger-192 | utf8 | UPPERCASE hex in example | bare hex; case-normalize | F | F | high | - |
| 1000042 | VNC | john | none | - | - | - | - | F | F | medium | - |

**Totals:** 632 ids — db_digest 74 · potfile_job 391 · none 167.


## Edge cases (normative for implementers)

- **LM (3000)**: password uppercased, truncated to 14 bytes, zero-padded, split
  into 7-byte halves; each half DES-encrypts "KGS!@#$%". Stored form is the FULL
  32-char lowercase hex; the blank half renders `aad3b435b51404ee`. The seed
  example carries only one half. `needs_processing=TRUE` (pwdump extraction)
  is orthogonal to salting.
- **NTLM-family (70/170/1470/1770/1000/…)**: input encoding is UTF-16LE of the
  password, never raw bytes; multibyte runes are codepoint-split (2 bytes each).
- **Truncated digests**: 5100 keeps hex[:16]; matching must compare the stored
  (truncated) form — full digests never match.
- **Raw-vs-hex inner chaining**: mode 300 chains RAW sha1 bytes; mode 4500
  chains the HEX string. Modes 21000/21400 (“_bin”) consume raw digests.
  Confusing these silently produces wrong lookups — pinned by vectors.
- **Wrappers/tags**: 101 (`{SHA}`+b64), 600/31000 (`$BLAKE2$`+hex) are still
  pure digests; the prefix is part of the stored form. Wave-2 John-only
  `$dynamic_NN$`/`$md2$`/`$snefru$`/`$dahua$` tags must be STRIPPED before
  digest comparison (wave-2). Type 300 caveat: real-world MySQL4.1 dumps often
  carry a leading `*` and UPPERCASE hex; the precheck join is byte-exact, so
  such imports silently never match (yield loss, never corruption) — normal
  case at ingest if desired (wave-2).
- **Hex case**: hashcat seeds are lowercase; John-only examples 1000033/37/41
  are UPPERCASE (1000039's seed is lowercase). Comparators should be
  case-insensitive on hex digests or normalized at ingest.
- **2400 (Cisco-PIX)**: flags now say unsalted (20270101120100) but the stored
  16-char form's exact encoding vs the engine is NOT yet vetted in Go — the
  registry deliberately excludes it (marked registry(deferred)) until the
  construction is confirmed; the flag flip only widens future eligibility.
- **`hash:salt` stored rows**: types whose example carries `:` store
  salt-with-digest; only the digest component would be comparable, which the
  precheck deliberately does not do (salted = potfile_job).
- **needs_processing / processing_logic**: seeded TRUE for 1000 (NTLM) and
  modified TRUE for 3000 (LM, migration 000076). Both rewrite EXTRACTION
  (pwdump-style input shapes), not the stored digest; ignore for digest
  purposes.
- **Master-migration hazards (read-only for us)**: 20260721120000's header
  claims 000016 seeded all-slow=FALSE (false — 132 rows seeded TRUE), and its
  DOWN migration clears slow for 68 ids that 000016 had already set — rolling
  that migration back loses pre-existing flags. Recorded here; cannot be fixed
  on this branch (master-owned file).
- **John-only is_salted unreliability**: all 43 John-only rows defaulted
  is_salted=FALSE irrespective of actual salting (they post-date the salt
  sweeps). Many $dynamic_NN$ formulas embed salts — do NOT trust is_salted in
  that range; consult the bucket column.

## is_salted / slow corrections

Applied on-branch (migration 20270101120100): **200, 300, 2400 → is_salted=FALSE**
(blanket `%mysql%`/`%cisco%` pattern catches; digests are unsalted) — the first
is_salted=FALSE write in FORWARD migration history (000128's *down* migration
broadly writes FALSE as rollback plumbing before re-applying 000107 rules).

Documentation-level (no data change — flag wrong-for-the-reason but the type is
salted-by-another-field, engine-only, or slow anyway): 28501–28506/30901–30906
(Bitcoin `%bitcoin%` catch), 20500/20510 (`%zip%`), 18100 (TOTP timestep ≠ salt),
2501 (PMK supplied), 13300 (fast SHA1 despite `%crypt%`), 16801 (over-flagged
slow), 34200/34201/34211/34400/34500/34600/34800/18700 (slow-flagged pure
digests — honored as `none` in v1, documented relaxation candidates), 30420
(DUNE-style domain-binding material acts as salt-equivalent; flag FALSE but
bucketed non-digest), 133 PeopleSoft and 1000040 Snefru-256 (wave-2
verification first; sibling 1000039 is bare-form while 1000040's example
carries an embedded segment), and the John-only range above. Note
`needs_processing=TRUE` holds for BOTH 1000 (seeded, pwdump extraction) and
3000 (modified by 000076) — orthogonal to salting in both cases.
