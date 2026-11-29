#!/usr/bin/env python3
"""Independent checker for ambermoth ledgers and packs, written from
SPEC.md and PACK-FORMAT.md only. Stdlib only.
Not covered: RFC 3161 token signatures and chains, manifest.tsr, the
byte comparison of summary.html (the spec does not define the renderer).
GUESS comments mark places where the spec did not decide."""
import hashlib, json, sys, zipfile
from datetime import datetime, timedelta, timezone

MAXLINE = 16 << 20
ZERO = "sha256:" + "0" * 64


class Bad(Exception):
    pass


def _pairs(pairs):
    d = {}
    for k, v in pairs:
        if k in d:
            raise Bad("duplicate key " + k)
        d[k] = v
    return d


def _no_float(s):
    raise Bad("non-integer number " + s)


def _no_const(s):
    raise Bad("bad constant " + s)


def parse(raw):
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError:
        raise Bad("not UTF-8")
    try:
        v = json.loads(text, object_pairs_hook=_pairs, parse_float=_no_float, parse_constant=_no_const)
    except json.JSONDecodeError as e:
        raise Bad("not JSON: " + str(e))
    return v


def _check_ints(v):
    if isinstance(v, bool) or v is None or isinstance(v, str):
        return
    if isinstance(v, int):
        if abs(v) > 2**53 - 1:
            raise Bad("integer out of range")
        return
    if isinstance(v, list):
        for x in v:
            _check_ints(x)
    elif isinstance(v, dict):
        for x in v.values():
            _check_ints(x)


def _key(k):
    return k.encode("utf-16-be")  # sorts by UTF-16 code units


_ESC = {'"': '\\"', "\\": "\\\\", "\b": "\\b", "\f": "\\f", "\n": "\\n", "\r": "\\r", "\t": "\\t"}


def _str(s):
    out = ['"']
    for ch in s:
        if ch in _ESC:
            out.append(_ESC[ch])
        elif ord(ch) < 0x20:
            out.append("\\u%04x" % ord(ch))
        else:
            out.append(ch)
    out.append('"')
    return "".join(out)


def canon(v):
    if v is True:
        return "true"
    if v is False:
        return "false"
    if v is None:
        return "null"
    if isinstance(v, int):
        return str(v)
    if isinstance(v, str):
        return _str(v)
    if isinstance(v, list):
        return "[" + ",".join(canon(x) for x in v) + "]"
    return "{" + ",".join(_str(k) + ":" + canon(v[k]) for k in sorted(v, key=_key)) + "}"


def sha(b):
    return "sha256:" + hashlib.sha256(b).hexdigest()


def entry_hash(e):
    d = {k: v for k, v in e.items() if k != "entry_hash"}
    return sha(canon(d).encode("utf-8"))


def plain_name(n):
    return n not in ("", ".", "..") and not any(c in n for c in "/\\\x00")


def lines_of(data):
    """Section 3.1: strip white space at both ends, skip empty lines."""
    out = []
    for raw in data.split(b"\n"):
        s = raw.strip()  # GUESS: which white space? bytes.strip() = ASCII space, \t \n \r \v \f
        if s:
            out.append(s)
    return out


