package kubekit

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCollectFilesReadsAConfigMapMount(t *testing.T) {
	dir := t.TempDir()
	payload := filepath.Join(dir, "..2026_01_01_00_00_00.0000000000")
	for p, body := range map[string]string{"factory.yaml": "name: fx\n", "roles/dev.md": "# dev\n"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(payload, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(payload, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(payload, p), link); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(payload, filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}

	files, err := CollectFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || string(files["roles/dev.md"]) != "# dev\n" {
		t.Fatalf("files = %v", files)
	}
	_, binary, items, err := ConfigMapItems(files)
	if err != nil {
		t.Fatal(err)
	}
	if len(binary) != 0 || len(items) != 2 || items[1]["key"] != "roles--dev.md" || items[1]["path"] != "roles/dev.md" {
		t.Fatalf("items = %v, binary = %v", items, binary)
	}
}
