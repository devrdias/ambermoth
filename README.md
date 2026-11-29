<p align="center">
  <img src="docs/assets/banner.svg" alt="ambermoth: your LLM API usage, preserved as it happened." width="100%">
</p>

<p align="center">
  <a href="https://github.com/devrdias/ambermoth/actions"><img alt="CI" src="https://img.shields.io/github/actions/workflow/status/devrdias/ambermoth/ci.yml?label=ci&style=flat-square&color=22D3EE&labelColor=0B0E1F"></a>
  <a href="https://github.com/devrdias/ambermoth/releases/latest"><img alt="Release" src="https://img.shields.io/github/v/release/devrdias/ambermoth?style=flat-square&color=FFB000&labelColor=0B0E1F&label=release"></a>
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/license-MIT-A8B0D6?style=flat-square&labelColor=0B0E1F"></a>
</p>

ambermoth is a local proxy that keeps a tamper-evident, hash-only record of your LLM API usage, and turns it
into an evidence pack anyone can verify offline.

## Why

Providers flag distillation by the shape of your traffic: high volume, repetitive prompts, a narrow set of
tasks. Nightly eval runs, prompt tuning and a leaked key all have that shape. When an account gets suspended
you have to explain the traffic fast, and a log you produce after the fact proves nothing.

ambermoth writes the record before anyone asks. Each call becomes an entry chained to the one before, and an
independent Time Stamping Authority (RFC 3161) timestamps the chain head. Prompts and outputs are stored only
as HMACs, so nothing sensitive leaves your machine. When someone asks, one command builds the pack and the
reviewer checks it without trusting you or us.

## What it proves

| Establishes | Does not establish |
|---|---|
| The entries existed, in this order, no later than the independent timestamps | That no other, unlogged usage happened (another key, another account) |
| They have not been altered since | That a purpose tag was truthful when it was written |
| Purposes and code links were recorded at the time, or their amendment is on record | That a provider must accept any of it |

Every pack includes this statement word for word.

## Quick start

