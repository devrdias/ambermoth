# ambermoth evidence pack format

Version: pack formats `ambermoth-pack/1` and `ambermoth-pack/2` · 29 Nov 2026

This is the pack format on its own, for a tool that wants to write packs or to
check them. The rules it points to are in [SPEC.md](SPEC.md); where the two
differ, SPEC.md decides, and this file is the bug. MUST, SHOULD and MAY are used
as in RFC 2119.

A pack is a zip file that lets a reviewer with no access to the ledger check
a stretch of it: that the entries in it are unaltered and in order, and that
they existed no later than the times on its RFC 3161 timestamp tokens. It
says nothing about usage that was never logged (`LIMITS.md` in every pack says
so).

## Who this is for

A tool can emit a pack if it keeps a ledger in the form of SPEC §2 to §4:
canonical JSON lines (§3.1), hash-chained with `prev_hash` and `entry_hash`
(§3.2), with a `genesis` entry first. The pack does not carry any other ledger
shape. A tool with its own log has to write it out as `ambermoth-ledger/1`
lines before it can make a pack.

## Container

A zip with these entries, and none other. Names are plain relative paths:
no `..` or empty part, no leading `/`, no backslash, none twice, and every
entry a regular file.

| Path | Required | Content |
|---|---|---|
| `manifest.json` | yes | see below |
| `manifest.tsr` | no | RFC 3161 token over `sha256(manifest.json)` |
| `summary.html` | yes | human-readable report |
| `LIMITS.md` | yes | the limits statement, verbatim (the box at the top of SPEC.md) |
| `VERIFY.md` | yes | how to verify offline |
| `letter-template.md` | yes | the sender's account, labelled as such |
| `ledger/genesis.json` | yes | the genesis entry, one canonical line |
| `ledger/segment.jsonl` | yes | the segment, one canonical entry per line |
| `ledger/context.jsonl` | if `context_entries` is not 0 | `key_event`, `code_link` and `reconciliation` entries from before the segment |
| `anchors/*.tsr` | one per `anchor` entry in the segment | the DER token named by the entry's `token_file` |
| `disclosures/entry-keys.json` | if `disclosed` is not empty | `{seq: entry_key hex}` |

A pack is at most 1 GiB uncompressed. A line of `segment.jsonl`,
`context.jsonl` or `genesis.json` is at most 16 MiB.

## manifest.json

One JSON object. Fields:

| Field | Type | Meaning |
|---|---|---|
| `format` | string | `ambermoth-pack/1` or `ambermoth-pack/2` |
| `generator` | string | the tool and version that wrote the pack, such as `ambermoth/0.2.3` |
| `created` | string | UTC time, in the format of a ledger entry's `ts` |
| `ledger_id` | string | the `ledger_id` of the genesis entry |
| `account` | string | the provider account the sender names, or `(account not specified)` |
| `period` | `{from, to}` | first and last day, `YYYY-MM-DD`, inclusive |
| `provider_filter` | string | the provider the totals are limited to, empty for all |
| `segment` | object | `first_seq`, `last_seq`, `first_prev_hash`, `last_hash`, `start_anchored`, `end_anchored` |
| `context_entries` | integer | the lines in `context.jsonl` |
| `disclosed` | integers | the seqs whose entry keys are in `entry-keys.json`, ascending |
| `totals` | object | `all`, `by_purpose` and `by_provider`, each a bucket (below) |
| `orphan_intents` | integer | pack/2 only, and only with at least one orphan |
| `orphans` | list | pack/2 only: `seq`, `ts`, `endpoint` of the first 50 orphans |
| `files` | list | `path`, `sha256` (`sha256:` and hex) and `bytes` of every file but `manifest.json` and `manifest.tsr` |

