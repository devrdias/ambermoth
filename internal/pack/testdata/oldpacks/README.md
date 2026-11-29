Packs written by past releases, one pair per tag from v0.1.0. The test
`TestOldPacksStillVerify` checks that this code still accepts all of them.
They are never rebuilt: a pack from a release is what that release wrote.

Each pair is made from the `golden/rich` ledger by `regen.sh`. When a release
is tagged, run `./regen.sh vX.Y.Z` and commit the two zips. A pack/2 needs a
ledger with intents, which no release before write-ahead mode could write, so
pack/2 is covered by the golden tests only.
