package main

import (
	sdk "github.com/andre-carbajal/naviserver-plugin-sdk"
	adapter "github.com/andre-carbajal/plugin-minecraft-bedrock/internal/bedrock"
	"github.com/andre-carbajal/plugin-minecraft-bedrock/internal/iconassets"
)

func main() {
	sdk.RunCLI(sdk.CLIOptions{
		Manifest:    adapter.Manifest,
		Handle:      adapter.Handle,
		WriteAssets: iconassets.WriteBedrock,
		UIFiles:     map[string][]byte{"create.html": adapter.CreationHTML},
	})
}
