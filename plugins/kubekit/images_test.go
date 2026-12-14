package kubekit

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
)

// The map the surface writes into the ConfigMap is the map the pod executor reads from the mount.
func TestImagesRoundTripThroughTheDefinitionConfigMap(t *testing.T) {
	images := map[string]string{"main": "reg.example/factory-fx-main:abc", "ops": "reg.example/factory-fx-ops:def"}
	data, _, items, err := ConfigMapItems(map[string][]byte{"factory.yaml": []byte("name: fx\n")})
	if err != nil {
		t.Fatal(err)
	}
	if items, err = AddImages(data, items, images); err != nil {
		t.Fatal(err)
	}
	if got, err := DecodeImages(data[ImagesKey]); err != nil || !maps.Equal(got, images) {
		t.Fatalf("decoded %v, %v", got, err)
	}
	// mount each item the way kubelet does, then read it back
	dir := t.TempDir()
	for _, it := range items {
		if err := os.WriteFile(filepath.Join(dir, it["path"]), []byte(data[it["key"]]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := ReadImages(dir); err != nil || !maps.Equal(got, images) {
		t.Fatalf("read %v, %v", got, err)
	}
	files, err := CollectFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := files[ImagesKey]; ok || len(files) != 1 {
		t.Errorf("the image map is not part of the definition: %v", files)
	}
}

func TestNoImagesAddNoConfigMapItem(t *testing.T) {
	data := map[string]string{}
	items, err := AddImages(data, nil, nil)
	if err != nil || len(items) != 0 || len(data) != 0 {
		t.Fatalf("items %v, data %v, %v", items, data, err)
	}
	if got, err := ReadImages(t.TempDir()); err != nil || len(got) != 0 {
		t.Fatalf("read %v, %v", got, err)
	}
}
