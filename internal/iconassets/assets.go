package iconassets

import (
	"embed"
	"path/filepath"

	sdk "github.com/andre-carbajal/naviserver-plugin-sdk"
)

const Bedrock = "minecraft-bedrock.png"

//go:embed minecraft-bedrock.png
var files embed.FS

func WriteBedrock(directory string) error {
	return sdk.WriteEmbeddedFS(files, filepath.Join(directory, "assets"))
}