A bucket holds `calls`, `tokens_in`, `tokens_out`, `cached_in`, `errors`,
`retagged`, `by_endpoint`, `by_model`, `by_day`, `by_key`, `first`, `last` and
`exemplars`. [Totals](#totals) says how they are counted. A reader MUST
recompute them from the segment and compare; the sender's figures are a claim.

Unknown manifest fields are allowed.

## Choosing the segment

The segment is contiguous. It starts at the latest anchored entry at or before
the first entry of the period, or at genesis, and ends at the earliest anchored
entry at or after the last relevant entry, with every `anchor` entry for that
seq, or at the head with `end_anchored` false. SPEC §9.1 has the rules, and
`--full-chain` (start at genesis whatever the anchors).

## Totals

The reader and the writer count the same way, because the reader compares the
canonical JSON of the two (SPEC §3.1). Every field of every bucket is there,
with empty maps as `{}`, `exemplars` as `[]` and `first` and `last` as `""`
where there is nothing to put in them.

A call is counted when it is a `call` entry in the segment, its `provider`
equals `provider_filter` (any provider when that is empty), and its `ts` is
from 00:00 UTC of `period.from` up to but not including 00:00 UTC of the day
after `period.to`. A `ts` that does not parse is outside every period. Entries
of other types are never counted, and neither is an `intent`.

The purpose a call counts under is its effective purpose (SPEC §4.3): the
`purpose` it was written with, replaced in ledger order by the `new_purpose`
of each later `amendment` whose `target_from` to `target_to` covers its seq. An
amendment with no `new_purpose` changes nothing. It applies to a call before
it, never after, and to every call in the segment, not only those that are
counted. A call is `retagged` when its effective purpose is not the one it was
written with.

Each counted call is added to three buckets: `all`, `by_purpose` under its
effective purpose, and `by_provider` under its `provider`. In a bucket:

- `calls` goes up by one. `tokens_in`, `tokens_out` and `cached_in` go up by the call's
  `tokens_in`, `tokens_out` and `cached_in`, taken as 0 when absent.
- `errors` goes up when the call's `status` is 0 or 400 or more, and `retagged`
  when the call is retagged.
- `by_endpoint`, `by_model` and `by_key` count calls per `endpoint`, `model`
  and `key_fp`. An absent value is counted under `""`. `by_day` counts per UTC
  day of `ts`.
- `first` and `last` are the `ts` strings of the first and the last counted
  call of the bucket in ledger order, as written.
- `exemplars` are the first three counted calls of the bucket in ledger order:
  `seq`, `ts`, `model`, `prompt_hmac`, `output_hmac`.

The `all` bucket exists when there are no calls, with zeros. `by_purpose` and
`by_provider` hold a bucket only for a name with at least one call.

## pack/1 and pack/2

A pack whose segment holds at least one `intent` entry is `ambermoth-pack/2`;
any other is `ambermoth-pack/1`. Layout, hashes and canonical form are the
same. A reader that knows only pack/1 refuses a pack/2 by name, so that it
does not show a summary that leaves orphan intents out. SPEC §9.5 has the
orphan rules.

## What a reader checks

`verify-pack` does this, in this order, and reports every failure:

1. The format is one it knows. Any other is refused.
2. The zip is within the limits above and every file the table requires is there.
3. Every hash in `files[]` matches the file, and every file in the pack other than
   `manifest.json` and `manifest.tsr` is listed. A file left out of the list is not excused.
4. `genesis.json` is canonical, is seq 0, has the zero `prev_hash` and the
   manifest's `ledger_id`.
5. The segment passes the ledger verification of SPEC §8 (syntax, chain,
   anchors, coverage, gaps, intents), its first and last entries match the
   manifest's `segment`, and `start_anchored` and `end_anchored` are true only
   where a valid anchor covers that end.
6. The totals and the orphans, recomputed from the segment, equal the
   manifest's.
7. `manifest.tsr`, if there, is a valid token over the hash of `manifest.json`.
8. A pack/2 has an intent in its segment and a pack/1 has none.

Anchor tokens are checked against pinned TSA roots (SPEC §7). A token that does
not chain to a root fails, unless the reader was told to accept it, and it is
then shown as not pinned.

`summary.html` is not covered by step 6 for a pack from another tool. The
ambermoth verifier renders the summary again from the verified data and
requires the sender's copy to match byte for byte, but only when `generator`
names the same ambermoth version. For any other generator it skips that
comparison with a warning, and the report it writes (`--report`) is the one to
read, not the sender's file. A tool that emits packs may write whatever
`summary.html` it likes, and SHOULD say in it that the verifier's report is the
reference.

## Writing a pack, in short

1. Keep the ledger in `ambermoth-ledger/1` form.
2. Pick the segment (above) and write its lines to `ledger/segment.jsonl`,
   as they are in the ledger and each ended by a newline. Blank lines are left
   out and a CRLF becomes an LF (SPEC §3.1). A reader removes white space at
   the ends of a line before it checks it, so a line may carry some. Write the genesis line to
   `ledger/genesis.json`.
3. Copy the token of every anchor entry in the segment to the path its
   `token_file` names under `anchors/`.
4. Compute the totals by the rules in SPEC and write `manifest.json`, with
   the hash of every other file in `files[]`.
5. Write the four readable files. `LIMITS.md` is the statement in SPEC.md,
   unchanged.
6. Zip them. Check the result with `ambermoth verify-pack`.

The golden packs in `internal/pack/testdata/golden/` are known-good examples and
the test for a second implementation of the totals. The verify corpus in
`internal/ledger/testdata/verify-corpus/` has damaged ledgers a reader has to flag.

## Left out

- The text of `LIMITS.md`, `VERIFY.md` and `letter-template.md` is whatever
  `ambermoth` writes. A reader only needs the files to be there.
- The format is draft until the v1 freeze in the roadmap. After it, a change is
  a major version, and a reader keeps verifying every v1 pack.
