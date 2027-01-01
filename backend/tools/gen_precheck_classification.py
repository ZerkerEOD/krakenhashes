#!/usr/bin/env python3
"""One-shot generator for docs/reference/architecture/hash-type-precheck-classification.md.

Derives the final hash_types state exactly as golang-migrate applies it
(seed INSERTs -> is_salted patterns/lists -> slow lists -> unmark -> John
columns), then merges the curated precheck classification. Output is a
reference table keyed by hash_type_id. Regenerate after any seed change:
    python3 backend/tools/gen_precheck_classification.py
Run from the repo root.
"""
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
MIG = ROOT / "backend" / "db" / "migrations"

# ---------------------------------------------------------------- parsing

def split_fields(body):
    """Split top-level tuple fields with a quote-aware scanner."""
    fields, cur, in_q, i = [], [], False, 0
    while i < len(body):
        ch = body[i]
        if in_q:
            if ch == "'":
                if i + 1 < len(body) and body[i + 1] == "'":
                    cur.append("'"); i += 2; continue
                in_q = False
            else:
                cur.append(ch)
        else:
            if ch == "'":
                in_q = True
            elif ch == ",":
                fields.append("".join(cur)); cur = []
            else:
                cur.append(ch)
        i += 1
    fields.append("".join(cur))
    return fields


def unq(v):
    v = v.strip()
    if v == "NULL":
        return None
    if v.startswith("'") and v.endswith("'"):
        return v[1:-1].replace("''", "'")
    return v


def parse_seed_rows(path: Path, ncols_min: int):
    """Split top-level tuple fields with a tiny quote-aware scanner."""
    rows = {}
    unparsed = []

    for line in path.read_text().splitlines():
        s = line.strip()
        if not s.startswith("("):
            continue
        s = s.rstrip(",").strip()
        if not (s.startswith("(") and s.endswith(")")):
            unparsed.append(line)
            continue
        try:
            f = split_fields(s[1:-1])
            rid = int(f[0])
            if len(f) < 7:
                raise ValueError(f"need >=7 fields, got {len(f)}")
            rows[rid] = {
                "id": rid,
                "name": unq(f[1]),
                "example": unq(f[3]),
                "needs_processing": f[4].strip().lower() == "true",
                "is_enabled": f[5].strip().lower() == "true",
                "slow": f[6].strip().lower() == "true",
                "is_salted": False, "john_format": None, "john_kind": None,
                "hashcat_supported": True, "source": path.name,
            }
        except Exception as e:  # noqa: BLE001 — generator tolerates and reports
            unparsed.append(f"{e}: {line}")
    return rows, unparsed

# 000107: is_salted patterns + explicit lists
SALT_000107_PATTERNS = ["crypt","pbkdf","scrypt","netntlm","kerberos","veracrypt","truecrypt","wpa",
    "argon","ecryptfs","luks","filevault","itunes","keepass","lastpass","1password","bitwarden",
    "ansible","bitcoin","ethereum","electrum","cisco","mssql","postgresql","mysql","oracle","django",
    "jwt","pdf","ms office","openoffice","7-zip","winzip","rar","zip","gpg","pgp"]
SALT_000107_EXPLICIT = {5500,5600} | {7500,13100,18200,19600,19700,19800,19900} | {500,1500,1800,3200,7400,7401,8900,12400}

SALT_000128_PATTERNS = ["$salt","hmac","ssha","snmpv3","dpapi","scram","with salt","saltedhash"]
SALT_000128_EXPLICIT = {11,21,22,23,24,121,122,125,141,1421,1441,400,501,1100,1600,1722,2100,4800,
    5300,5400,5800,6300,7000,7200,7700,7701,7800,7801,8000,8100,8300,8400,8500,8501,8600,8700,8800,
    9000,9100,10100,10200,11000,11400,12150,12200,12600,12900,13500,13800,13900,14200,14400,15000,
    15200,15400,15500,16100,16400,16501,18300,18400,18600,18800,18900,19000,19100,19200,19210,19500,
    20711,20712,21500,21501,22100,22200,22301,22500,22911,22921,22931,22941,22951,23100,23300,24600,
    24700,24900,24901,25500,25900,26000,26100,2611,2612,26300,26500,26600,26610,2711,27200,28100,2811,
    29200,29930,29940,30700,31200,31300,31400,31500,31600,31900,32300,32500,34700,35700,24901,23900}