Grab a binary from the [latest release](https://github.com/devrdias/ambermoth/releases/latest), or:

```sh
go install github.com/devrdias/ambermoth/cmd/ambermoth@latest
ambermoth init          # creates .ambermoth/ with a private HMAC key
ambermoth proxy         # listens on 127.0.0.1:8787
```

`init` stops if the directory already has a `ledger.jsonl` or a `secret.key`. To start a new ledger there, move or remove them yourself. A key without its ledger usually means the ledger was moved: put it back.

Point your SDKs at it:

```sh
export OPENAI_BASE_URL=http://127.0.0.1:8787/openai/v1
export ANTHROPIC_BASE_URL=http://127.0.0.1:8787/anthropic
# Gemini, via its OpenAI-compatible endpoint: http://127.0.0.1:8787/gemini/v1beta/openai
```

Tag traffic with a header, or set per-key and per-route defaults in `.ambermoth/config.json`. The proxy
strips every `X-Provenance-*` header before forwarding.

```python
client.messages.create(..., extra_headers={"X-Provenance-Purpose": "eval-regression"})
```

By default a call is recorded after its response ends, so a crash can lose it. To record each call before it is
sent, turn on write-ahead mode in `.ambermoth/config.json`:

```json
{"write_ahead": true}
```

The proxy then fsyncs an `intent` entry before it forwards a request, and writes the `call` entry when the call
ends. If the intent cannot be written, the call is refused with a 503 and not sent. Leave it off if AI traffic
must keep flowing when the ledger disk fails. `ambermoth verify` lists intents that have no call as information.
A pack whose segment holds an intent is `ambermoth-pack/2` and lists them on their own line, apart from the calls.
See [docs/SPEC.md](docs/SPEC.md) §6.4 and [ADR-0004](docs/adr/0004-write-ahead-mode.md).

To try it without API keys, run `go run ./examples/mockprovider` (a fake OpenAI/Anthropic on :9999) and
point `.ambermoth/config.json` at `http://127.0.0.1:9999`.

Using a coding agent? `ambermoth agent-prompt` prints instructions to paste into it: it wires up the base
URLs, asks you for each call site's purpose and checks the result. `--machine` sets up the proxy as a
service for every program on the machine instead.

## Run as a service

### systemd

`contrib/ambermoth.service` runs the proxy as its own `ambermoth` user. The ledger and the key live in
`/var/lib/ambermoth`, mode 0700, and nothing else on the machine is writable to it. From a release archive:

```sh
sudo install -m 0755 ambermoth /usr/local/bin/ambermoth
sudo install -m 0644 contrib/ambermoth.sysusers.conf /etc/sysusers.d/ambermoth.conf
sudo systemd-sysusers
sudo install -d -m 0700 -o ambermoth -g ambermoth /var/lib/ambermoth
sudo -u ambermoth env AMBERMOTH_DIR=/var/lib/ambermoth ambermoth init
sudo install -m 0644 contrib/ambermoth.service /etc/systemd/system/ambermoth.service
sudo systemctl enable --now ambermoth
```

Run every other command as that user too, for example
`sudo -u ambermoth env AMBERMOTH_DIR=/var/lib/ambermoth ambermoth verify`. Back up
`/var/lib/ambermoth/secret.key`. The proxy reads `config.json` at start, so restart the service after editing it.
It listens on 127.0.0.1:8787. It sees live API keys, so keep it off any other address.

### Docker

`ghcr.io/devrdias/ambermoth` is a static image for linux/amd64 and linux/arm64, tagged with the release number and
`latest`. It runs as user 65532 and keeps the ledger and the key in the volume at `/data`.

```sh
docker volume create ambermoth
docker run --rm -v ambermoth:/data ghcr.io/devrdias/ambermoth init
docker run -d --name ambermoth --restart unless-stopped \
  -v ambermoth:/data -p 127.0.0.1:8787:8787 ghcr.io/devrdias/ambermoth
```

Other commands run the same way, for example `docker run --rm -v ambermoth:/data ghcr.io/devrdias/ambermoth verify`.
Inside the container the proxy listens on all addresses so the published port can reach it. It sees live API keys,
so publish it on 127.0.0.1 as above, or on a private network. The image has no shell. To edit `config.json`, use a
host directory in place of the volume: `sudo install -d -m 0700 -o 65532 -g 65532 /srv/ambermoth`, then
`-v /srv/ambermoth:/data`. `docker stop` lets calls in flight finish and be recorded.

## Usage

```sh
ambermoth link --purpose eval-regression --repo ./eval-harness   # run in CI on every harness change
ambermoth anchor                                                  # or set "anchor_interval": "1h"
ambermoth verify                                                  # chain + anchors
ambermoth repair --dry-run                                        # after a crash: cut a torn last line (look with --dry-run first)
ambermoth alerts                                                  # volume spikes, narrow traffic, new keys
ambermoth key rotate --provider anthropic --reason "suspected leak" --replaced-by sha256:…
ambermoth amend --from-seq 120 --to-seq 340 --purpose eval-benchmark --reason "untagged nightly run" --by rafa
```

When you're asked to explain your usage:

```sh
ambermoth reconcile --provider anthropic --csv usage-export.csv   # show nothing bypassed the ledger
ambermoth reconcile --provider openai --from-api --from 2026-10-01 --to 2026-11-25   # same, from OpenAI's usage API
ambermoth reconcile --provider anthropic --from-api --from 2026-10-01 --to 2026-11-25   # or from Anthropic's usage report
ambermoth pack --from 2026-10-01 --to 2026-11-25 --provider anthropic --account org_123 --out pack.zip
```

Add `--full-chain` to pack the ledger from genesis instead of from the last anchor before the period.

Write your explanation in `letter-template.md` and send the zip. Don't touch `summary.html`; the verifier
re-renders it from the ledger and rejects any change. The reviewer runs:

```console
$ ambermoth verify-pack pack.zip --report report.html
Evidence pack verification: OK
  files: 7 checked · totals recomputed from the ledger segment
  summary.html: identical to a re-render from the verified ledger
Ledger verification: OK
  anchors:   2, anchored through seq 3, 0 entries after the last anchor
```

Exit codes: 0 on success, 1 on an error or a failed verification, 2 on a bad command line. A command whose
output can't be written to stdout (a full disk, a closed pipe) exits 1 and says so on stderr, so
`verify` never exits 0 when its report went nowhere. A closed pipe (`ambermoth report | head -1`) also
exits 1, without a message. If the command had already done its work (`anchor`, `pack`), the message says
so; don't run it again.

FreeTSA and DigiCert roots are pinned in the binary. Tokens from any other authority fail unless the
reviewer passes `--tsa-ca root.pem` or `--allow-unpinned-tsa`.

<p align="center">
  <img src="docs/assets/pack-summary.png" alt="The summary page of an evidence pack" width="760">
</p>

## How it works

<p align="center">
  <img src="docs/architecture/images/index.png" alt="System context diagram" width="900">
</p>

The proxy passes requests and responses through byte for byte, streaming included, and hashes them on the
way. If recording fails, traffic still flows and the gap is recorded. Each entry in `ledger.jsonl` holds the
hash of the previous one in canonical JSON, so changing any entry breaks every link after it. Only the hash
of the chain head is sent to the TSA.

One static binary, standard library only, and the verifier builds offline from this repo. The format and
verification algorithm are in [docs/SPEC.md](docs/SPEC.md); independent verifiers are welcome. Design
decisions are in [docs/adr](docs/adr/), diagrams in [docs/architecture](docs/architecture/).

## Status

Pre-1.0. The core works end to end: proxy, ledger, anchoring, packs and the verifier. Formats may still
change before v1.0. See the [roadmap](ROADMAP.md).

## Contributing

Read [CONTRIBUTING](CONTRIBUTING.md) and [docs/go-rules.md](docs/go-rules.md). The roadmap marks good first
tasks. Benchmarks and how to run them are in [docs/benchmarks.md](docs/benchmarks.md). Report
vulnerabilities privately as described in [SECURITY](SECURITY.md).

## License

[MIT](LICENSE). The proxy, ledger and verifier will stay open source; being able to inspect them is what
makes the evidence credible.
