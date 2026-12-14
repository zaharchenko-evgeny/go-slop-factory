package kubekit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
)

// ImagesKey is the definition ConfigMap key, and the file under DefinitionDir, that holds the
// environment-to-image map `factory deploy` writes. CollectFiles skips it, so a definition never
// carries one.
const ImagesKey = ".factory-images.json"

// ImagePublisher is an executor whose per-environment tool images `factory deploy` builds and
// pushes, so the orchestrator never builds one.
type ImagePublisher interface {
	// ToolImage returns env's tool image and the registry reference it is pushed to; ok is false
	// when env gets none. The spec carries no engine binary: the deployer adds it.
	ToolImage(def core.Definition, env string) (spec common.ToolImageSpec, ref string, ok bool)
}

// AddImages writes the environment-to-image map into the definition ConfigMap's data and returns
// the volume items with the map's file added. An empty map adds nothing, so no item names a
// missing key.
func AddImages(data map[string]string, items []map[string]string, images map[string]string) ([]map[string]string, error) {
	if len(images) == 0 {
		return items, nil
	}
	b, err := json.Marshal(images)
	if err != nil {
		return nil, fmt.Errorf("encode tool images: %w", err)
	}
	data[ImagesKey] = string(b)
	return append(items, map[string]string{"key": ImagesKey, "path": ImagesKey}), nil
}

// DecodeImages parses the value of ImagesKey; an empty value is an empty map.
func DecodeImages(s string) (map[string]string, error) {
	images := map[string]string{}
	if s == "" {
		return images, nil
	}
	if err := json.Unmarshal([]byte(s), &images); err != nil {
		return nil, fmt.Errorf("decode tool images: %w", err)
	}
	return images, nil
}

// ReadImages reads the map from a mounted definition ConfigMap; a missing file is an empty map.
func ReadImages(dir string) (map[string]string, error) {
	b, err := os.ReadFile(filepath.Join(dir, ImagesKey))
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read tool images: %w", err)
	}
	return DecodeImages(string(b))
}