SLOW_20260721 = {400,500,1600,1800,7400,7401,3200,7900,15100,2500,16800,2100,31600,7100,9200,10000,
    10900,10901,11900,12000,12001,12100,12800,33900,8900,9300,15700,5200,9000,6600,8200,6800,7200,
    13200,11300,15200,15600,16300,9400,9500,9600,11600,12500,13000,13400,14700,14800,15300,15310,
    15900,15910,19600,19700,19800,19900,14600,12500,
    6211,6212,6213,6221,6222,6223,6231,6232,6233,6241,6242,6243,
    13711,13712,13713,13721,13722,13723,13731,13732,13733,13741,13742,13743,
    13751,13752,13753,13761,13762,13763,13771,13772,13773,13781,13782,13783}

SALT_FIX_20270101 = {200, 300, 2400}  # branch migration 20270101120100

JOHN_FORMAT_UPDATES = {
    0:"raw-md5",100:"raw-sha1",131:"mssql",132:"mssql05",141:"episerver",200:"mysql",400:"phpass",
    500:"md5crypt",600:"raw-blake2",900:"raw-md4",1000:"nt",1300:"raw-sha224",1400:"raw-sha256",
    1421:"hmailserver",1441:"episerver",1500:"descrypt",1700:"raw-sha512",1711:"ssha512",
    1722:"xsha512",1731:"mssql12",1800:"sha512crypt",2100:"mscash2",2400:"pix-md5",3200:"bcrypt",
    3711:"mediawiki",5500:"netntlm",5600:"netntlmv2",6000:"ripemd-160",6100:"whirlpool",
    6400:"aix-ssha256",6500:"aix-ssha512",6700:"aix-ssha1",6900:"gost",7000:"fortigate",
    7100:"pbkdf2-hmac-sha512",7400:"sha256crypt",7500:"krb5pa-md5",7700:"sapb",7800:"sapg",
    7900:"drupal7",8000:"sybasease",8100:"citrix_ns10",8500:"racf",8700:"dominosec",
    9400:"office",9500:"office",9600:"office",9700:"oldoffice",9710:"oldoffice",9720:"oldoffice",
    9800:"oldoffice",9810:"oldoffice",9820:"oldoffice",
    10300:"saph",10400:"pdf",10410:"pdf",10500:"pdf",10600:"pdf",10700:"pdf",
    10800:"raw-sha384",11100:"postgres",11300:"bitcoin",11600:"7z",
    12400:"bsdicrypt",12500:"rar",13000:"rar5",13100:"krb5tgs",13400:"KeePass",
    13600:"zip",14700:"itunes-backup",14800:"itunes-backup",15100:"sha1crypt",
    15600:"ethereum",16300:"ethereum",16600:"electrum",17200:"pkzip",
    17210:"pkzip",17220:"pkzip",17225:"pkzip",17230:"pkzip",17400:"dynamic_380",
    17600:"raw-sha3",18900:"androidbackup",20300:"pbkdf2-hmac-sha256",
    21700:"electrum",21800:"electrum",22100:"bitlocker",23001:"securezip",
    23002:"securezip",23003:"securezip",23700:"rar",23800:"rar",
    27000:"netntlm",27100:"netntlmv2",
}
JOHN_KIND_NETNTLM = {5500, 5600, 27000, 27100}

# ---------------------------------------------------------------- buckets

