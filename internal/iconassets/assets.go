package iconassets

import (
	"embed"
	"os"
	"path/filepath"
)

const Bedrock = "minecraft-bedrock.png"

//go:embed minecraft-bedrock.png
var files embed.FS

func WriteBedrock(directory string) error {
	data, err := files.ReadFile(Bedrock)
	if err != nil {
		return err
	}
	target := filepath.Join(directory, "assets", Bedrock)
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	return os.WriteFile(target, data, 0644)
}
