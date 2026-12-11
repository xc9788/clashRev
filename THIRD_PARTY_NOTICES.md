# Third-party notices

ClashRev embeds the following Go library at build time:

## mihomo

- Module: `github.com/metacubex/mihomo`
- Version: see `go.mod`
- Source: <https://github.com/MetaCubeX/mihomo>
- License: GPL-3.0

mihomo is compiled into the ClashRev binary. Distributing that binary (including
the published Docker image) therefore requires complying with GPL-3.0: provide
the corresponding source code, keep copyright and license notices, and make the
license text available. A copy of GPL-3.0 is bundled at
`LICENSES/GPL-3.0.txt` and inside the Docker image under
`/usr/local/share/clashrev/`. The original ClashRev source remains under the MIT
license in `LICENSE`; the combined distribution is subject to GPL-3.0 because it
includes mihomo.

The mihomo source for the exact version in `go.mod` can be obtained with:

```bash
go mod download -json github.com/metacubex/mihomo
```

or from the upstream repository at the matching tag. mihomo itself vendors many
third-party components; their notices are available in the mihomo source tree.

## Other dependencies

All other Go dependencies are listed in `go.mod` / `go.sum`; their licenses are
available from their respective module sources. ClashRev's web UI uses no CDN or
third-party JavaScript runtime.
