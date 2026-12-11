# Third-party notices

ClashRev manages the following external program at runtime:

## mihomo

- Project: <https://github.com/MetaCubeX/mihomo>
- License: GPL-3.0
- Distribution: downloaded as a platform binary into the ClashRev data directory
  (or supplied via `CLASHREV_MIHOMO_BIN`)

mihomo is not linked into the ClashRev Go binary, but ClashRev downloads and
executes it. Distributing ClashRev together with a mihomo binary (including a
Docker image that bundles one) still requires complying with GPL-3.0: provide the
corresponding source code, keep copyright and license notices, and make the
license text available. A copy of GPL-3.0 is bundled at
`LICENSES/GPL-3.0.txt` and inside the Docker image under
`/usr/local/share/clashrev/`. The original ClashRev source remains under the MIT
license in `LICENSE`.

The mihomo source for a downloaded version can be obtained from the upstream
repository at the matching tag. mihomo itself vendors many third-party
components; their notices are available in the mihomo source tree.

## Other dependencies

All other Go dependencies are listed in `go.mod` / `go.sum`; their licenses are
available from their respective module sources. ClashRev's web UI uses no CDN or
third-party JavaScript runtime.