BUCKET_DB = {
    0,70,100,101,170,200,300,900,1000,1300,1400,1470,1700,1770,          # tier-1/2 raw+encoding
    10800,10870,                                                        # sha384 family (review R1 promotions)
    600,6000,6100,6900,9900,                                            # tier-3 raws
    3000,5100,                                                          # LM + half-md5
    2600,3500,4300,4400,4500,4700,18500,20800,20900,21000,21400,32800,  # chains
    17300,17400,17500,17600,17700,17800,17900,18000,                    # sha3/keccak
    31000,                                                              # blake2s
    99999,                                                              # plaintext
    # John-only unsalted naturals (wave-2 registry; verbatim, prefix-stripped)
    1000002,1000003,1000004,1000005,1000006,1000007,1000010,1000011,1000012,
    1000013,1000014,1000016,1000019,1000020,1000024,1000027,1000028,1000032,
    1000033,1000034,1000035,1000037,1000038,1000039,1000039,1000041,
}
BUCKET_NONE = {
    501,133,1600,24,                       # uncertain/deferred constructions
    2000,                                  # pseudo-type STDOUT
    1800,2100,2500,2501,3200,5200,         # slow (honored per policy)
    5720,6211,6212,6213,6221,6222,6223,6231,6232,6233,6241,6242,6243,
    6600,8200,8800,9000,
    10000,10900,10901,11300,11600,11900,12000,12001,12100,12150,12200,12300,
    12500,12700,12800,12900,13000,13200,13400,13600,14600,14700,14800,15100,
    15200,15300,15310,15600,15700,15900,15910,16200,16700,16800,16900,17010,
    18200,18400,18600,18700,18800,18900,19000,19100,19200,19600,19700,19800,
    19900,20011,20012,20013,20200,20300,22700,23100,24000,25000,25100,25200,
    25600,25800,26600,27500,27600,28100,28600,28800,28900,29600,30600,30601,
    31600,31800,32050,32060,32070,33400,33700,33800,33900,34000,34100,
    34200,34201,34211,34400,34500,34600,34700,34800,35500,35600,
    70000,70100,70200,72000,73000,74000,
    28501,28502,28503,28504,28505,28506,30901,30902,30903,30904,30905,30906,
    33500,33501,33502,33510,11500,25700,25750,25800,27800,27900,28000,
    29311,29312,29313,29321,29322,29323,29331,29332,29333,29341,29342,29343,
    32000,32010,16000,13300,20500,20510,18100,
    1000042,
}
BUCKET_WAVE2 = {6100,6900,11700,11800,31100,33600}  # db_digest, Go dep pending

# Registry-deferred: bucketed db_digest by flags but construction not yet
# vetted in Go — must NEVER be treated as enabled until a spec lands.
REGISTRY_DEFERRED = {2400}