def verify_ledger(data, tokens, label="ledger"):
    """tokens: name -> bytes of anchor token files. Returns (errors, info)."""
    errs, ents = [], []
    info = {"orphans": []}
    for i, raw in enumerate(lines_of(data), 1):
        if len(raw) > MAXLINE:
            errs.append(f"{label} line {i}: longer than 16 MiB")
            continue
        try:
            e = parse(raw)
            if not isinstance(e, dict):
                raise Bad("not an object")
            _check_ints(e)
            if canon(e).encode("utf-8") != raw:
                raise Bad("not in canonical form")
            for f, t in (("v", int), ("seq", int), ("ts", str), ("type", str), ("prev_hash", str), ("entry_hash", str)):
                # GUESS: spec lists the common fields and their types but not whether v must be 1
                if f not in e or isinstance(e[f], bool) or not isinstance(e[f], t):
                    raise Bad("missing or mistyped common field " + f)
        except Bad as x:
            errs.append(f"{label} line {i}: {x}")
            ents.append(None)
            continue
        ents.append(e)
    prev = None
    first = True
    for i, e in enumerate(ents):
        if e is None:
            prev = None
            first = False
            continue
        if prev is not None:
            if e["seq"] != prev["seq"] + 1:
                errs.append(f"seq {e['seq']}: not contiguous")
            if e["prev_hash"] != prev["entry_hash"]:
                errs.append(f"seq {e['seq']}: prev_hash does not link")
        elif first and e["seq"] == 0 and e["prev_hash"] != ZERO:
            pass  # reported in the genesis step
        if entry_hash(e) != e["entry_hash"]:
            errs.append(f"seq {e['seq']}: entry_hash does not match")
        prev = e
        first = False
    # GUESS: "genesis, if present" taken as type == genesis
    for e in ents:
        if e and e["type"] == "genesis":
            if e["seq"] != 0 or e["prev_hash"] != ZERO or not isinstance(e.get("ledger_id"), str) or not e.get("ledger_id"):
                errs.append("genesis entry is wrong")
    good = [e for e in ents if e]
    seqs = {e["seq"] for e in good}
    for e in good:
        if e["type"] != "anchor":
            continue
        n = e.get("token_file", "")
        if not isinstance(n, str) or not plain_name(n):
            errs.append(f"anchor seq {e['seq']}: token_file is not a plain file name")
            continue
        tok = tokens.get(n)
        if tok is None:
            errs.append(f"anchor seq {e['seq']}: token file missing")
        elif sha(tok) != e.get("token_sha256"):
            errs.append(f"anchor seq {e['seq']}: token hash mismatch")
        if e.get("target_seq") not in seqs:
            errs.append(f"anchor seq {e['seq']}: target outside the verified range")
        else:
            t = next(x for x in good if x["seq"] == e["target_seq"])
            if t["entry_hash"] != e.get("target_hash"):
                errs.append(f"anchor seq {e['seq']}: target_hash does not match")
    # step 8, intents
    first_seq = good[0]["seq"] if good else 0
    open_ = {}
    for e in good:
        if e["type"] == "intent":
            cid = e.get("call_id")
            if not cid:
                errs.append(f"intent seq {e['seq']}: no call_id")
            elif cid in open_:
                errs.append(f"intent seq {e['seq']}: repeats open call_id")
            else:
                open_[cid] = e
        elif e["type"] == "call":
            cid, isq = e.get("call_id"), e.get("intent_seq")
            if cid is None and isq is None:
                continue  # GUESS: spec step 8 reads as if this is an error ("lacks one of the two"), but a call without write-ahead has neither
            if cid is None or isq is None:
                errs.append(f"call seq {e['seq']}: has only one of call_id and intent_seq")
                continue
            if isq is not None and isq < first_seq:
                continue
            if isq is not None and isq >= e["seq"]:
                errs.append(f"call seq {e['seq']}: intent_seq is not before the call")
                continue
            it = open_.get(cid)
            if it is None or (isq is not None and it["seq"] != isq):
                errs.append(f"call seq {e['seq']}: does not close an open intent")
            else:
                del open_[cid]
    info["orphans"] = sorted(open_.values(), key=lambda x: x["seq"])
    info["entries"] = good
    return errs, info


def day_of(ts):
    return datetime.fromisoformat(ts.replace("Z", "+00:00")).astimezone(timezone.utc).strftime("%Y-%m-%d")


def parse_ts(ts):
    try:
        return datetime.fromisoformat(ts.replace("Z", "+00:00"))
    except Exception:
        return None


def totals_of(manifest, entries):
    start = datetime.fromisoformat(manifest["period"]["from"] + "T00:00:00+00:00")
    end = datetime.fromisoformat(manifest["period"]["to"] + "T00:00:00+00:00") + timedelta(days=1)
    pf = manifest["provider_filter"]
    eff, calls = {}, []
    for e in entries:
        if e["type"] == "call":
            eff[e["seq"]] = e.get("purpose", "")
            t = parse_ts(e.get("ts", ""))
            if (not pf or e.get("provider") == pf) and t and start <= t < end:
                calls.append(e)
        elif e["type"] == "amendment" and e.get("new_purpose"):
            for s in list(eff):
                if e["target_from"] <= s <= e["target_to"] and s < e["seq"]:
                    eff[s] = e["new_purpose"]

    def nb():
        return dict(calls=0, tokens_in=0, tokens_out=0, cached_in=0, errors=0, retagged=0, by_endpoint={}, by_model={},
                    by_day={}, by_key={}, first="", last="", exemplars=[])

    def add(b, c, ret):
        b["calls"] += 1
        for k in ("tokens_in", "tokens_out", "cached_in"):
            b[k] += c.get(k, 0)
        st = c.get("status", 0)
        if st == 0 or st >= 400:
            b["errors"] += 1
        if ret:
            b["retagged"] += 1
        for k, f in (("by_endpoint", "endpoint"), ("by_model", "model"), ("by_key", "key_fp")):
            v = c.get(f, "")
            b[k][v] = b[k].get(v, 0) + 1
        d = day_of(c["ts"])
        b["by_day"][d] = b["by_day"].get(d, 0) + 1
        if not b["first"]:
            b["first"] = c["ts"]
        b["last"] = c["ts"]
        if len(b["exemplars"]) < 3:
            b["exemplars"].append(dict(seq=c["seq"], ts=c["ts"], model=c.get("model", ""), prompt_hmac=c.get("prompt_hmac", ""),
                                       output_hmac=c.get("output_hmac", "")))

    T = dict(all=nb(), by_purpose={}, by_provider={})
    for c in calls:
        p = eff[c["seq"]]
        ret = p != c.get("purpose", "")
        add(T["all"], c, ret)
        add(T["by_purpose"].setdefault(p, nb()), c, ret)
        add(T["by_provider"].setdefault(c.get("provider", ""), nb()), c, ret)
    return T


