# NaviServer Minecraft Bedrock Plugin

Official Minecraft Bedrock Dedicated Server (BDS) game plugin for [NaviServer](https://github.com/andre-carbajal/NaviServer), built with [`naviserver-plugin-sdk`](https://github.com/andre-carbajal/naviserver-plugin-sdk).

## Supported Platforms

- `linux/amd64` (Ubuntu 22.04+)
- `windows/amd64`

## Development

> **Note:** Until `github.com/andre-carbajal/naviserver-plugin-sdk v1.0.0` is published on GitHub, `go.mod` includes a local `replace` directive pointing to `../naviserver-plugin-sdk`. Remove that directive before tagging the first public release.

### Test & Vet

```bash
go test -count=1 ./...
go vet ./...
```

### Build

```bash
go build -trimpath \
  -ldflags "-X github.com/andre-carbajal/plugin-minecraft-bedrock/internal/bedrock.PluginVersion=1.0.0" \
  -o minecraft-bedrock ./cmd/minecraft-bedrock
```

### CLI Flags

- `--manifest` — prints the plugin JSON manifest to stdout
- `--write-ui <dir>` — exports `create.html` into `<dir>`
- `--write-assets <dir>` — exports plugin icon assets into `<dir>/assets/`
- *(no flags)* — runs the NaviServer stdio JSON-RPC plugin server

## Releases

Push a semantic version tag (for example `v1.0.0`) to trigger `.github/workflows/release.yml`:

```bash
git tag v1.0.0
git push origin v1.0.0
```

The release workflow runs tests and `go vet`, cross-compiles `linux/amd64` and `windows/amd64`, packages `minecraft-bedrock_<version>_<os>_<arch>.zip` and `.zip.sha256` checksum files, and uploads them to the GitHub Release.