# Construction specifics for every db_digest row (deliverable column set).
# keys: digest_algo, pw_enc, out_enc, stored
DETAILS = {
    0:     ("md5", "utf8", "lowercase hex", "bare 32-hex md5"),
    70:    ("md5", "utf16le", "lowercase hex", "bare 32-hex md5 over utf16le bytes"),
    100:   ("sha1", "utf8", "lowercase hex", "bare 40-hex sha1"),
    101:   ("sha1", "utf8", "std base64 of raw digest", '"{SHA}" prefix + 28-char b64'),
    200:   ("MySQL323 32-bit mixer", "utf8 (skips space/tab)", "custom 16-hex", '%08x%08x of (nr,nr2) mixed state'),
    300:   ("sha1(sha1_raw_bytes($pass))", "utf8", "lowercase hex", "40-hex; INNER DIGEST IS RAW BYTES (vs 4500 hex-string)"),
    900:   ("md4", "utf8", "lowercase hex", "bare 32-hex md4"),
    1000:  ("md4", "utf16le", "lowercase hex", "bare 32-hex md4 over utf16le bytes"),
    1300:  ("sha224", "utf8", "lowercase hex", "bare 56-hex"),
    1400:  ("sha256", "utf8", "lowercase hex", "bare 64-hex"),
    1700:  ("sha512", "utf8", "lowercase hex", "bare 128-hex"),
    17300: ("sha3-224 (FIPS)", "utf8", "lowercase hex", "bare 56-hex"),
    17400: ("sha3-256 (FIPS)", "utf8", "lowercase hex", "bare 64-hex"),
    17500: ("sha3-384 (FIPS)", "utf8", "lowercase hex", "bare 96-hex"),
    17600: ("sha3-512 (FIPS)", "utf8", "lowercase hex", "bare 128-hex"),
    17700: ("keccak-224 (legacy 0x01 padding)", "utf8", "lowercase hex", "bare 56-hex; NOT sha3"),
    17800: ("keccak-256 (legacy)", "utf8", "lowercase hex", "bare 64-hex; NOT sha3"),
    17900: ("keccak-384 (legacy)", "utf8", "lowercase hex", "bare 96-hex; NOT sha3"),
    18000: ("keccak-512 (legacy)", "utf8", "lowercase hex", "bare 128-hex; NOT sha3"),
    600:   ("blake2b-512", "utf8", "lowercase hex", '"$BLAKE2$" prefix + 128-hex'),
    31000: ("blake2s-256", "utf8", "lowercase hex", '"$BLAKE2$" prefix + 64-hex'),
    6000:  ("ripemd-160", "utf8", "lowercase hex", "bare 40-hex"),
    6100:  ("whirlpool", "utf8", "lowercase hex", "bare 128-hex"),
    6900:  ("gost r34.11-94", "utf8", "lowercase hex", "bare 64-hex"),
    9900:  ("md5 with fixed internal prefix (radmin2)", "utf8", "lowercase hex", "bare 32-hex; verify prefix bytes vs engine before enabling"),
    11700: ("streebog-256 big-endian", "utf8", "lowercase hex", "bare 64-hex"),
    11800: ("streebog-512 big-endian", "utf8", "lowercase hex", "bare 128-hex"),
    31100: ("sm3", "utf8", "lowercase hex", "bare 64-hex"),
    33600: ("ripemd-320", "utf8", "lowercase hex", "bare 80-hex"),
    3000:  ("lan-manager: uppercase->14-byte cap->zero-pad->7+7 split->DES(KGS!@#$%)", "ascii/oem", "lowercase hex concat", "full 32-hex; blank half = aad3b435b51404ee; seed example stores one half"),
    5100:  ("md5, keep first 16 hex chars", "utf8", "lowercase hex (truncated)", "bare 16-hex; full digests NEVER match"),
    2600:  ("md5(md5_hex($pass))", "utf8 then hex-string", "lowercase hex", "32-hex over hex string"),
    3500:  ("md5(md5(md5_hex))", "utf8 then hex-strings", "lowercase hex", "32-hex; triple chain"),
    4300:  ("md5(UPPER(md5_hex($pass)))", "utf8 then uppercase hex-string", "lowercase hex", "32-hex; strtoupper on INTERMEDIATE"),
    4400:  ("md5(sha1_hex($pass))", "utf8 then hex-string", "lowercase hex", "32-hex"),
    4500:  ("sha1(sha1_hex($pass))", "utf8 then hex-string", "lowercase hex", "40-hex (vs 300 raw!)"),
    4700:  ("sha1(md5_hex($pass))", "utf8 then hex-string", "lowercase hex", "40-hex"),
    18500: ("sha1(md5(md5_hex))", "utf8 then hex-strings", "lowercase hex", "40-hex"),
    20800: ("sha256(md5_hex($pass))", "utf8 then hex-string", "lowercase hex", "64-hex"),
    20900: ("md5(sha1_hex . md5_hex . sha1_hex)", "utf8 then concat hex-strings", "lowercase hex", "32-hex over 100-char concat"),
    21000: ("sha512 over RAW sha512 bytes", "utf8 then raw digest", "lowercase hex", "128-hex; '_bin' = raw chaining"),
    21400: ("sha256 over RAW sha256 bytes", "utf8 then raw digest", "lowercase hex", "64-hex; '_bin' chaining"),
    32800: ("md5(sha1_hex(md5_hex($pass)))", "utf8 then hex-strings", "lowercase hex", "32-hex"),
    99999: ("identity", "utf8", "none", "the password itself; degenerate but valid"),
    # John-only unsalted naturals (wave-2 registry; tag-stripped comparison)
    1000002: ("md5 (dahua variant)", "utf8", "8 chars over custom [0-9A-Za-z] compressor alphabet (NOT hex)", '"$dahua$<digest>"; case-sensitive folding, verify vs john source in wave-2'),
    1000003: ("ripemd-256", "utf8", "lowercase hex", '"$dynamic_140$" prefix + hex'),
    1000004: ("ripemd-320", "utf8", "lowercase hex", '"$dynamic_150$" prefix + hex'),
    1000005: ("md5", "utf16le", "lowercase hex", '"$dynamic_29$" prefix + hex'),
    1000006: ("haval-256 4-round", "utf8", "lowercase hex", '"$dynamic_290$" prefix + hex'),
    1000007: ("haval-256 5-round", "utf8", "lowercase hex", '"$dynamic_300$" prefix + hex'),
    1000010: ("panama", "utf8", "lowercase hex", '"$dynamic_320$" prefix + hex'),
    1000011: ("md4", "utf16", "lowercase hex", '"$dynamic_33$" prefix + hex'),
    1000012: ("skein-224", "utf8", "lowercase hex", '"$dynamic_330$" prefix + hex'),
    1000013: ("md5(md4($pass))", "utf8 then hex-string", "lowercase hex", '"$dynamic_34$" prefix + hex'),
    1000014: ("skein-384", "utf8", "lowercase hex", '"$dynamic_350$" prefix + hex'),
    1000016: ("sha3-384 (dynamic impl)", "utf8", "lowercase hex", '"$dynamic_390$" prefix + hex'),
    1000019: ("sha224(sha224_hex($pass))", "utf8 then hex-string", "lowercase hex", '"$dynamic_53$" prefix + hex'),
    1000020: ("sha224(sha224_raw($pass))", "utf8 then raw digest", "lowercase hex", '"$dynamic_54$" prefix + hex; RAW inner'),
    1000024: ("sha224(sha224_hex . sha224_hex)", "utf8 then hex-strings", "lowercase hex", '"$dynamic_58$" prefix + hex'),
    1000027: ("sha384(sha384_hex($pass))", "utf8 then hex-string", "lowercase hex", '"$dynamic_73$" prefix + hex'),
    1000028: ("sha384(sha384_raw($pass))", "utf8 then raw digest", "lowercase hex", '"$dynamic_74$" prefix + hex; RAW inner'),
    1000032: ("sha384(sha384_hex . sha384_hex)", "utf8 then hex-strings", "lowercase hex", '"$dynamic_78$" prefix + hex'),
    1000033: ("haval-128 4-round", "utf8", "UPPERCASE hex in example", "bare hex; case-normalize at comparison"),
    1000034: ("md2", "utf8", "lowercase hex", '"$md2$" prefix + hex'),
    1000035: ("ripemd-128", "utf8", "lowercase hex", "bare 32-hex"),
    1000037: ("skein-256", "utf8", "UPPERCASE hex in example", "bare hex; case-normalize"),
    1000038: ("skein-512", "utf8", "lowercase hex", "bare 128-hex"),
    1000039: ("snefru-128", "utf8", "lowercase hex", "bare 32-hex"),
    1000041: ("tiger-192", "utf8", "UPPERCASE hex in example", "bare hex; case-normalize"),
}


