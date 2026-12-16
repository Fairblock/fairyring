# Coordinated local binary upgrade

Run from the Fairyring checkout on Linux with a Go toolchain and C compiler,
Git, Bash, curl, jq, Python 3 and GNU coreutils. The test needs loopback
sockets and enough disk space for six binaries, source worktrees and databases.

```sh
make test-live-upgrade
```

The runner uses sibling `fairyring`, `fairyringclient` and
`ShareGenerationClient` repositories. Set `FAIRBLOCK_REPOS` to point to
another directory containing those clones. It resolves the cached
`origin/<ref>` first, then the specified local ref or commit. If a clone is
missing, it clones via SSH. Go module dependencies use the normal Go cache
and module configuration. No programs are installed.

| Variable | Default |
| --- | --- |
| `OLD_REF`, `NEW_REF` | `main`, `ibe-security-fix` in all three repositories |
| `OLD_FAIRYRINGD_REF`, `NEW_FAIRYRINGD_REF` | Overrides for daemon builds |
| `OLD_FAIRYRINGCLIENT_REF`, `NEW_FAIRYRINGCLIENT_REF` | Overrides for validator client builds |
| `OLD_SHAREGENERATIONCLIENT_REF`, `NEW_SHAREGENERATIONCLIENT_REF` | Overrides for generator builds |
| `INSPECTOR_REF` | Fairyring source for the inspector. Defaults to the old daemon source build. |
| `BEFORE_SECONDS`, `AFTER_SECONDS` | 120, 180 seconds after readiness |
| `EPOCH_BLOCKS` | `BEFORE_SECONDS + 65` blocks |
| `STARTUP_TIMEOUT`, `BLOCK_TIMEOUT`, `STOP_TIMEOUT` | 90, 120, 30 seconds |
| `EPOCH_TIMEOUT` | `3 * EPOCH_BLOCKS + BLOCK_TIMEOUT` seconds to reach the upgraded generator epoch |
| `BUILD_TIMEOUT` | 1200 seconds per clone or build |
| `RUN_PARENT` | `TMPDIR` or `/tmp` |
| `BASE_PORT` | Automatically selected base for the six sets of loopback ports |

### Run with a verified old daemon

Use an approved local copy of the daemon and its expected SHA-256 and Git
revision. The binary must be compatible with the local Linux architecture and
native libraries. The runner checks the staged checksum and clean Git build
metadata before running the executable.

```sh
OLD_DAEMON_PATH=/path/to/approved/fairyringd \
OLD_DAEMON_SHA256="$expected_sha256" \
OLD_DAEMON_COMMIT="$expected_revision" \
INSPECTOR_REF="$inspector_revision" \
NEW_FAIRYRINGD_REF="$candidate_revision" \
make test-live-upgrade
```

Set the companion ref overrides to pin both client pairs for release evidence.
In artifact mode, the inspector builds from the independently pinned
`INSPECTOR_REF`. Use a revision with the old database dependencies, including
any IAVL replacement. The test generates its own chain ID and keys and runs on
loopback. Keep production data and keys outside this rehearsal.

### What the test verifies

The test starts five equal-power validators and an independent full node.
It tests ordinary transfers, vote extensions, the PEP decryption-key mirror
and a successful height-targeted encrypted transfer on the old binaries.
It then commits a second encrypted transfer whose target height is beyond
the stopping point. After stopping every process, it reads the databases
in read-only mode and compares the committed hashes with those served by the
upgraded nodes. The app hash for commit H comes from the header at H+1.
The handshake logs record any replay and the script checks the stored
block and app hashes against the resumed chain. A clean stop can leave zero
blocks to replay. Genesis replay and a restart with an uncommitted application
tail require separate rehearsals.

After restart, the test checks execution of the pending transfer under its
original epoch, another ordinary transfer, and an encrypted transfer under
the key already queued before the swap. It records the queue transaction
from the upgraded generator, waits for that exact key to activate, and
checks an encrypted transfer under it. All six nodes must agree on the
activation and execution hashes, and all five validators must participate
in the new epoch. This extends the run beyond the 180-second observation
when needed. The six homes and client configuration
are reused across the swap. The two auxiliary binaries expose metrics
only on a wildcard listener. The harness disables those listeners and
verifies client activity through their block-event logs.

The run prints its evidence directory. `builds.tsv` records the artifact or
source ref, exact commit and SHA-256 for each binary and the inspector.
The `evidence/` directory records heights, hashes,
participation, public epoch IDs, hashed decryption keys and transaction
results. Keep the rest of the run directory private. It contains ephemeral
test credentials and raw logs. All test data is retained for inspection
and can be removed after the run exits.