def verify_pack(path):
    errs = []
    try:
        z = zipfile.ZipFile(path)
    except Exception as x:
        return ["not a zip: %s" % x]
    names, total = set(), 0
    for i in z.infolist():
        n = i.filename
        if n in names:
            errs.append("duplicate entry " + n)
        names.add(n)
        if not n or n.startswith("/") or "\\" in n or any(p in ("", "..") for p in n.split("/")):
            errs.append("bad entry name " + n)
        mode = (i.external_attr >> 16) & 0o170000
        if i.is_dir() or (mode not in (0, 0o100000)):
            errs.append("not a regular file: " + n)
        total += i.file_size
    if total > 1 << 30:
        return errs + ["larger than 1 GiB"]
    if errs:
        return errs
    files = {n: z.read(n) for n in names}
    if "manifest.json" not in files:
        return ["no manifest.json"]
    try:
        m = parse(files["manifest.json"])
    except Bad as x:
        return ["manifest.json: %s" % x]
    if m.get("format") not in ("ambermoth-pack/1", "ambermoth-pack/2"):
        return ["unsupported pack format"]
    listed = {}
    for f in m.get("files", []):
        listed[f["path"]] = f
        b = files.get(f["path"])
        if b is None:
            errs.append("listed file missing: " + f["path"])
        elif sha(b) != f["sha256"] or len(b) != f["bytes"]:
            errs.append("file hash or size mismatch: " + f["path"])
    for n in names:
        if n not in listed and n not in ("manifest.json", "manifest.tsr"):
            errs.append("file not in files[]: " + n)
    need = ["manifest.json", "summary.html", "LIMITS.md", "VERIFY.md", "letter-template.md", "ledger/genesis.json", "ledger/segment.jsonl"]
    if m.get("context_entries", 0) != 0:
        need.append("ledger/context.jsonl")
    if m.get("disclosed"):
        need.append("disclosures/entry-keys.json")
    for n in need:
        if n not in files:
            errs.append("missing " + n)
    if errs and any(e.startswith("missing") for e in errs):
        return errs
    tokens = {n[len("anchors/"):]: b for n, b in files.items() if n.startswith("anchors/")}
    # genesis
    try:
        g = parse(files["ledger/genesis.json"].strip())
        if canon(g).encode() != files["ledger/genesis.json"].strip():
            raise Bad("not canonical")
        if g.get("type") != "genesis" or g.get("seq") != 0 or g.get("prev_hash") != ZERO or g.get("entry_hash") != entry_hash(g):
            errs.append("genesis.json is wrong")
        if g.get("ledger_id") != m.get("ledger_id"):
            errs.append("ledger_id does not match genesis")
    except Bad as x:
        errs.append("genesis.json: %s" % x)
    le, info = verify_ledger(files["ledger/segment.jsonl"], tokens, "segment")
    errs += le
    ents = info["entries"]
    if ents:
        s = m.get("segment", {})
        if ents[0]["seq"] != s.get("first_seq") or ents[0]["prev_hash"] != s.get("first_prev_hash") or ents[-1]["seq"] != s.get("last_seq") or ents[-1]["entry_hash"] != s.get("last_hash"):
            errs.append("segment ends do not match the manifest")
    else:
        errs.append("empty segment")
    if m.get("context_entries", 0):
        ce = lines_of(files["ledger/context.jsonl"])
        if len(ce) != m["context_entries"]:
            errs.append("context_entries count wrong")
    if "disclosures/entry-keys.json" in files:
        keys = parse(files["disclosures/entry-keys.json"])
        if {str(x) for x in m["disclosed"]} != set(keys):
            errs.append("disclosed does not match the keys file")
    # totals
    try:
        if json.dumps(totals_of(m, ents), sort_keys=True) != json.dumps(m["totals"], sort_keys=True):
            errs.append("totals do not match the segment")
    except Exception as x:
        errs.append("totals: %r" % x)
    # pack/2
    has_intent = any(e["type"] == "intent" for e in ents)
    if has_intent != (m["format"] == "ambermoth-pack/2"):
        errs.append("format does not match the intents in the segment")
    if m["format"] == "ambermoth-pack/2":
        orph = info["orphans"]
        if len(orph):
            want = [dict(seq=o["seq"], ts=o["ts"], endpoint=o.get("endpoint", "")) for o in orph[:50]]
            if m.get("orphan_intents") != len(orph) or m.get("orphans") != want:
                errs.append("orphans do not match")
        elif "orphan_intents" in m or "orphans" in m:
            errs.append("orphans claimed where there are none")
    return errs


if __name__ == "__main__":
    kind, path = sys.argv[1], sys.argv[2]
    if kind == "pack":
        es = verify_pack(path)
    else:
        es, _ = verify_ledger(open(path, "rb").read(), {})
    for e in es:
        print("ERROR", e)
    print("OK" if not es else "FAIL")
    sys.exit(1 if es else 0)