def bucket_of(row):
    if row["id"] in BUCKET_DB:
        return "db_digest"
    if row["id"] in BUCKET_NONE:
        return "none"
    if row["id"] in BUCKET_WAVE2:
        return "db_digest"
    return "potfile_job"

def engine_of(row):
    if row["id"] >= 1_000_000:
        return "john"
    eng = "hashcat"
    if row.get("john_format"):
        eng += "+john"
    return eng

# ---------------------------------------------------------------- main

def main():
    rows, unparsed = {}, []

    r, up = parse_seed_rows(MIG / "000016_add_hashcat_hash_types.up.sql", 7)
    rows.update(r); unparsed += [( "000016", u) for u in up]
    r, up = parse_seed_rows(MIG / "000060_add_missing_hash_types.up.sql", 7)
    # 000060 does not overwrite existing ids (ON CONFLICT DO NOTHING)
    for k, v in r.items():
        rows.setdefault(k, v)
    unparsed += [("000060", u) for u in up]

    # is_salted overlays
    for rid, row in rows.items():
        nm = row["name"].lower()
        if any(p in nm for p in SALT_000107_PATTERNS) or rid in SALT_000107_EXPLICIT:
            row["is_salted"] = True
        if any(p in row["name"] for p in ["$salt"]) or \
           any(p in nm for p in SALT_000128_PATTERNS) or rid in SALT_000128_EXPLICIT:
            row["is_salted"] = True
        if rid in SALT_FIX_20270101:
            row["is_salted"] = False
        if rid in SLOW_20260721:
            row["slow"] = True
        if rid == 500:
            row["slow"] = False  # 20261111120000 unmark
        if rid == 3000:
            row["needs_processing"] = True  # 000076
        if rid in JOHN_FORMAT_UPDATES:
            row["john_format"] = JOHN_FORMAT_UPDATES[rid]
        if rid in JOHN_KIND_NETNTLM:
            row["john_kind"] = "netntlm"
        if rid >= 1_000_000:
            row["hashcat_supported"] = False

    # John-only inserts from 20261117120500 (ids >= 1000000)
    john_up = MIG / "20261117120500_add_john_hash_type_mappings.up.sql"
    for line in john_up.read_text().splitlines():
        s = line.strip()
        if s.lower().startswith("values ("):
            s = s[len("values "):]
        if not s.startswith("(10"):
            continue
        s = s.rstrip(",").strip()
        if not (s.startswith("(") and s.endswith(")")):
            continue
        f = split_fields(s[1:-1])
        if len(f) < 10:
            continue
        try:
            rid = int(f[0])
        except ValueError:
            continue
        rows[rid] = {
            "id": rid,
            "name": unq(f[1]),
            "example": unq(f[3]),
            "needs_processing": f[4].strip().lower() == "true",
            "is_enabled": f[5].strip().lower() == "true",
            "slow": f[6].strip().lower() == "true",
            "is_salted": False,
            "hashcat_supported": f[7].strip().lower() == "true",
            "john_format": unq(f[8]),
            "john_kind": unq(f[9]),
            "source": john_up.name,
        }

    if unparsed:
        print(f"WARN: {len(unparsed)} lines failed to parse:", file=sys.stderr)
        for src, u in unparsed[:10]:
            print(f"  [{src}] {u[:120]}", file=sys.stderr)

    # flags cross-check collectors
    mismatches = []

    out = []
    out.append("# Hash-Type Precheck Classification")
    out.append("")
    out.append("Per-type classification for the cross-type precrack precheck, keyed by "
               "`hash_types.id`. Generated from the branch migrations by "
               "`backend/tools/gen_precheck_classification.py` (regenerate after seed changes); "
               "buckets merged from the reviewed per-range audit. Companion design note: "
               "`hash-type-precheck-scaffold.md`.")
    out.append("")
    out.append("Buckets: **db_digest** = unsalted, digest is a pure function of the password "
               "(precheck applies; `registry` column marks Go coverage) · **potfile_job** = salted/"
               "engine-only (user runs their own potfile job) · **none** = slow/exotic/container, no work.")
    out.append("")
    out.append("| id | name | engine(s) | bucket | digest_algo | pw_enc | out_enc | stored_form | is_salted | slow | conf | caveats |")
    out.append("|---:|---|---|---|---|---|---|---|---|---|---|---|")

    # registry coverage: parse the Go registry's precheckable literal (id, name pairs).
    reg_src = (ROOT / "backend" / "internal" / "precheck" / "digest_registry.go").read_text()
    reg_ids = set(int(m) for m in re.findall(r"\{(\d+),\s*\"", reg_src))

    for rid in sorted(rows):
        row = rows[rid]
        b = bucket_of(row)
        algo = enc = outenc = stored = conf = cav = "-"
        if rid in reg_ids:
            cov = "registry(v1)"
        elif rid in REGISTRY_DEFERRED:
            cov = "registry(deferred)"
        elif rid in BUCKET_WAVE2:
            cov = "registry(wave2-dep)"
        elif b == "db_digest":
            cov = "registry(wave2)"
        else:
            cov = "-"
        if b == "db_digest":
            conf = "high"
        elif b == "none":
            conf = "medium"
        else:
            conf = "high"
        if rid in DETAILS:
            algo, enc, outenc, stored = DETAILS[rid]
        elif b == "db_digest":
            algo, enc, outenc, stored = "SEE classification audit (deferred)", "-", "-", "-"
        else:
            algo = enc = outenc = stored = "-"
        cav_txt = cav
        if rid >= 1_000_000 and b == "potfile_job" and row["is_salted"]:
            cav_txt = "is_salted unreliable in john-only range (post-dates salt sweeps); salt embedded in stored form"
        out.append("| {} | {} | {} | {}{} | {} | {} | {} | {} | {} | {} | {} | {} |".format(
            rid, row["name"].replace("|", "\\|"), engine_of(row),
            b, ("" if cov == "-" else f" ({cov})"),
            algo, enc, outenc, stored,
            "T" if row["is_salted"] else "F",
            "T" if row["slow"] else "F",
            conf, cav_txt.replace("|", "\\|")))

    counts = {}
    for rid in rows:
        counts[bucket_of(rows[rid])] = counts.get(bucket_of(rows[rid]), 0) + 1
    out.append("")
    out.append(f"**Totals:** {len(rows)} ids — db_digest {counts.get('db_digest',0)}"
               f" · potfile_job {counts.get('potfile_job',0)} · none {counts.get('none',0)}.")
    out.append("")

    out.append("""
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
""")

    dest = ROOT / "docs" / "reference" / "architecture" / "hash-type-precheck-classification.md"
    dest.parent.mkdir(parents=True, exist_ok=True)
    dest.write_text("\n".join(out))
    print(f"wrote {dest} ({len(rows)} rows)")

if __name__ == "__main__":
    main()
